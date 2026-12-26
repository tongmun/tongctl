package desk

import (
	"bufio"
	"context"
	"strings"
	"testing"
)

func TestDiscoverTargets(t *testing.T) {
	local := installTarget{label: "로컬", uid: "a", server: true}
	same := installTarget{label: "현재", uid: "a"}
	docker := installTarget{label: "Docker lab", uid: "b", docker: &k3sContainer{self: true, user: "1000"}}
	locked := installTarget{label: "권한 확인", privileged: true}
	for _, tc := range []struct {
		all      []installTarget
		unknown  bool
		in, want string
		prompt   bool
	}{
		{[]installTarget{same}, false, "", "현재", false},
		{[]installTarget{same, local}, false, "", "로컬", false},
		{[]installTarget{local, same, docker}, false, "\n0\n3\n2\n", "Docker lab", true},
		{[]installTarget{local, docker}, false, "q\n", "", true},
		{[]installTarget{docker}, true, "q\n", "", true},
		{[]installTarget{locked, docker}, false, "1\n", "권한 확인", true},
		{[]installTarget{locked}, false, "q\n", "", true},
		{nil, true, "", "", false},
	} {
		var out strings.Builder
		s := initSession{reader: bufio.NewScanner(strings.NewReader(tc.in)), desk: desk{out: &out}}
		err := s.pickTarget(tc.all, tc.unknown)
		if (err == nil) != (tc.want != "") || s.selectedLabel != tc.want || strings.Contains(out.String(), "번호 입력") != tc.prompt {
			t.Fatal(tc, out.String())
		}
	}
}
func TestDockerServerProcess(t *testing.T) {
	for _, tc := range []struct {
		data, want string
		known      bool
	}{
		{"PID UID COMMAND\n2 1000 k3s\n3 1000 k3s-server\n", "1000", true},
		{"3 0 k3s-server", "0", true},
		{"2 1000 k3s-agent", "", false},
		{"2 1000 k3s-server\n3 0 k3s-server", "", true},
	} {
		if u, ok := serverUser(tc.data); u != tc.want || ok != tc.known {
			t.Fatal(tc)
		}
	}
}
func TestRootlessNativeCommand(t *testing.T) {
	d := &k3sContainer{user: "1000", self: true, config: "/home/test/.kube/k3s.yaml"}
	cmd := d.command(context.Background(), nil)
	if cmd.Path != k3sBinary || !strings.Contains(strings.Join(cmd.Args, " "), "/run/user/1000/k3s/containerd/containerd.sock") {
		t.Fatal(cmd.Args)
	}
	s := initSession{container: d, current: "default"}
	f, e := s.forwardCommand("tongmun-pod", 18081)
	if e != nil || f.Path != k3sBinary || !strings.Contains(strings.Join(f.Args, " "), d.config) {
		t.Fatal(e)
	}
}
