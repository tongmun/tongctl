package desk

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

func wizardSession(input, admin string, port int) (*initSession, *strings.Builder) {
	out := new(strings.Builder)
	return &initSession{desk: desk{out: out}, reader: bufio.NewScanner(strings.NewReader(input)), admin: admin, previousPort: port}, out
}

func wizardListener(t *testing.T) (net.Listener, int) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l, l.Addr().(*net.TCPAddr).Port
}

func TestModeWizardLocal(t *testing.T) {
	busy, used := wizardListener(t)
	defer busy.Close()
	free, port := wizardListener(t)
	free.Close()
	s, out := wizardSession(fmt.Sprintf("3\n\nabc\n0\n1023\n65536\n%d\n%d\n", used, port), "", 0)
	got, err := s.chooseMode(t.Context(), "")
	if err != nil || got != (modeChoice{mode: "local", port: port, admin: wizardLocalAdmin}) {
		t.Fatal(got, err)
	}
	text := out.String()
	if strings.Count(text, "포트 [18080]") != 6 || !strings.Contains(text, "사용할 수 없습니다") || strings.Contains(text, "Google") || strings.Contains(text, "이메일") {
		t.Fatal(text)
	}
	s, out = wizardSession("\n", "admin@example.com", port)
	got, err = s.chooseMode(t.Context(), "local")
	if err != nil || got.port != port || got.admin != s.admin || strings.Contains(out.String(), "선택 [1]") {
		t.Fatal(got, err, out)
	}
}

func TestModeWizardDefault(t *testing.T) {
	s, out := wizardSession("\n\n", "", 0)
	got, err := s.chooseMode(t.Context(), "")
	// 시험 호스트에서 18080을 이미 쓰고 있다면 포트를 다시 물은 뒤 EOF로 중단해야 한다.
	if err != nil && strings.Contains(out.String(), "18080번 포트를 사용할 수 없습니다") && strings.Count(out.String(), "포트 [18080]") == 2 {
		return
	}
	if err != nil || got.port != 18080 || got.mode != "local" {
		t.Fatal(got, err, out)
	}
}

func TestModeWizardRemote(t *testing.T) {
	s, out := wizardSession("2\n9\n3\n\ninvalid\nlocal@localhost.invalid\nAdmin@Example.COM\nhttps://demo.example.com\nDemo.Example.COM\n", "", 0)
	got, err := s.chooseMode(t.Context(), "")
	want := modeChoice{mode: "remote", admin: "admin@example.com", domain: "demo.example.com"}
	if err != nil || got != want || !strings.Contains(out.String(), "https://demo.example.com/v1/login") || s.admin != "" {
		t.Fatal(got, err, out)
	}
	s, out = wizardSession("demo.example.com\n", want.admin, 0)
	if got, err = s.chooseMode(t.Context(), "remote"); err != nil || got != want || strings.Contains(out.String(), "이메일") {
		t.Fatal(got, err, out)
	}
	s, _ = wizardSession("admin@example.com\ndemo.example.com\n", wizardLocalAdmin, 0)
	if got, err = s.chooseMode(t.Context(), "remote"); err != nil || got != want || s.admin != wizardLocalAdmin {
		t.Fatal(got, err)
	}
}

func TestModeWizardDomain(t *testing.T) {
	for _, name := range []string{"", "localhost", "test.localhost", "127.0.0.1", "::1", "http://x.com", "abc@x.com", "x.com:443", "x.com/path", "x.com?query", "x.com#fragment", "*.com", "-x.com", "x-.com", "x..com", strings.Repeat("a", 64) + ".com", strings.Repeat("abc.", 64) + "com"} {
		if wizardDomain(name) {
			t.Errorf("accepted %q", name)
		}
	}
	for _, name := range []string{"jw.tongmun.com", "xn--3e0b707e.xn--3e0b707e", "a-b.domain.co.kr"} {
		if !wizardDomain(name) {
			t.Errorf("rejected %q", name)
		}
	}
}

func TestModeWizardStop(t *testing.T) {
	for _, input := range []string{"", "\n", "q\n", "1\nq\n", "2\nq\n", "2\n3\nadmin@example.com\nq\n"} {
		s, _ := wizardSession(input, "", 0)
		if _, err := s.chooseMode(t.Context(), ""); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	s, _ := wizardSession("\n\n", "", 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.chooseMode(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestModeAdvancedUnavailable(t *testing.T) {
	for _, option := range []string{"1", "2"} {
		s, out := wizardSession("2\n"+option+"\n", "", 0)
		_, err := s.chooseMode(t.Context(), "")
		if err == nil || !strings.Contains(err.Error(), "준비 중") || !strings.Contains(out.String(), "CloudFront") || strings.Contains(out.String(), "이메일") {
			t.Fatal(err, out)
		}
	}
}
