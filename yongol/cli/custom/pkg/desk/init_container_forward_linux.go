package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const bridgeEnv = "TONGCTL_CONTAINER_FORWARD"

// 컨테이너 안의 kubectl과 호스트 사이에는 루프백 포트의 바이트만 오간다.
// 컨테이너 IP에 포트를 열거나 호스트에 kubeconfig를 복사하지 않는다.

func init() {
	if os.Getenv(bridgeEnv) != "1" || len(os.Args) != 1 {
		return
	}
	var b containerBridge
	stat, e := os.Stdin.Stat()
	if e != nil || stat.Mode()&os.ModeNamedPipe == 0 || json.NewDecoder(io.LimitReader(os.Stdin, 4096)).Decode(&b) != nil {
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	e = b.serve(ctx)
	stop()
	if e != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func init() {
	bridgeCommand = func(b containerBridge) (*exec.Cmd, error) {
		exe, e := os.Executable()
		if e != nil {
			return nil, e
		}
		payload, e := json.Marshal(b)
		if e != nil {
			return nil, e
		}
		cmd := exec.Command(exe)
		cmd.Env = []string{bridgeEnv + "=1", "PATH=/usr/bin:/bin"}
		cmd.Stdin = bytes.NewReader(payload)
		return cmd, nil
	}
}

// 두 명령 모두 표준입력이 닫히거나 자식이 종료되면 나머지를 회수한다.
// 셸 본문에는 입력을 삽입하지 않는다.
const waitForward = `exec 4<&0
"$@" & pid=$!
/bin/cat <&4 >/dev/null & monitor=$!
trap 'kill "$pid" "$monitor" 2>/dev/null || true' EXIT
wait -n`
const pipeForward = `exec 3<>"/dev/tcp/127.0.0.1/$1" || exit 1
exec 4<&0
/bin/cat <&4 >&3 & up=$!
/bin/cat <&3 & down=$!
trap 'kill "$up" "$down" 2>/dev/null || true' EXIT
wait -n`

func (d *k3sContainer) bridgeExec(ctx context.Context, script string, args ...string) *exec.Cmd {
	return dockerLocal(ctx, append([]string{"exec", "-i", "--user", d.user, d.id, "/bin/bash", "-c", script, "tongctl"}, args...)...)
}

func (b containerBridge) serve(ctx context.Context) error {
	d, err := parseContainer(b.Name)
	if err != nil || !bundleSum.MatchString(b.ID) || !initNames.MatchString(b.UID) {
		return errContainerTarget
	}
	d.id = b.ID
	if d.validate(ctx, b.UID) != nil {
		return errContainerTarget
	}
	ns, resource, to := "gateman", "deployment/gateman-tongmun", "8444"
	if b.Pod != "" {
		if !strings.HasPrefix(b.Pod, "tongmun-") || !initNames.MatchString(b.Pod) || b.Port < 1024 || b.Port > 65535 {
			return errContainerTarget
		}
		ns, resource, to = "tongmun", "pod/"+b.Pod, "18080"
	} else if b.Port != 0 {
		return errContainerTarget
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(b.Port))
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := d.bridgeExec(ctx, waitForward, k3sBinary, "kubectl", "--kubeconfig", d.config, "--namespace="+ns, "port-forward", "--address=127.0.0.1", resource, ":"+to)
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait()
	defer cancel()
	ready := make(chan string, 1)
	go func() {
		defer cancel()
		scan := bufio.NewScanner(out)
		if scan.Scan() {
			ready <- scan.Text()
		}
		for scan.Scan() {
		}
	}()
	var line string
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Second):
		cancel()
		return errContainerTarget
	case line = <-ready:
	}
	host, ok := strings.CutPrefix(line, "Forwarding from 127.0.0.1:")
	port, match := strings.CutSuffix(host, " -> "+to)
	n, e := strconv.ParseUint(port, 10, 16)
	if !ok || !match || e != nil || n < 1024 || strconv.Itoa(int(n)) != port {
		cancel()
		return errContainerTarget
	}
	fmt.Printf("Forwarding from %s -> %s\n", listener.Addr(), to)
	go func() { <-ctx.Done(); listener.Close() }()
	slots := make(chan struct{}, 32)
	for {
		conn, e := listener.Accept()
		if e != nil {
			return ctx.Err()
		}
		select {
		case slots <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer conn.Close()
			child := d.bridgeExec(ctx, pipeForward, port)
			child.Stdin, child.Stdout = conn, conn
			child.WaitDelay = 2 * time.Second
			_ = child.Run()
		}()
	}
}
