package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

type installTarget struct {
	label, uid         string
	run                kubeRun
	server, privileged bool
	docker             *k3sContainer
}

func distinctTargets(all []installTarget) []installTarget {
	var choices []installTarget
	seen := map[string]int{}
	for _, c := range all {
		if i, ok := seen[c.uid]; ok && c.uid != "" {
			// 같은 클러스터를 가리키는 별칭은 이미지 가져오기를 지원하는 경로에 합친다.
			if c.docker != nil || c.server {
				choices[i] = c
			}
			continue
		}
		seen[c.uid] = len(choices)
		choices = append(choices, c)
	}
	return choices
}
func (s *initSession) pickTarget(all []installTarget, unknown bool) error {
	choices := distinctTargets(all)
	if len(choices) == 0 {
		return errors.New("사용 가능한 설치 대상이 없습니다. k3s 기동 상태와 kube-system 조회 권한을 확인하세요")
	}
	var b strings.Builder
	b.WriteString("설치 대상을 선택하세요.\n")
	for i, c := range choices {
		fmt.Fprintf(&b, "\n%d. %s", i+1, c.label)
	}
	b.WriteString("\n\n번호 입력, 취소 [q]")
	facts := tm.NewContext()
	facts.Set("target", obj{"single": len(choices) == 1, "known": !unknown && choices[0].uid != ""})
	auto, _ := policy.CheckingAutoTarget(facts, nil)
	chosen := 0
	if auto > 0 {
		fmt.Fprintln(s.out, "설치 대상 자동 선택 · "+choices[0].label)
	} else {
		for {
			answer, e := s.ask(b.String())
			if e != nil {
				return e
			}
			if strings.EqualFold(answer, "q") {
				return errors.New("설치를 취소했습니다")
			}
			n, e := strconv.Atoi(answer)
			if e == nil && n > 0 && n <= len(choices) {
				chosen = n - 1
				break
			}
		}
	}
	t := choices[chosen]
	s.run, s.localServer, s.container, s.selectedUID, s.selectedLabel = t.run, t.server, t.docker, t.uid, t.label
	if t.privileged {
		s.authenticate = validateSudo
	}
	if t.docker != nil && !t.docker.self {
		if e := t.docker.shellCheck(); e != nil {
			return e
		}
	}
	return nil
}

func targetIdentity(ctx context.Context, run kubeRun) (string, string) {
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	b, err := run(probe, nil, "config", "current-context")
	name := strings.TrimSpace(string(b))
	if err != nil || name == "" || len(name) > 256 || strings.ContainsAny(name, "\n\r\x00") {
		return "", ""
	}
	s := initSession{current: name, run: run}
	id, e := s.cluster(probe)
	if e != nil {
		return name, ""
	}
	return name, id
}

func serverUser(data string) (string, bool) {
	user := ""
	for line := range strings.Lines(data) {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "k3s-server" {
			continue
		}
		if user != "" {
			return "", true
		}
		user = f[1]
	}
	return user, user != ""
}

func (d *k3sContainer) kube() kubeRun {
	if d.self {
		return kubeCommand(k3sBinary, []string{"kubectl", "--kubeconfig=" + d.config}, nil)
	}
	cmd := d.exec(context.Background(), "kubectl", "--kubeconfig="+d.config)
	return kubeCommand(cmd.Path, cmd.Args[1:], cmd.Env)
}
func (d *k3sContainer) shellCheck() error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if dockerLocal(ctx, "exec", "--user", d.user, d.id, "/bin/bash", "-c", "test -x /bin/cat && help wait >/dev/null").Run() != nil {
		return errors.New("선택한 Docker 컨테이너에 루프백 포워딩용 Bash와 /bin/cat이 필요합니다")
	}
	return nil
}
func containerCandidate(ctx context.Context, d *k3sContainer) (installTarget, error) {
	uid, err := d.identity(ctx)
	if err != nil {
		return installTarget{}, err
	}
	label := "Docker " + d.name + " · k3s (UID " + d.user + ")"
	if d.self {
		label = "이 환경의 rootless k3s (UID " + d.user + ")"
	}
	return installTarget{label: label, uid: uid, run: d.kube(), docker: d}, nil
}
func (s *initSession) discover(ctx context.Context, explicit *k3sContainer) error {
	if explicit != nil {
		c, e := containerCandidate(ctx, explicit)
		if e != nil {
			return e
		}
		return s.pickTarget([]installTarget{c}, false)
	}
	var choices []installTarget
	unknown := false
	if runtime.GOOS == "linux" {
		user := strconv.Itoa(os.Getuid())
		sock := "/run/user/" + user + "/k3s/containerd/containerd.sock"
		home, _ := os.UserHomeDir()
		config := filepath.Join(home, ".kube", "k3s.yaml")
		if info, e := os.Stat(sock); user != "0" && e == nil && info.Mode()&os.ModeSocket != 0 {
			if c, e := containerCandidate(ctx, &k3sContainer{self: true, user: user, config: config}); e == nil {
				choices = append(choices, c)
			} else {
				unknown = true
				fmt.Fprintln(s.out, "사용자 k3s의 kubeconfig와 노드 조회 권한을 확인하세요.")
			}
		}
		if priv, e := k3sAccess(); e == nil {
			run := fixedK3s(priv)
			label := "로컬 k3s (" + k3sConfig + ")"
			if priv {
				if liveHostSocket() {
					choices = append(choices, installTarget{label: label + " · 관리자 확인 필요", run: run, server: true, privileged: true})
				}
			} else if _, id := targetIdentity(ctx, run); id != "" {
				choices = append(choices, installTarget{label: label, uid: id, run: run, server: true})
			}
		}
	}
	if run, e := localKube(); e == nil && os.Getenv("KUBECONFIG") != k3sConfig {
		if name, id := targetIdentity(ctx, run); id != "" {
			choices = append(choices, installTarget{label: fmt.Sprintf("현재 컨텍스트 %q", name), uid: id, run: run})
		} else if name != "" {
			unknown = true
			fmt.Fprintln(s.out, "현재 컨텍스트의 kube-system 조회에 실패했습니다.")
		}
	}
	if runtime.GOOS == "linux" {
		if _, e := os.Stat("/var/run/docker.sock"); e == nil {
			probe, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			data, e := dockerLocal(probe, "ps", "--no-trunc", "--format", "{{.ID}} {{.Names}}").Output()
			if e != nil {
				unknown = true
				fmt.Fprintln(s.out, "Docker 목록을 읽지 못했습니다. Docker 대상은 로컬 소켓 읽기·쓰기 권한이 필요합니다.")
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			sort.Strings(lines)
			var list []installTarget
			for _, line := range lines {
				f := strings.Fields(line)
				if len(f) != 2 || !bundleSum.MatchString(f[0]) {
					continue
				}
				raw, e := dockerLocal(probe, "top", f[0], "-eo", "pid,uid,comm").Output()
				if e != nil {
					unknown = true
					continue
				}
				user, ok := serverUser(string(raw))
				if !ok {
					continue
				}
				d, e := parseContainer(f[1] + ":" + user)
				if e == nil {
					d.id = f[0]
					if c, e := containerCandidate(probe, d); e == nil {
						list = append(list, c)
						continue
					}
				}
				unknown = true
				fmt.Fprintf(s.out, "Docker %q의 단일 k3s 실행 UID와 kube-system 조회 권한을 확인하세요.\n", f[1])
			}
			sort.Slice(list, func(i, j int) bool { return list[i].label < list[j].label })
			choices = append(choices, list...)
		}
	}
	if len(choices) == 0 && !unknown {
		return nil
	}
	return s.pickTarget(choices, unknown)
}

// 중지된 rootful k3s의 소켓 파일은 rootless k3s 옆에 남을 수 있다.
func liveHostSocket() bool {
	const socket = "/run/k3s/containerd/containerd.sock"
	data, err := os.ReadFile("/proc/net/unix")
	if err == nil {
		return strings.Contains(string(data), " "+socket+"\n")
	}
	info, e := os.Stat(socket)
	return e == nil && info.Mode()&os.ModeSocket != 0 || errors.Is(e, os.ErrPermission)
}
