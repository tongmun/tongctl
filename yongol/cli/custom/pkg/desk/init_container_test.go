package desk

import (
	"strings"
	"testing"
)

func TestContainerTargets(t *testing.T) {
	for _, name := range []string{"", "localhost", "a:-1", "x:y", "--remote:0", "../x:42", "A:00", "x:4294967295", "name:0:1", "remote/name:1000", "docker: 0"} {
		if _, e := parseContainer(name); e == nil {
			t.Fatal(name)
		}
	}
	for _, tc := range []struct {
		input    string
		rootless bool
	}{{"dev-1:1000", true}, {"lab:0", false}} {
		d, e := parseContainer(tc.input)
		if e != nil {
			t.Fatal(e)
		}
		d.id = strings.Repeat("f", 64)
		cmd := d.command(t.Context(), nil)
		args := strings.Join(cmd.Args, " ")
		if !strings.HasPrefix(args, "/usr/bin/docker --host unix:///var/run/docker.sock exec -i --user "+d.user+" "+d.id+" /usr/local/bin/k3s ctr -n k8s.io ") || !strings.Contains(args, "images import --local") || strings.Contains(args, "--snapshotter native") != tc.rootless || strings.Contains(args, "/run/user/1000/k3s/containerd/containerd.sock") != tc.rootless {
			t.Fatal(args)
		}
	}
	for _, tc := range []struct {
		uid, current string
		nodes        []string
		valid        bool
	}{
		{"a", "a", []string{"v1.37.4+k3s1"}, true},
		{"a", "a", nil, false},
		{"a", "b", []string{"v1.37.4+k3s1"}, false},
		{"", "", []string{"v1.37.4+k3s1"}, false},
		{"a", "a", []string{"v1.37.4"}, false},
		{"a", "a", []string{"v1.37.4+k3s1", "v1.37.4+k3s1"}, false},
	} {
		if (containerTarget(tc.uid, tc.current, tc.nodes) == nil) != tc.valid {
			t.Fatal(tc)
		}
	}
	if e := initialize(t.Context(), desk{}, options{"bundle": "/tmp/test", "k3s-container": "a:1000"}); e != errContainerTarget {
		t.Fatal("offline target")
	}
}
