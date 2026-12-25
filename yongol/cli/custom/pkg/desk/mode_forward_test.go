package desk

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestForwardPod(t *testing.T) {
	const live = `{"metadata":{"name":"tongmun-xyz-123"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	for _, row := range []struct{ uid, pods, want string }{
		{"cluster-1", live, "tongmun-xyz-123"},
		{"cluster-2", live, ""},
		{"cluster-1", live + "," + live, ""},
		{"cluster-1", strings.Replace(live, "True", "False", 1), ""},
		{"cluster-1", strings.Replace(live, "tongmun-xyz-123", "wrong-xyz", 1), ""},
		{"cluster-1", strings.Replace(live, `"name":`, `"deletionTimestamp":"now","name":`, 1), ""},
	} {
		s := &initSession{current: "test", uid: "cluster-1"}
		s.run = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
			if args[1] != "test" {
				t.Fatal(args)
			}
			if slices.Contains(args, "kube-system") {
				return []byte(row.uid), nil
			}
			if !slices.Contains(args, "--namespace=tongmun") || !slices.Contains(args, "--selector=app.kubernetes.io/name=tongmun") || !slices.Contains(args, "--field-selector=status.phase=Running") {
				t.Fatal(args)
			}
			return []byte(`{"items":[` + row.pods + `]}`), nil
		}
		pod, err := s.forwardPod(t.Context())
		if pod != row.want || (err == nil) != (row.want != "") {
			t.Fatalf("%+v returned %q, %v", row, pod, err)
		}
	}
}

func TestForwardCommand(t *testing.T) {
	s := &initSession{current: "test", localServer: true}
	for _, privileged := range []bool{false, true} {
		if privileged {
			s.authenticate = validateSudo
		}
		cmd, err := s.forwardCommand("tongmun-123", 20123)
		if err != nil {
			t.Fatal(err)
		}
		path, prefix, env := k3sInvocation(privileged)
		want := append([]string{path}, prefix...)
		want = append(want, "--context", "test", "--namespace=tongmun", "port-forward", "--address=127.0.0.1", "pod/tongmun-123", "20123:18080")
		if !slices.Equal(cmd.Args, want) || !slices.Equal(cmd.Env, env) {
			t.Fatal(cmd.Args)
		}
	}
	for _, port := range []int{0, -1, 80, 65536} {
		if _, err := s.forwardCommand("tongmun-123", port); err == nil {
			t.Errorf("accepted port %d", port)
		}
	}
	if _, err := s.forwardCommand("tongmun-123/other", 18080); err == nil {
		t.Fatal("accepted bad pod")
	}
	s.localServer = false
	// PATH에 시험용 실행 파일 하나만 두고 명령의 구성만 확인한다.
	d := t.TempDir()
	if err := os.Symlink(os.Args[0], filepath.Join(d, "kubectl")); err != nil {
		t.Skip(err)
	}
	t.Setenv("PATH", d)
	cmd, err := s.forwardCommand("tongmun-123", 18080)
	if err != nil || cmd.Path != filepath.Join(d, "kubectl") || cmd.Env != nil || cmd.Args[1] != "--context" {
		t.Fatalf("unexpected command %v %v", cmd, err)
	}
}

const forwardPage = "<title>통문</title><script>fetch('/api/front/home')</script>"

func TestForwardFrontReady(t *testing.T) {
	for _, row := range []struct {
		status     int
		kind, body string
		want       bool
	}{
		{200, "text/html; charset=utf-8", forwardPage, true},
		{200, "text/html", "<title>통문</title>로그인", false},
		{200, "text/plain", forwardPage, false},
		{401, "text/html", forwardPage, false},
		{302, "text/html", forwardPage, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Host, "localhost:") || r.URL.Path != "/" || r.Method != "GET" {
				t.Errorf("unexpected request %s %s", r.Host, r.URL.Path)
			}
			w.Header().Set("Content-Type", row.kind)
			if row.status == 302 {
				w.Header().Set("Location", "/login")
			}
			w.WriteHeader(row.status)
			_, _ = fmt.Fprint(w, row.body)
		}))
		port := srv.Listener.Addr().(*net.TCPAddr).Port
		if got := frontReady(t.Context(), port); got != row.want {
			t.Errorf("%+v returned %v", row, got)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		if err := runForward(t.Context(), cmd, port); err == nil || cmd.Process != nil {
			t.Error("started second connection")
		}
		srv.Close()
	}
}

func TestForwardChild(t *testing.T) {
	if os.Getenv("TEST_FORWARD_CHILD") != "1" {
		return
	}
	addr := os.Getenv("TEST_FORWARD_ADDR")
	if addr == "" {
		return
	}
	server := &http.Server{Addr: addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, forwardPage)
	})}
	time.AfterFunc(10*time.Second, func() { _ = server.Close() })
	_ = server.ListenAndServe()
}

func TestForwardSurvivesInit(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestForwardChild$")
	cmd.Env = append(os.Environ(), "TEST_FORWARD_CHILD=1", "TEST_FORWARD_ADDR=127.0.0.1:"+strconv.Itoa(port))
	detachForward(cmd)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	err = runForward(ctx, cmd, port)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if !frontReady(t.Context(), port) {
		t.Fatal("forwarding stopped with init")
	}
}
