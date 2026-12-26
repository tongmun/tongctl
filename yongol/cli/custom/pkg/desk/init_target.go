package desk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

const (
	k3sBinary = "/usr/local/bin/k3s"
	k3sConfig = "/etc/rancher/k3s/k3s.yaml"
)

// 로컬 k3s의 kubectl 링크만으로 별도 컨텍스트가 있다고 판단하지 않는다.
func detectTarget(ctx context.Context) string {
	if runtime.GOOS != "linux" {
		return "현재 컨텍스트"
	}
	_, err := os.Stat(k3sBinary)
	if errors.Is(err, os.ErrNotExist) {
		return "현재 컨텍스트"
	}
	if err != nil {
		return ""
	}
	config := os.Getenv("KUBECONFIG")
	if config == k3sConfig {
		return "로컬 k3s"
	}
	if config == "" {
		home, e := os.UserHomeDir()
		if e != nil {
			return ""
		}
		if _, e = os.Stat(filepath.Join(home, ".kube", "config")); errors.Is(e, os.ErrNotExist) {
			return "로컬 k3s"
		}
	}
	run, e := localKube()
	if e != nil {
		return ""
	}
	names, e := run(ctx, nil, "config", "get-contexts", "-o", "name")
	if e == nil && len(bytes.TrimSpace(names)) == 0 {
		return "로컬 k3s"
	}
	return ""
}

func (s *initSession) automatic(ctx context.Context, o options, source installSource, access func() (bool, error), current func() (kubeRun, error)) error {
	if o.flag("json") || o.str("profile") != "" {
		return errors.New("init은 대화형 승인이 필요합니다. --json 및 --profile을 빼세요")
	}
	if err := s.readAdmin(o); err != nil {
		return err
	}
	if err := s.selectCluster(ctx, o, access, current); err != nil {
		return err
	}
	return s.prepareInstall(ctx, o, source)
}
func (s *initSession) selectCluster(ctx context.Context, o options, access func() (bool, error), current func() (kubeRun, error)) error {
	if s.run != nil {
		return nil
	}
	target := s.onlyTarget
	if target != "" {
		fmt.Fprintln(s.out, "설치 대상 자동 선택 · "+target)
	}
	for target == "" {
		answer, err := s.ask("설치 대상을 선택하세요.\n\n1. 로컬 k3s (" + k3sConfig + ")\n2. 현재 컨텍스트 (기존 kubectl 설정)\n\n번호 입력 [1/2], 취소 [q]")
		if err != nil {
			return err
		}
		switch answer {
		case "1", "로컬 k3s":
			target = "로컬 k3s"
		case "2", "현재 컨텍스트":
			target = "현재 컨텍스트"
		case "q", "Q":
			return errors.New("설치를 취소했습니다")
		default:
			continue
		}
		break
	}
	switch target {
	case "현재 컨텍스트":
		s.run, _ = current()
		if s.run == nil {
			return s.proposeK3s(o)
		}
	case "로컬 k3s":
		privileged, err := access()
		if errors.Is(err, os.ErrNotExist) {
			return s.proposeK3s(o)
		}
		if err != nil {
			return err
		}
		s.localServer = true
		if privileged {
			s.authenticate = validateSudo
		}
		s.run = fixedK3s(privileged)
	default:
		return errors.New("설치 대상을 선택하지 않았습니다")
	}
	return nil
}

func validateSudo(ctx context.Context) error {
	// Ubuntu cloud images can allow passwordless commands while sudo -v still prompts.
	if exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "--", "/usr/bin/true").Run() == nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-v")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return errors.New("sudo 인증에 실패했습니다. 터미널에서 권한을 확인하고 다시 실행하세요")
	}
	return nil
}

func k3sAccess() (bool, error) {
	if runtime.GOOS != "linux" {
		return false, errors.New("로컬 k3s 설치는 Linux에서만 지원합니다")
	}
	info, err := os.Lstat(k3sBinary)
	if errors.Is(err, os.ErrNotExist) {
		return false, os.ErrNotExist
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false, errors.New(k3sBinary + " 실행 파일을 확인하세요")
	}
	info, err = os.Lstat(k3sConfig)
	if errors.Is(err, os.ErrNotExist) {
		return false, errors.New(k3sConfig + "가 없습니다. 기존 k3s 서버 기동 상태를 확인하세요")
	}
	if errors.Is(err, os.ErrPermission) {
		return true, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, errors.New(k3sConfig + " 일반 파일을 확인하세요")
	}
	f, err := os.Open(k3sConfig)
	if errors.Is(err, os.ErrPermission) {
		return true, nil
	}
	if err != nil {
		return false, errors.New(k3sConfig + " 접근 실패")
	}
	return false, f.Close()
}

func k3sInvocation(privileged bool) (string, []string, []string) {
	args := []string{"kubectl", "--kubeconfig=" + k3sConfig}
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C"}
	if privileged {
		return "/usr/bin/sudo", append([]string{"-n", "--", k3sBinary}, args...), env
	}
	return k3sBinary, args, env
}

func fixedK3s(privileged bool) kubeRun {
	path, prefix, env := k3sInvocation(privileged)
	return kubeCommand(path, prefix, env)
}
