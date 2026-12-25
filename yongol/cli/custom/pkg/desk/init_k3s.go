package desk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// https://get.k3s.io/와 k3s-io/k3s@9c065849737a9fb87e82cb63b242531f35c644aa/install.sh를 대조했다.
const installerSHA256 = "458e9226b72420fb539266cb4bed47f1c8f2d0332ce17da5aff4811ba4bd6985"

func (s *initSession) prepareTarget(ctx context.Context, o options) error {
	if o.flag("json") || o.str("profile") != "" {
		return errors.New("init은 대화형 승인이 필요합니다. --json 및 --profile을 빼세요")
	}
	if o.str("email") != "" {
		if err := s.readAdmin(o); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(k3sBinary); !errors.Is(err, os.ErrNotExist) {
		s.onlyTarget = detectTarget(ctx)
		return nil
	}
	if _, err := localKube(); err == nil {
		s.onlyTarget = "현재 컨텍스트"
		return nil
	}
	if runtime.GOOS != "linux" {
		return s.proposeK3s(o)
	}
	fresh := func() error {
		if _, err := localKube(); !errors.Is(err, exec.ErrNotFound) {
			return errors.New("기존 Kubernetes 도구를 확인하세요")
		}
		return freshK3sHost(s.home, os.Lstat)
	}
	return s.setupK3s(ctx, fresh, http.DefaultTransport, installerSHA256, validateSudo, installAfterKubeletCheck, fixedK3s(true))
}

// 부재가 확인될 때만 진행한다. 접근 오류, 깨진 링크, 부분 설치는 기존 상태로 취급한다.
func freshK3sHost(home string, stat func(string) (os.FileInfo, error)) error {
	if !filepath.IsAbs(home) || os.Getenv("KUBECONFIG") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != "" || os.Getenv("K3S_URL") != "" {
		return errors.New("기존 Kubernetes 접속 환경을 확인하세요. k3s를 설치하지 않습니다")
	}
	for _, path := range []string{
		filepath.Join(home, ".kube", "config"), k3sBinary, "/usr/local/bin/kubectl", "/usr/bin/kubectl", "/usr/bin/k3s",
		"/usr/local/bin/k3s-uninstall.sh", "/usr/local/bin/k3s-agent-uninstall.sh", "/usr/local/bin/k3s-killall.sh",
		"/etc/rancher/k3s", "/var/lib/rancher/k3s", "/run/k3s", "/etc/kubernetes", "/usr/bin/kubelet", "/usr/local/bin/kubelet", "/etc/systemd/system/kubelet.service", "/usr/lib/systemd/system/kubelet.service",
		"/etc/systemd/system/k3s.service", "/etc/systemd/system/k3s-agent.service", "/etc/systemd/system/k3s.service.env",
		"/etc/rancher/rke2", "/var/snap/microk8s",
	} {
		if _, err := stat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s 경로에 기존 설치 흔적이 있거나 접근할 수 없습니다. 재설치하지 않습니다", path)
		}
	}
	if info, err := stat("/run/systemd/system"); err != nil || !info.IsDir() {
		return errors.New("systemd가 실행 중인 Linux 환경에서만 k3s를 설치할 수 있습니다")
	}
	return nil
}

// k3s 제거 후 root 전용 빈 디렉터리만 마운트된 채 남을 수 있다.
// 설치 동의와 sudo 인증 후 고정 경로만 확인한다. 파일명은 수집하지 않는다.
func installAfterKubeletCheck(ctx context.Context, script []byte) error {
	if err := checkKubeletDir("/var/lib/kubelet", func() ([]byte, error) {
		cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "--", "/usr/bin/find", "-P", "/var/lib/kubelet", "-maxdepth", "1", "-printf", "%y", "!", "-path", "/var/lib/kubelet", "-quit")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
		return cmd.Output()
	}); err != nil {
		return err
	}
	return runInstaller(ctx, script)
}

func checkKubeletDir(path string, probe func() ([]byte, error)) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return errors.New("kubelet 폴더를 확인할 수 없어 설치를 중단했습니다")
	}
	data, err := probe()
	if err != nil {
		return errors.New("/var/lib/kubelet의 내부를 확인하지 못했습니다. 기존 데이터를 보존하기 위해 중단했습니다")
	}
	if string(data) != "d" {
		return errors.New("/var/lib/kubelet에 기존 항목이 남아 있습니다. 삭제하지 않고 중단했습니다. sudo ls -la /var/lib/kubelet 로 확인하세요")
	}
	return nil
}

func fetchInstaller(ctx context.Context, transport http.RoundTripper, pin string) ([]byte, error) {
	client := http.Client{Timeout: 30 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://get.k3s.io/", nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("공식 k3s 설치 스크립트를 다운로드하지 못했습니다")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("공식 k3s 설치 스크립트 다운로드 실패 (HTTP %d)", res.StatusCode)
	}
	const limit = 256 << 10
	script, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(script) == 0 || len(script) > limit || fmt.Sprintf("%x", sha256.Sum256(script)) != pin {
		return nil, errors.New("k3s 설치 스크립트 SHA256 검증 실패. 설치를 중단했습니다. 최신 tongctl 배포판을 확인하세요")
	}
	return script, nil
}

func installerCommand(ctx context.Context, script []byte) *exec.Cmd {
	// 검증한 메모리의 바이트만 표준 입력으로 보낸다. 호스트의 설치 옵션과 프록시 설정을 전달하지 않는다.
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "--", "/usr/bin/env", "-i", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LANG=C", "/bin/sh", "-s", "-", "server", "--disable=traefik", "--node-name=tongmun")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(script)
	return cmd
}

func runInstaller(ctx context.Context, script []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := installerCommand(ctx, script).Run(); err != nil {
		return errors.New("k3s 설치가 완료되지 않았습니다. 설치 흔적과 서비스 상태를 확인하세요. 자동 재설치하지 않습니다")
	}
	return nil
}

func (s *initSession) setupK3s(ctx context.Context, fresh func() error, transport http.RoundTripper, pin string, authenticate func(context.Context) error, install func(context.Context, []byte) error, probe kubeRun) error {
	if err := fresh(); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "Kubernetes를 찾지 못했습니다. 이 PC에 k3s 서버를 설치하고 부팅 시 자동 실행합니다.")
	fmt.Fprintln(s.out, "설치 옵션  server --disable=traefik --node-name=tongmun")
	if err := s.confirmSetup("이 PC에 k3s를 설치하시겠습니까?"); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "공식 k3s 설치 파일을 내려받아 SHA256을 확인합니다.")
	script, err := fetchInstaller(ctx, transport, pin)
	if err != nil {
		return err
	}
	fmt.Fprintln(s.out, "검증 완료. 관리자 인증이 필요하면 sudo에 비밀번호를 입력하세요.")
	if err := authenticate(ctx); err != nil {
		return err
	}
	if err := fresh(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "k3s를 설치하고 있습니다.")
	if err := install(ctx, script); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "tongmun 노드가 Ready 상태가 될 때까지 기다립니다.")
	wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		raw, err := probe(wait, nil, "get", "node", "tongmun", "--request-timeout=5s", "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
		if err == nil && string(bytes.TrimSpace(raw)) == "True" && wait.Err() == nil {
			s.onlyTarget = "로컬 k3s"
			fmt.Fprintln(s.out, "k3s 준비 완료. 통문 설치를 계속합니다.")
			return nil
		}
		if err := s.pause(wait, 2*time.Second); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("tongmun 노드의 Ready 상태를 확인하지 못했습니다. k3s 상태와 접근 권한을 확인한 다음 tongctl init을 다시 실행하세요")
		}
	}
}
