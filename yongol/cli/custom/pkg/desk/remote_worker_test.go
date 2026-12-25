package desk

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const workerTestDomain = "tm.example.org"

// 발급은 테스트 메모리에서만 한다. 실제 Kubernetes나 SSH에 접속하지 않는다.
func workerMock(t *testing.T, require bool, h http.Handler) (*httptest.Server, map[string][]byte) {
	t.Helper()
	keys, err := newInitTLS()
	if err != nil {
		t.Fatal(err)
	}
	pair := keys["gateman/gateman-tongmun-tls"]
	cert, err := tls.X509KeyPair(pair["tls.crt"], pair["tls.key"])
	if err != nil {
		t.Fatal(err)
	}
	ca := x509.NewCertPool()
	if !ca.AppendCertsFromPEM(pair["verify-ca.crt"]) {
		t.Fatal("CA")
	}
	upstream := httptest.NewUnstartedServer(h)
	upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, ClientCAs: ca}
	if require {
		upstream.TLS.ClientAuth = tls.RequireAndVerifyClientCert
	}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	return upstream, keys["tongmun/verify-bootstrap-gate"]
}

func TestWorkerProxy(t *testing.T) {
	var received atomic.Int32
	upstream, data := workerMock(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.TLS.ServerName != workerServerName || r.TLS.Version != tls.VersionTLS13 || r.ProtoMajor != 1 || r.Host != workerTestDomain || len(r.Header.Values(workerViewer)) != 1 || r.Header.Get(workerViewer) != "8.8.8.8" {
			t.Error("mTLS 또는 출처 전달 오류")
		}
		if r.URL.Path == "/ws" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.CloseNow()
			_ = c.Write(r.Context(), websocket.MessageText, []byte("ready"))
			_, _, _ = c.Read(r.Context())
			return
		}
		if r.Header.Get("Tongctl-Setup") != strings.Repeat("a", 64) || r.Header.Get("Cookie") != "test=ok" || r.Header.Get("Authorization") != "Bearer synthetic" || r.URL.RawQuery != "a=1&b=%20" {
			t.Error("요청 전달 오류")
		}
		w.WriteHeader(204)
	}))
	config, err := workerCredentials(data)
	if err != nil {
		t.Fatal(err)
	}
	proxy := workerProxy(workerTestDomain, upstream.Listener.Addr().String(), config)
	for _, row := range []struct {
		k, v string
		want int
	}{
		{"", "", 204}, {"Host", "tm.other.org", 403}, {workerViewer, "invalid", 403}, {workerViewer, "10.0.0.8", 403}, {workerViewer, "", 403}, {"duplicate", "8.8.8.8", 403}, {"X-Tongmun-Email", "user", 403}, {"X_Forwarded_For", "addr", 403}, {"Upgrade", "h2c", 400},
	} {
		r := httptest.NewRequest("POST", "/api/tongmun/session?a=1&b=%20", nil)
		r.Host = workerTestDomain
		r.Header.Set(workerViewer, "8.8.8.8")
		r.Header.Set("Tongctl-Setup", strings.Repeat("a", 64))
		r.Header.Set("Cookie", "test=ok")
		r.Header.Set("Authorization", "Bearer synthetic")
		switch row.k {
		case "":
		case "Host":
			r.Host = row.v
		case "duplicate":
			r.Header.Add(workerViewer, row.v)
		default:
			r.Header.Set(row.k, row.v)
		}
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		if w.Code != row.want {
			t.Errorf("%s returned %d", row.k, w.Code)
		}
	}
	gateway := httptest.NewServer(proxy)
	defer gateway.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	headers := http.Header{}
	headers.Set(workerViewer, "8.8.8.8")
	c, _, err := websocket.Dial(ctx, "ws://"+gateway.Listener.Addr().String()+"/ws", &websocket.DialOptions{Host: workerTestDomain, HTTPHeader: headers})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, b, err := c.Read(ctx)
	if err != nil || string(b) != "ready" || received.Load() != 2 {
		t.Fatal("WSS 전달 실패", err, received.Load())
	}
}

func TestWorkerMTLSRequired(t *testing.T) {
	for _, require := range []bool{false, true} {
		server, data := workerMock(t, require, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("HTTP 요청 전달 금지") }))
		c, err := workerCredentials(data)
		if err != nil {
			t.Fatal(err)
		}
		if require {
			c.ServerName = "wrong.example.org"
		}
		if conn, err := workerDial(c)(t.Context(), "tcp4", server.Listener.Addr().String()); err == nil {
			conn.Close()
			t.Fatal("인증 불일치 허용")
		}
		data["tls.key"] = nil
		if _, err := workerCredentials(data); err == nil {
			t.Fatal("키 누락 허용")
		}
	}
}

func TestWorkerScope(t *testing.T) {
	p := workerInput{UID: "cluster-1", Current: "ctx", Domain: workerTestDomain, Nonce: strings.Repeat("ab", 12), Local: true, Privileged: true}
	socket, err := p.socketAt("/run/user/1000")
	if err != nil || len(socket) > 104 || !strings.HasSuffix(socket, ".sock") {
		t.Fatal(socket, err)
	}
	cmd, err := p.portCommand()
	if err != nil || cmd.Path != "/usr/bin/sudo" || !slices.Contains(cmd.Args, "-n") || !slices.Contains(cmd.Args, "--address=127.0.0.1") || !slices.Contains(cmd.Args, "deployment/gateman-tongmun") || cmd.Args[len(cmd.Args)-1] != ":8444" {
		t.Fatal("잘못된 전달 대상")
	}
	p.Nonce = "../test"
	if _, err := p.socketAt("/run/user/1000"); err == nil {
		t.Fatal("잘못된 경로 허용")
	}
	for _, v := range []string{"0", "65536", "23", "123/a", "-1"} {
		if workerAddress("Forwarding from 127.0.0.1:"+v+" -> 8444") != "" {
			t.Error(v)
		}
	}
	for _, state := range []string{"inactive", "active"} {
		stop := false
		err := stopWorkerScope(t.Context(), p.UID, func(ctx context.Context, exe string, args ...string) (string, error) {
			if exe != "systemctl" || !slices.Contains(args, "--user") || !slices.Contains(args, relayWorkerUnit(p.UID)) {
				return "", errors.New("unit")
			}
			if slices.Contains(args, "stop") {
				stop = true
				return "", nil
			}
			if slices.Contains(args, "--property=ActiveState") {
				return state, nil
			}
			return "loaded", nil
		})
		if !stop || (err == nil) != (state == "inactive") {
			t.Error(state, err)
		}
	}
}

func TestWorkerPortHelper(t *testing.T) {
	if os.Getenv("TEST_WORKER_GATE_PORT") == "" {
		return
	}
	fmt.Println("Forwarding from 127.0.0.1:" + os.Getenv("TEST_WORKER_GATE_PORT") + " -> 8444")
	time.Sleep(12 * time.Second)
}

func TestWorkerSocket(t *testing.T) {
	server, data := workerMock(t, true, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	p := workerInput{Domain: workerTestDomain, Credential: data}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerPortHelper$")
	cmd.Env = append(os.Environ(), fmt.Sprintf("TEST_WORKER_GATE_PORT=%d", server.Listener.Addr().(*net.TCPAddr).Port))
	socket := filepath.Join(t.TempDir(), "gate.sock")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runWorker(ctx, p, socket, cmd) }()
	for {
		select {
		case err := <-done:
			t.Fatal("worker", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
		if info, err := os.Stat(socket); err == nil && info.Mode().Perm() == 0600 {
			break
		}
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+workerTestDomain+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(workerViewer, "8.8.8.8")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal(resp.StatusCode)
	}
	cancel()
	select {
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not terminate")
	case <-done:
	}
	if _, err = os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Error("stale socket")
	}
}
