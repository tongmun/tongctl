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

func TestInitK3sFreshHost(t *testing.T) {
	for _, key := range []string{"KUBECONFIG", "KUBERNETES_SERVICE_HOST", "K3S_URL"} {
		t.Setenv(key, "")
	}
	dir, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var blocked string
	stat := func(path string) (os.FileInfo, error) {
		if path == blocked {
			return nil, os.ErrPermission
		}
		if path == "/run/systemd/system" {
			return dir, nil
		}
		return nil, os.ErrNotExist
	}
	if err := freshK3sHost("/example", stat); err != nil {
		t.Fatal(err)
	}
	for _, blocked = range []string{"/example/.kube/config", k3sBinary, "/etc/rancher/k3s", "/var/lib/rancher/k3s", "/etc/kubernetes", "/etc/systemd/system/k3s.service", "/run/systemd/system"} {
		if freshK3sHost("/example", stat) == nil {
			t.Fatal(blocked)
		}
	}
	blocked = ""
	t.Setenv("KUBECONFIG", "/example/old")
	if freshK3sHost("/example", stat) == nil {
		t.Fatal("configured cluster")
	}
}

func TestInitK3sColdStart(t *testing.T) {
	const script = "fake installer"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
	for _, tc := range []struct{ stage, input, want string }{
		{"eof", "", "check"},
		{"cancel", "no\n", "check"},
		{"retry", "?\nn\n", "check"},
		{"existing", "y\n", "check"},
		{"bad hash", "y\n", "check get"},
		{"redirect", "y\n", "check get"},
		{"sudo failure", "y\n", "check get auth"},
		{"changed", "y\n", "check get auth check"},
		{"install failure", "y\n", "check get auth check install"},
		{"not ready", "y\n", "check get auth check install probe"},
		{"ok", "\n", "check get auth check install probe probe probe"},
		{"ok", "yes\n", "check get auth check install probe probe probe"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			var calls []string
			var output bytes.Buffer
			record := func(step string) { calls = append(calls, step) }
			stop := errors.New("stop")
			s := initSession{desk: desk{out: &output, pause: func(context.Context, time.Duration) error {
				if tc.stage == "not ready" {
					return stop
				}
				return nil
			}}, reader: bufio.NewScanner(strings.NewReader(tc.input))}
			fresh := func() error {
				record("check")
				if tc.stage == "existing" || tc.stage == "changed" && len(calls) > 1 {
					return stop
				}
				return nil
			}
			client := releaseTransport(func(r *http.Request) (*http.Response, error) {
				record("get")
				if r.URL.String() != "https://get.k3s.io/" || r.Method != "GET" {
					t.Fatal(r.URL)
				}
				if tc.stage == "redirect" {
					res := releaseReply(302, "")
					res.Header.Set("Location", "https://example.org/")
					return res, nil
				}
				if tc.stage == "bad hash" {
					return releaseReply(200, script+" "), nil
				}
				return releaseReply(200, script), nil
			})
			auth := func(context.Context) error {
				record("auth")
				if tc.stage == "sudo failure" {
					return stop
				}
				return nil
			}
			install := func(_ context.Context, b []byte) error {
				record("install")
				if string(b) != script {
					t.Fatal("changed script")
				}
				if tc.stage == "install failure" {
					return stop
				}
				return nil
			}
			tries := 0
			probe := func(_ context.Context, in []byte, args ...string) ([]byte, error) {
				record("probe")
				if len(in) != 0 || !slices.Equal(args[:3], []string{"get", "node", "tongmun"}) || !strings.Contains(args[len(args)-1], "Ready") {
					t.Fatal(args)
				}
				tries++
				if tries == 1 {
					return nil, stop
				}
				if tries == 2 {
					return []byte("False"), nil
				}
				return []byte("True"), nil
			}
			err := s.setupK3s(t.Context(), fresh, client, digest, auth, install, probe)
			if (err == nil) != (tc.stage == "ok") || (s.onlyTarget == "로컬 k3s") != (tc.stage == "ok") || strings.Join(calls, " ") != tc.want {
				t.Fatalf("%v %v", err, calls)
			}
		})
	}
}

func TestInitK3sPinnedCommand(t *testing.T) {
	cmd := installerCommand(t.Context(), []byte("verified"))
	b, err := io.ReadAll(cmd.Stdin)
	if err != nil || string(b) != "verified" || cmd.Dir != "/" || !slices.Equal(cmd.Env, []string{"PATH=/usr/bin:/bin", "LANG=C"}) || strings.Join(cmd.Args, " ") != "/usr/bin/sudo -n -- /usr/bin/env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LANG=C /bin/sh -s - server --disable=traefik --node-name=tongmun" {
		t.Fatal("unexpected host command")
	}
}

func TestInitK3sResidualDirectory(t *testing.T) {
	d := t.TempDir()
	for _, tc := range []struct {
		out string
		err error
		ok  bool
	}{
		{"d", nil, true}, {"df", nil, false}, {"dd", nil, false}, {"l", nil, false}, {"", nil, false}, {"d", os.ErrPermission, false},
	} {
		if e := checkKubeletDir(d, func() ([]byte, error) { return []byte(tc.out), tc.err }); (e == nil) != tc.ok {
			t.Fatal(tc.out, e)
		}
	}
	never := func() ([]byte, error) { t.Fatal("unexpected probe"); return nil, nil }
	if e := checkKubeletDir(d+"/missing", never); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(d, d+"/link"); e != nil {
		t.Fatal(e)
	}
	if checkKubeletDir(d+"/link", never) == nil {
		t.Fatal("symlink")
	}
}
