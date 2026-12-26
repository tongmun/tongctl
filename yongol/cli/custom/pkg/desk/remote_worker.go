package desk

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const workerMarker = "TONGCTL_INTERNAL_GATE_RELAY"

type workerInput struct {
	Bridge                      containerBridge
	Rootless                    bool
	UID, Current, Domain, Nonce string
	Local, Privileged           bool
	Credential                  map[string][]byte
}

func relayWorkerUnit(uid string) string { return relayID(uid) + "-worker.scope" }

// systemd 사용자 런타임 디렉터리에 무작위 이름만 허용한다.
// 소켓 경로는 워커가 직접 계산한다. stdin으로 임의 경로를 지정할 수 없다.
func (p workerInput) socket() (string, error) {
	root := "/run/user/" + strconv.Itoa(os.Getuid())
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || !workerOwned(info) {
		return "", errors.New("사용자 전용 systemd 런타임 경로를 확인하세요")
	}
	return p.socketAt(root)
}

var workerOwned = func(os.FileInfo) bool { return false }

func (p workerInput) socketAt(root string) (string, error) {
	nonce, err := hex.DecodeString(p.Nonce)
	socket := filepath.Join(root, relayID(p.UID)+"-"+p.Nonce+".sock")
	if err != nil || len(nonce) != 12 || !initNames.MatchString(p.UID) || p.Current == "" || strings.ContainsAny(p.Current, "\r\n\x00") ||
		!wizardDomain(p.Domain) || p.Domain != strings.ToLower(p.Domain) || len(socket) > 104 || !relaySocketPath.MatchString(socket) {
		return "", errors.New("릴레이 클러스터·도메인·소켓 정보 오류")
	}
	return socket, nil
}

func stopRelayWorker(ctx context.Context, uid string) error {
	return stopWorkerScope(ctx, uid, runRelayCmd)
}

func stopWorkerScope(ctx context.Context, uid string, run relayCommand) error {
	if !initNames.MatchString(uid) {
		return errors.New("클러스터 식별자 오류")
	}
	unit := relayWorkerUnit(uid)
	state, err := run(ctx, "systemctl", "--user", "show", unit, "--property=LoadState", "--value")
	if state == "not-found" {
		return nil
	}
	if err != nil || state != "loaded" {
		return errors.New("GateMan 중계 상태 확인 실패")
	}
	if _, err = run(ctx, "systemctl", "--user", "stop", unit); err != nil {
		return errors.New("GateMan 중계 중단 실패")
	}
	state, err = run(ctx, "systemctl", "--user", "show", unit, "--property=ActiveState", "--value")
	if err == nil && state == "inactive" {
		return nil
	}
	loaded, _ := run(ctx, "systemctl", "--user", "show", unit, "--property=LoadState", "--value")
	if loaded != "not-found" {
		return errors.New("GateMan 중계 중단 확인 실패")
	}
	return nil
}

func (s *initSession) startRelayWorker(ctx context.Context, domain string) (string, error) {
	uid, err := s.cluster(ctx)
	if err != nil || uid != s.uid || runtime.GOOS != "linux" {
		return "", errors.New("GateMan 중계 대상 확인 실패")
	}
	var random [12]byte
	if _, err = rand.Read(random[:]); err != nil {
		return "", err
	}
	p := workerInput{UID: uid, Current: s.current, Domain: domain, Nonce: hex.EncodeToString(random[:]), Local: s.localServer, Privileged: s.authenticate != nil}
	if s.container != nil {
		if s.container.self {
			p.Rootless = true
		} else {
			p.Bridge = s.container.source(uid)
		}
	}
	socket, err := p.socket()
	if err != nil {
		return "", err
	}
	const selected = `go-template={"ca.crt":"{{index .data "ca.crt"}}","tls.key":"{{index .data "tls.key"}}","tls.crt":"{{index .data "tls.crt"}}"}`
	raw, err := s.call(ctx, nil, "get", "secret", "gateman-remote-client", "--namespace=gateman", "-o", selected)
	defer clear(raw)
	if err != nil || json.Unmarshal(raw, &p.Credential) != nil || len(p.Credential) != 3 {
		return "", errors.New("GateMan 전용 중계 인증서를 확인할 수 없습니다")
	}
	defer clear(p.Credential["tls.key"])
	if _, err = workerCredentials(p.Credential); err != nil {
		return "", err
	}
	payload, err := json.Marshal(p)
	if err != nil || len(payload) > 128<<10 {
		return "", errors.New("GateMan 중계 인증 자료 형식 오류")
	}
	// 인증 자료는 인자·환경·설정 파일을 거치지 않는다.
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command("systemd-run", "--user", "--scope", "--collect", "--quiet", "--unit="+relayWorkerUnit(uid), "--", exe)
	cmd.Env = append(os.Environ(), workerMarker+"=1")
	cmd.Stdin = bytes.NewReader(payload)
	detachForward(cmd)
	if err = cmd.Start(); err != nil {
		return "", errors.New("GateMan 사용자 중계 시작 실패")
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); clear(payload); close(done) }()
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", errors.New("GateMan 상호 TLS 준비 시간 초과")
		case <-done:
			return "", errors.New("GateMan 포워딩과 상호 TLS를 확인하지 못했습니다. 사용자 systemd, kubectl 권한 및 중계 인증서를 확인하세요")
		case <-tick.C:
			conn, e := net.DialTimeout("unix", socket, 300*time.Millisecond)
			if e == nil {
				conn.Close()
				return socket, nil
			}
		}
	}
}

func (p workerInput) portCommand() (*exec.Cmd, error) {
	var path string
	var prefix, env []string
	if p.Bridge.Name != "" {
		if p.Bridge.UID != p.UID || p.Bridge.Pod != "" || p.Bridge.Port != 0 || p.Rootless || p.Local {
			return nil, errContainerTarget
		}
		return bridgeCommand(p.Bridge)
	} else if p.Rootless {
		home, e := os.UserHomeDir()
		if e != nil || !filepath.IsAbs(home) {
			return nil, errContainerTarget
		}
		path, prefix = k3sBinary, []string{"kubectl", "--kubeconfig", filepath.Join(home, ".kube", "k3s.yaml")}
	} else if p.Local {
		path, prefix, env = k3sInvocation(p.Privileged)
	} else if binary, err := exec.LookPath("kubectl"); err == nil {
		path = binary
	} else {
		binary, err := exec.LookPath("k3s")
		if err != nil {
			return nil, err
		}
		path, prefix = binary, []string{"kubectl"}
	}
	args := append(prefix, "--context", p.Current, "--namespace=gateman", "port-forward", "--address=127.0.0.1", "deployment/gateman-tongmun", ":8444")
	cmd := exec.Command(path, args...)
	cmd.Env = env
	return cmd, nil
}

func workerAddress(line string) string {
	const prefix = "Forwarding from 127.0.0.1:"
	const suffix = " -> 8444"
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
		return ""
	}
	port := strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix)
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n < 1024 || strconv.Itoa(int(n)) != port {
		return ""
	}
	return "127.0.0.1:" + port
}

func runWorker(ctx context.Context, p workerInput, socket string, cmd *exec.Cmd) error {
	conf, err := workerCredentials(p.Credential)
	if err != nil {
		return err
	}
	clear(p.Credential["tls.key"])
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	address := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		r := bufio.NewScanner(out)
		if r.Scan() {
			address <- workerAddress(r.Text())
		}
		_, _ = io.Copy(io.Discard, out)
		_ = cmd.Wait()
		close(done)
	}()
	defer stopForward(cmd, done)
	ready, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	var addr string
	select {
	case <-ready.Done():
		return ready.Err()
	case <-done:
		return errors.New("GateMan 포워딩 실패")
	case addr = <-address:
		if addr == "" {
			return errors.New("GateMan 포워딩 포트 확인 실패")
		}
	}
	conn, err := workerDial(conf)(ready, "tcp4", addr)
	if err != nil {
		return err
	}
	conn.Close()
	network := "unix"
	if socket == "127.0.0.1:18444" {
		network = "tcp4"
	}
	listener, err := net.Listen(network, socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if network == "unix" {
		if err = os.Chmod(socket, 0600); err != nil {
			return err
		}
	}
	server := http.Server{Handler: workerProxy(p.Domain, addr, conf), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	defer server.Close()
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return errors.New("GateMan 포워딩 종료")
	case err := <-failed:
		return err
	}
}

// 전용 자식 프로세스만 진입한다. 상위 명령은 서버와 SSH를 함께 중단할 수 있다.
func workerMain(origin bool) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var p workerInput
	stdin, err := os.Stdin.Stat()
	if err != nil || stdin.Mode()&os.ModeNamedPipe == 0 {
		return errors.New("파이프 입력 필요")
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, (128<<10)+1))
	defer clear(raw)
	if err != nil || len(raw) > 128<<10 || json.Unmarshal(raw, &p) != nil {
		return errors.New("잘못된 중계 설정")
	}
	clear(raw)
	if origin {
		if p.Rootless || p.Bridge.Name != "" || !wizardDomain(p.Domain) || !initNames.MatchString(p.Current) || !initNames.MatchString(p.UID) {
			return errGatePlan
		}
		cmd, err := p.portCommand()
		if err != nil {
			return err
		}
		return runWorker(ctx, p, "127.0.0.1:18444", cmd)
	}
	socket, err := p.socket()
	if err != nil {
		return err
	}
	cmd, err := p.portCommand()
	if err != nil {
		return err
	}
	return runWorker(ctx, p, socket, cmd)
}
