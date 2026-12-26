package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Unix에서는 셸 전경 작업과 분리한다. 다른 OS에서는 기본 프로세스 옵션을 따른다.
var detachForward = func(*exec.Cmd) {}

func stopForward(cmd *exec.Cmd, done <-chan struct{}) {
	// sudo가 자식인 k3s에도 종료 신호를 전달하도록 먼저 정상 종료를 요청한다.
	if cmd.Process.Signal(os.Interrupt) == nil {
		select {
		case <-done:
			return
		case <-time.After(3 * time.Second):
		}
	}
	_ = cmd.Process.Kill()
}

// 포워딩 대상은 설치한 클러스터의 준비된 통문 파드 하나로 고정한다.
// 파드가 교체되면 kubectl도 종료되므로 새 모드에 이전 연결이 승계되지 않는다.
func (s *initSession) forwardPod(ctx context.Context) (string, error) {
	if s.run == nil || s.uid == "" || s.current == "" {
		return "", errors.New("로컬 연결에 사용할 클러스터를 확인하세요")
	}
	uid, err := s.cluster(ctx)
	if err != nil || uid != s.uid {
		return "", errors.New("로컬 연결 전 클러스터 식별자를 다시 확인할 수 없습니다")
	}
	data, err := s.call(ctx, nil, "get", "pods", "--namespace=tongmun", "--selector=app.kubernetes.io/name=tongmun", "--field-selector=status.phase=Running", "-o", "json")
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string
				DeletionTimestamp *string
			}
			Status struct {
				Conditions []struct{ Type, Status string }
			}
		}
	}
	if err != nil || json.Unmarshal(data, &list) != nil {
		return "", errors.New("통문 파드 조회에 실패했습니다. 컨텍스트와 파드 조회 권한을 확인하세요")
	}
	var pod string
	for _, item := range list.Items {
		name := item.Metadata.Name
		if item.Metadata.DeletionTimestamp != nil || !strings.HasPrefix(name, "tongmun-") || !initNames.MatchString(name) {
			continue
		}
		for _, c := range item.Status.Conditions {
			if c.Type != "Ready" || c.Status != "True" {
				continue
			}
			if pod != "" {
				return "", errors.New("통문 파드가 여러 개입니다. 교체 완료 후 다시 시도하세요")
			}
			pod = name
		}
	}
	if pod == "" {
		return "", errors.New("준비된 통문 파드가 없습니다. 파드 상태를 확인하세요")
	}
	return pod, nil
}

func (s *initSession) forwardCommand(pod string, port int) (*exec.Cmd, error) {
	if port < 1024 || port > 65535 || !strings.HasPrefix(pod, "tongmun-") || !initNames.MatchString(pod) {
		return nil, errors.New("로컬 포트 또는 연결할 파드 이름을 확인하세요")
	}
	var path string
	var prefix, env []string
	if s.container != nil && !s.container.self {
		b := s.container.source(s.uid)
		b.Pod = pod
		b.Port = port
		cmd, e := bridgeCommand(b)
		if e == nil {
			detachForward(cmd)
		}
		return cmd, e
	} else if s.container != nil {
		path, prefix = k3sBinary, []string{"kubectl", "--kubeconfig", s.container.config}
	} else if s.localServer {
		path, prefix, env = k3sInvocation(s.authenticate != nil)
	} else if binary, err := exec.LookPath("kubectl"); err == nil {
		path = binary
	} else {
		binary, err := exec.LookPath("k3s")
		if err != nil {
			return nil, errors.New("kubectl 또는 k3s를 찾지 못했습니다")
		}
		path, prefix = binary, []string{"kubectl"}
	}
	// 설치용 30초 요청 제한은 스트리밍 연결에 쓰지 않는다. 표준 입출력을
	// 터미널과 분리해 tongctl이 종료된 뒤에도 새 브라우저 요청을 받는다.
	args := append(prefix, "--context", s.current, "--namespace=tongmun", "port-forward", "--address=127.0.0.1", "pod/"+pod, strconv.Itoa(port)+":18080")
	cmd := exec.Command(path, args...)
	cmd.Env = env
	detachForward(cmd)
	return cmd, nil
}

// DNS와 프록시를 거치지 않고 브라우저와 동일한 Host로 첫 화면을 검사한다.
func frontReady(ctx context.Context, port int) bool {
	addr := strconv.Itoa(port)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+addr+"/", nil)
	if err != nil {
		return false
	}
	req.Host = "localhost:" + addr
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10},
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	kind, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || kind != "text/html" || res.StatusCode != http.StatusOK {
		return false
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	return err == nil && len(body) <= limit && bytes.Contains(body, []byte("<title>통문</title>")) && bytes.Contains(body, []byte("/api/front/home"))
}

func (s *initSession) startForward(ctx context.Context, port int) error {
	pod, err := s.forwardPod(ctx)
	if err != nil {
		return err
	}
	cmd, err := s.forwardCommand(pod, port)
	if err != nil {
		return err
	}
	return runForward(ctx, cmd, port)
}

func runForward(ctx context.Context, cmd *exec.Cmd, port int) error {
	probe, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("로컬 포트 %d을 사용할 수 없습니다", port)
	}
	_ = probe.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err = cmd.Start(); err != nil {
		return errors.New("통문 로컬 연결 프로세스를 시작하지 못했습니다")
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	ready, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ready.Done():
			stopForward(cmd, done)
			return fmt.Errorf("FrontMan 응답 확인 실패. 통문 파드와 로컬 포트 %d을 확인한 후 tongctl mode local을 다시 실행하세요: %w", port, ready.Err())
		case <-done:
			return errors.New("통문 로컬 연결이 종료되었습니다. 포트와 파드 포워딩 권한을 확인하세요")
		case <-tick.C:
			if frontReady(ready, port) && ready.Err() == nil {
				select {
				case <-done:
					return errors.New("첫 화면 확인 중 통문 로컬 연결이 끊겼습니다")
				default:
					return nil
				}
			}
		}
	}
}
