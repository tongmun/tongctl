package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 실제 systemd 세션, 클러스터, SSH는 쓰지 않는다. 가짜 명령이 동일한
// 테스트 실행 파일의 워커 진입점 및 표준 입력 파이프를 거쳐 모의 서버에 연결한다.
func TestWorkerLaunch(t *testing.T) {
	p := workerInput{UID: "synthetic", Current: "test", Domain: workerTestDomain, Nonce: strings.Repeat("0", 24)}
	if _, err := p.socket(); err != nil {
		t.Skip("systemd 사용자 디렉터리가 없는 환경")
	}
	upstream, data := workerMock(t, true, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	dir := t.TempDir()
	fake := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	fake("systemd-run", `test "$1" = --user
test "$2" = --scope
test "$6" = --
exec "$7"
`)
	end := filepath.Join(dir, "finish")
	t.Setenv("MOCK_END", end)
	fake("kubectl", fmt.Sprintf(`test "$4" = port-forward
test "$6" = deployment/gateman-tongmun
echo 'Forwarding from 127.0.0.1:%d -> 8444'
i=0
while [ ! -f "$MOCK_END" ] && [ "$i" -lt 200 ]; do
 /bin/sleep 0.05
 i=$((i+1))
done
`, upstream.Listener.Addr().(*net.TCPAddr).Port))
	t.Setenv("PATH", dir)
	s := initSession{uid: p.UID, current: p.Current}
	s.run = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if slices.Contains(args, "kube-system") {
			return []byte(p.UID), nil
		}
		if !slices.Contains(args, "gateman-remote-client") || !slices.Contains(args, "--namespace=gateman") || !strings.HasPrefix(args[len(args)-1], "go-template=") {
			t.Fatal(args)
		}
		return json.Marshal(data)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	socket, err := s.startRelayWorker(ctx, p.Domain)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(end, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err = os.Lstat(socket); os.IsNotExist(err) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("포워딩 종료 후 소켓 유지")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
