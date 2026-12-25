package desk

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (rt releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) { return rt(req) }
func releaseReply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}
}

func releaseKit(t *testing.T, k *bundleKit) officialBundle {
	t.Helper()
	return officialBundle{"1.2.3", fmt.Sprintf("%x", sha256.Sum256([]byte(k.root))), releaseTransport(func(r *http.Request) (*http.Response, error) {
		const base = "https://github.com/tongmun/tongctl/releases/download/v1.2.3/"
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("unexpected credentials or method")
		}
		if r.URL.String() == base+"init.json" {
			res := releaseReply(302, "")
			res.Header.Set("Location", "https://release-assets.githubusercontent.com/fixed")
			return res, nil
		}
		if r.URL.String() == "https://release-assets.githubusercontent.com/fixed" {
			return releaseReply(200, k.root), nil
		}
		for _, part := range initComponents {
			if r.URL.String() == base+part+"-init.json" {
				return releaseReply(200, k.files[part]), nil
			}
		}
		t.Fatal("unexpected release URL")
		return nil, nil
	})}
}

func TestInitOfficialRelease(t *testing.T) {
	k := installKit(t)
	k.write(t)
	release := releaseKit(t, k)
	m := &simKube{t: t, items: map[string]obj{}}
	test := func(answer string) error {
		var out bytes.Buffer
		s := initSession{desk: desk{out: &out, pause: func(context.Context, time.Duration) error { return errors.New("not ready") }}, reader: bufio.NewScanner(strings.NewReader("현재 컨텍스트\n" + answer))}
		return s.automatic(t.Context(), options{"email": "owner@example.org"}, release, func() (bool, error) { t.Fatal("unexpected k3s"); return false, nil }, func() (kubeRun, error) { return m.run, nil })
	}
	if test("uid-123\n거절\n") == nil || m.calls != 0 {
		t.Fatal("unapproved")
	}
	approved := "uid-123\n설치 " + release.digest + "\n"
	if err := test(approved); err != nil {
		t.Fatal(err)
	}
	n := len(m.created)
	if err := test(approved); err != nil || len(m.created) != n+1 || !strings.Contains(m.created[n], "verify-bootstrap-") {
		t.Fatal("rerun", err)
	}
	k.files["roleman"] += " "
	if err := test(approved); err == nil || !strings.Contains(err.Error(), "roleman") || len(m.created) != n+1 {
		t.Fatal("part digest", err)
	}
}

func TestInitReleasePinAndBoundaries(t *testing.T) {
	k := installKit(t)
	k.write(t)
	for _, tc := range []struct {
		digest, body, redirect string
		status, calls          int
	}{
		{"", k.root, "", 200, 0},
		{strings.Repeat("a", 64), k.root, "", 200, 1},
		{strings.Repeat("a", 64), strings.Repeat(" ", bundleRootMax+1), "", 200, 1},
		{strings.Repeat("a", 64), "not available", "", 404, 1},
		{strings.Repeat("a", 64), "", "https://example.org/", 302, 1},
		{strings.Repeat("a", 64), "", "https://release-assets.githubusercontent.com/second", 302, 2},
	} {
		n := 0
		source := officialBundle{"1.2.3", tc.digest, releaseTransport(func(r *http.Request) (*http.Response, error) {
			n++
			res := releaseReply(tc.status, tc.body)
			if tc.redirect != "" {
				res.Header.Set("Location", tc.redirect)
			}
			return res, nil
		})}
		if _, err := source.download(t.Context()); err == nil || tc.calls != n {
			t.Fatal("untrusted release", n, err)
		}
	}
}

func TestInitTargetAndCopyLines(t *testing.T) {
	t.Setenv("KUBECONFIG", "unrelated")
	for _, privileged := range []bool{false, true} {
		path, args, env := k3sInvocation(privileged)
		if !slices.Equal(env, []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C"}) {
			t.Fatal("ambient environment")
		}
		want := []string{"kubectl", "--kubeconfig=/etc/rancher/k3s/k3s.yaml"}
		binary := "/usr/local/bin/k3s"
		if privileged {
			want = append([]string{"-n", "--", binary}, want...)
			binary = "/usr/bin/sudo"
		}
		if path != binary || !slices.Equal(args, want) {
			t.Fatal("target not fixed")
		}
	}
	for _, input := range []string{"", "아무거나\n", "로컬 k3s\n"} {
		var out bytes.Buffer
		s := initSession{desk: desk{out: &out}, reader: bufio.NewScanner(strings.NewReader(input))}
		source := officialBundle{version: "1.2.3", digest: strings.Repeat("a", 64)}
		err := s.automatic(t.Context(), options{"email": "owner@example.org"}, source, func() (bool, error) {
			if input == "로컬 k3s\n" {
				return false, os.ErrNotExist
			}
			return true, nil
		}, func() (kubeRun, error) { t.Fatal("unrelated cluster"); return nil, nil })
		if err == nil || s.run != nil {
			t.Fatal("unapproved")
		}
		if input == "로컬 k3s\n" && (!strings.Contains(out.String(), "\ncurl -fsSL ") || !strings.Contains(out.String(), "\ntongctl init owner@example.org\n") || strings.Contains(out.String(), "sudo install")) {
			t.Fatal("copy lines")
		}
	}
}

func TestInitK3sPermissionFailureStaysLocal(t *testing.T) {
	k := installKit(t)
	k.write(t)
	for _, missing := range []bool{true, false} {
		var out bytes.Buffer
		calls := 0
		s := initSession{desk: desk{out: &out}, admin: "owner@example.org", localServer: true, authenticate: func(context.Context) error { calls++; return os.ErrPermission }, run: func(context.Context, []byte, ...string) ([]byte, error) {
			t.Fatal("unexpected kubectl")
			return nil, nil
		}}
		src := releaseKit(t, k)
		if missing {
			src.transport = releaseTransport(func(*http.Request) (*http.Response, error) { return releaseReply(404, ""), nil })
		}
		err := s.prepareInstall(t.Context(), nil, src)
		if err == nil || missing && calls != 0 || !missing && (calls != 1 || !errors.Is(err, os.ErrPermission)) {
			t.Fatal(missing, calls, err)
		}
	}
}

func TestInitTargetNumbers(t *testing.T) {
	for _, choice := range []string{"1", "2", "q"} {
		var out bytes.Buffer
		s := initSession{desk: desk{out: &out}, reader: bufio.NewScanner(strings.NewReader("\n" + choice + "\n"))}
		got := "q"
		err := s.automatic(t.Context(), options{"email": "owner@example.org"}, officialBundle{}, func() (bool, error) { got = "1"; return false, os.ErrNotExist }, func() (kubeRun, error) { got = "2"; return nil, nil })
		if err == nil || got != choice || strings.Count(out.String(), "번호 입력") != 2 {
			t.Fatal(choice, got, err)
		}
	}
}

func TestInitAdminBeforeSingleTarget(t *testing.T) {
	for _, target := range []string{"로컬 k3s", "현재 컨텍스트"} {
		var out bytes.Buffer
		s := initSession{onlyTarget: target, desk: desk{out: &out}, reader: bufio.NewScanner(strings.NewReader("owner@example.org\n"))}
		got := ""
		_ = s.automatic(t.Context(), nil, officialBundle{}, func() (bool, error) { got = "로컬 k3s"; return false, nil }, func() (kubeRun, error) { got = "현재 컨텍스트"; return nil, nil })
		if got != target || s.admin != "owner@example.org" || !strings.HasPrefix(out.String(), "최초 관리자로") || strings.Contains(out.String(), "번호 입력") {
			t.Fatal(out.String())
		}
	}
}
