package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type relayCommand func(context.Context, string, ...string) (string, error)

func runRelayCmd(ctx context.Context, executable string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, executable, args...).Output()
	return strings.TrimSpace(string(data)), err
}

// systemd의 사용자 관리자만 사용한다. 다른 SSH 연결을 PID나 포트로 찾아 종료하지 않는다.
func stopSSH(ctx context.Context, uid string, run relayCommand) error {
	if !initNames.MatchString(uid) {
		return errors.New("클러스터 식별자가 필요합니다")
	}
	unit := relayID(uid) + ".service"
	state, err := run(ctx, "systemctl", "--user", "show", unit, "--property=LoadState", "--value")
	if state == "not-found" {
		return nil
	}
	if err != nil || state != "loaded" {
		return errors.New("사용자 SSH 릴레이 상태를 확인하지 못했습니다. systemd 사용자 세션을 확인하세요")
	}
	if _, err = run(ctx, "systemctl", "--user", "stop", unit); err != nil {
		return errors.New("통문 SSH 터널 중단 실패")
	}
	state, err = run(ctx, "systemctl", "--user", "show", unit, "--property=ActiveState", "--value")
	if state != "inactive" || err != nil {
		loaded, _ := run(ctx, "systemctl", "--user", "show", unit, "--property=LoadState", "--value")
		if loaded != "not-found" {
			return errors.New("통문 SSH 터널 중단 여부를 확인하지 못했습니다")
		}
	}
	return nil
}

func stopRelay(ctx context.Context, uid string) error {
	err := stopSSH(ctx, uid, runRelayCmd)
	return errors.Join(err, stopRelayWorker(ctx, uid))
}

var relaySocketPath = regexp.MustCompile(`^/[A-Za-z0-9_.@/-]+$`)

func sshRelayArgs(uid, bin, dir, instance, ip, socket string) ([]string, error) {
	if !initNames.MatchString(uid) || !filepath.IsAbs(bin) || !filepath.IsAbs(dir) || !relayInstanceID.MatchString(instance) || !relayPublicIP(ip) || !relaySocketPath.MatchString(socket) || filepath.Clean(socket) != socket || len(socket) > 104 {
		return nil, errors.New("SSH 릴레이 대상 또는 소켓 경로 오류")
	}
	// -f와 ExitOnForwardFailure를 함께 사용하면 원격 리스너가 열려야
	// 부모 프로세스가 성공으로 끝난다. 재연결도 동일한 지문과 키를 사용한다.
	return []string{
		"--user", "--quiet", "--collect", "--unit=" + relayID(uid) + ".service", "--service-type=forking",
		"--property=BindsTo=" + relayWorkerUnit(uid), "--property=After=" + relayWorkerUnit(uid),
		"--property=Restart=always", "--property=RestartSec=15s", "--property=TimeoutStartSec=30s",
		"--property=NoNewPrivileges=yes", "--property=StandardOutput=null", "--property=StandardError=null",
		"--", bin, "-4", "-f", "-N", "-n", "-T", "-F", "/dev/null", "-i", filepath.Join(dir, "identity"),
		"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "ForwardAgent=no",
		"-o", "StrictHostKeyChecking=yes", "-o", "GlobalKnownHostsFile=/dev/null", "-o", "UpdateHostKeys=no",
		"-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "HostKeyAlias=" + instance,
		"-o", "UserKnownHostsFile=" + filepath.Join(dir, instance+".hosts"),
		"-o", "ConnectTimeout=10", "-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"-R", "127.0.0.1:18444:" + socket, "tm-web@" + ip,
	}, nil
}

func (s *initSession) startRelay(ctx context.Context, domain, instanceID, publicIPv4, consoleOutput string) (err error) {
	if runtime.GOOS != "linux" || !relayPublicIP(publicIPv4) {
		return errors.New("Linux 또는 WSL의 유효한 바스티온 연결 환경이 필요합니다")
	}
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return errors.New("OpenSSH 클라이언트 설치를 확인하세요")
	}
	dir, err := relayDir(s.uid, domain)
	if err != nil {
		return err
	}
	if _, err = relayHostPin(dir, instanceID, consoleOutput); err != nil {
		return err
	}
	key, err := os.Lstat(filepath.Join(dir, "identity"))
	if err != nil || !key.Mode().IsRegular() || key.Mode().Perm() != 0600 {
		return errors.New("SSH 전용 키가 없거나 권한이 올바르지 않습니다")
	}
	uid, err := s.cluster(ctx)
	if err != nil || uid != s.uid {
		return errors.New("릴레이 연결 전 클러스터 식별자 불일치")
	}
	dep, err := s.get(ctx, installResource{ns: "gateman", kind: "Deployment", name: "gateman-tongmun"})
	ann := child(dep, "metadata", "annotations")
	if err != nil || word(ann, modeKey) != "remote" || word(ann, domainKey) != domain || !workloadReady(dep) {
		return errors.New("해당 도메인의 원격 GateMan이 준비되지 않았습니다")
	}
	if err = stopRelay(ctx, s.uid); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			err = errors.Join(err, stopRelay(cleanup, s.uid))
		}
	}()
	socket, err := s.startRelayWorker(ctx, domain)
	if err != nil {
		return err
	}
	args, err := sshRelayArgs(s.uid, ssh, dir, instanceID, publicIPv4, socket)
	if err != nil {
		return err
	}
	if _, err = runRelayCmd(ctx, "systemd-run", args...); err != nil {
		return errors.New("전용 SSH 연결 실패. 접속지 IP, 호스트 키, 사용자 systemd 및 원격 리스너를 확인하세요")
	}
	status, err := runRelayCmd(ctx, "systemctl", "--user", "is-active", relayID(s.uid)+".service")
	if err != nil || status != "active" {
		return errors.New("SSH 연결 상태를 확인하지 못했습니다")
	}
	fmt.Fprintln(s.out, "통문 전용 SSH 연결을 확인했습니다. 사용자 세션 종료 또는 재부팅 후에는 tongctl mode remote로 재개하세요.")
	return nil
}
