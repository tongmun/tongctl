package desk

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

// Docker 연결은 호스트 로컬 소켓만 사용한다. 이미지와 kubectl의 대상을
// 독립적으로 조회하고 이름을 재사용한 컨테이너에는 전송하지 않는다.
type k3sContainer struct {
	name, user, id, config string
	self                   bool
}

var errContainerTarget = errors.New("로컬 Docker 소켓 권한, 컨테이너 이름과 실행 UID, 단일 k3s의 kube-system·노드 조회 권한을 확인하세요")
var containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func parseContainer(raw string) (*k3sContainer, error) {
	name, user, _ := strings.Cut(raw, ":")
	uid, err := strconv.ParseUint(user, 10, 32)
	if !containerName.MatchString(name) || err != nil || strconv.FormatUint(uid, 10) != user || uid == 4294967295 {
		return nil, errContainerTarget
	}
	return &k3sContainer{name: name, user: user}, nil
}
func dockerLocal(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", append([]string{"--host", "unix:///var/run/docker.sock"}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	return cmd
}
func (d *k3sContainer) exec(ctx context.Context, args ...string) *exec.Cmd {
	return dockerLocal(ctx, append([]string{"exec", "-i", "--user", d.user, d.id, k3sBinary}, args...)...)
}
func (d *k3sContainer) validate(ctx context.Context, uid string) error {
	current, err := d.identity(ctx)
	if err != nil || current != uid || uid == "" {
		return errContainerTarget
	}
	return nil
}
func (d *k3sContainer) identity(ctx context.Context) (string, error) {
	child, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if !d.self {
		raw, err := dockerLocal(child, "inspect", "--type", "container", "--format", "{{.Id}} {{.Name}} {{.State.Running}}", d.name).Output()
		fields := strings.Fields(string(raw))
		if err != nil || len(fields) != 3 || !bundleSum.MatchString(fields[0]) || fields[1] != "/"+d.name || fields[2] != "true" || d.id != "" && d.id != fields[0] {
			return "", errContainerTarget
		}
		d.id = fields[0]
		config := k3sConfig
		if d.user != "0" {
			home, e := dockerLocal(child, "exec", "--user", d.user, d.id, "/usr/bin/printenv", "HOME").Output()
			user, ok := strings.CutPrefix(strings.TrimSpace(string(home)), "/home/")
			if e != nil || !ok || !containerName.MatchString(user) {
				return "", errContainerTarget
			}
			config = "/home/" + user + "/.kube/k3s.yaml"
		}
		d.config = config
	}
	run := d.kube()
	query := func(args ...string) string {
		data, e := run(child, nil, append([]string{"--request-timeout=10s", "get"}, args...)...)
		if e != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	current := query("namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	nodes := strings.Fields(query("nodes", "-o", "jsonpath={.items[*].status.nodeInfo.kubeletVersion}"))
	return current, containerTarget(current, current, nodes)
}
func containerTarget(uid, current string, nodes []string) error {
	facts := tm.NewContext()
	facts.Set("container", obj{"same": uid != "" && uid == current, "single": len(nodes) == 1 && strings.Contains(nodes[0], "+k3s")})
	if score, _ := policy.CheckingImportContainer(facts, nil); score <= 0 {
		return errContainerTarget
	}
	return nil
}
func (d *k3sContainer) command(ctx context.Context, f *os.File) *exec.Cmd {
	args := []string{"ctr", "-n", "k8s.io"}
	if d.user != "0" {
		args = append(args, "-a", "/run/user/"+d.user+"/k3s/containerd/containerd.sock")
	}
	args = append(args, "images", "import", "--local")
	if d.user != "0" {
		args = append(args, "--snapshotter", "native")
	}
	var cmd *exec.Cmd
	if d.self {
		cmd = exec.CommandContext(ctx, k3sBinary, append(args, "-")...)
	} else {
		cmd = d.exec(ctx, append(args, "-")...)
	}
	cmd.Stdin = f
	return cmd
}

type containerBridge struct {
	Name, ID, UID, Pod string
	Port               int
}

var bridgeCommand = func(containerBridge) (*exec.Cmd, error) { return nil, errContainerTarget }

func (d *k3sContainer) source(uid string) containerBridge {
	if d == nil {
		return containerBridge{}
	}
	return containerBridge{Name: d.name + ":" + d.user, ID: d.id, UID: uid}
}
