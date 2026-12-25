//go:build unix

package desk

import (
	"os/exec"
	"syscall"
)

func init() {
	// sudo의 터미널별 인증을 유지하되 셸 전경 작업과 신호를 공유하지 않는다.
	detachForward = func(cmd *exec.Cmd) {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
}
