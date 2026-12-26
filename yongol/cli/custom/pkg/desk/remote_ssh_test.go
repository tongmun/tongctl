package desk

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func relayTestPublic(fill byte) string {
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), bytes.Repeat([]byte{fill}, 32)...))
}

func TestRelayBoot(t *testing.T) {
	const domain = "portal.example.org"
	key := relayTestPublic(42)
	text, err := relayUserData(key, "8.8.8.8", domain, "Z12345")
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{"Match User tm-web", "PermitOpen none", "AllowTcpForwarding remote", "PermitListen 127.0.0.1:18444", "MaxSessions 0", "GatewayPorts no", "allowtcpforwarding remote", "/usr/sbin/sshd -t", "systemctl reload sshd", `restrict,port-forwarding,permitlisten="127.0.0.1:18444" ` + key, relayMarker, "/dev/console", "127.0.0.1:18444", domain} {
		if !strings.Contains(text, must) {
			t.Fatalf("missing directive %s", must)
		}
	}
	if strings.Index(text, "systemctl reload sshd") > strings.Index(text, key) || strings.Contains(text, "PRIVATE KEY") {
		t.Fatal("key enabled before sshd configuration or private key present")
	}
	if !strings.Contains(text, "swapon $swap\ndnf -qy install nginx certbot openssl jq\nswapoff $swap") {
		t.Fatal("설치용 스왑 순서")
	}
	if strings.Index(text, relayMarker) < strings.LastIndex(text, "nginx") {
		t.Fatal("host key exposed as ready before setup")
	}
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, _ = w.Write([]byte(text))
	if w.Close() != nil || out.Len() > 3072 {
		t.Fatalf("gzip size %d", out.Len())
	}
	t.Logf("gzip bytes %d", out.Len())
	if bin, err := exec.LookPath("bash"); err == nil {
		cmd := exec.CommandContext(t.Context(), bin, "-n")
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err != nil {
			t.Fatal("invalid shell syntax")
		}
	}
	for _, ip := range []string{"", "10.0.0.1", "127.0.0.1", "8.8.8.8/32", "fe80::1", "192.0.2.1", "0.0.0.0", "100.64.0.1"} {
		if _, err := relayUserData(key, ip, domain, "Z12345"); err == nil {
			t.Errorf("accepted %q", ip)
		}
	}
	for _, value := range []string{key + " bad", key + "\n", key + "\n" + key, "ssh-ed25519 YWJj"} {
		if _, err := relayUserData(value, "8.8.8.8", domain, "Z12345"); err == nil {
			t.Fatal("accepted invalid key")
		}
	}
}

func TestRelayKeyNoOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test")
	gen, reads := 0, 0
	fake := func(args ...string) ([]byte, error) {
		if args[0] == "-q" {
			gen++
			return nil, os.WriteFile(path, []byte("test"), 0600)
		}
		reads++
		return []byte(relayTestPublic(32) + " tongmun-relay\n"), nil
	}
	for range 2 {
		if key, e := relayKeyAt(path, fake); e != nil || key != relayTestPublic(32) {
			t.Fatal(e)
		}
	}
	if e := os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := relayKeyAt(path, fake); e == nil || gen != 1 || reads != 2 {
		t.Fatal("unsafe key was used or replaced")
	}
}

func TestRelayPin(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const uid, domain, id = "cluster-1", "portal.example.org", "i-0123456789abcdef0"
	dir, err := relayDir(uid, domain)
	if err != nil {
		t.Fatal(err)
	}
	line := relayMarker + relayTestPublic(42)
	other := relayMarker + relayTestPublic(43)
	for _, txt := range []string{"", "prefix" + line, line + "\n" + other, relayMarker + "bad"} {
		if _, e := relayHostPin(dir, id, txt); e == nil {
			t.Fatal("accepted invalid console")
		}
	}
	if relayHostKnown(uid, domain, id) {
		t.Fatal("no pinned host yet")
	}
	enc := base64.StdEncoding.EncodeToString([]byte("boot\n" + line + "\r\n"))
	path, err := relayHostPin(dir, id, enc)
	if err != nil || !relayHostKnown(uid, domain, id) {
		t.Fatal("pin failed", err)
	}
	if _, e := relayHostPin(dir, id, other); e == nil {
		t.Fatal("accepted changed host key")
	}
	raw, e := os.ReadFile(path)
	if e != nil || string(raw) != id+" "+relayTestPublic(42)+"\n" {
		t.Fatal("pin overwritten")
	}
	if _, e := relayHostPin(dir, "../else", line); e == nil {
		t.Fatal("accepted invalid instance")
	}
}

func TestRelayArgs(t *testing.T) {
	const uid, instance, ip, socket = "cluster-1", "i-0123456789abcdef0", "8.8.8.8", "/run/test/relay.sock"
	args, err := sshRelayArgs(uid, "/bin/ssh", "/test", instance, ip, socket)
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{"--user", "--property=BindsTo=" + relayWorkerUnit(uid), "--property=Restart=always", "-N", "-f", "-T", "StrictHostKeyChecking=yes", "GlobalKnownHostsFile=/dev/null", "UserKnownHostsFile=/test/" + instance + ".hosts", "HostKeyAlias=" + instance, "IdentityAgent=none", "ExitOnForwardFailure=yes", "127.0.0.1:18444:" + socket, "tm-web@" + ip} {
		if !slices.Contains(args, must) {
			t.Error(must)
		}
	}
	if strings.Count(strings.Join(args, " "), " -R ") != 1 {
		t.Fatal("unexpected forwarding count")
	}
	for _, bad := range []string{"127.0.0.1:18080", "/tmp/a:%", "/tmp/name ../x", "/a/../x"} {
		if _, err := sshRelayArgs(uid, "/bin/ssh", "/test", instance, ip, bad); err == nil {
			t.Error("unsafe destination", bad)
		}
	}
}

func TestRelayStop(t *testing.T) {
	for _, tc := range []struct {
		states []string
		ok     bool
	}{
		{[]string{"not-found"}, true},
		{[]string{"loaded", "", "inactive"}, true},
		{[]string{"loaded", "", "active", "loaded"}, false},
		{[]string{"error"}, false},
	} {
		left := tc.states
		err := stopSSH(t.Context(), "cluster-1", func(ctx context.Context, exe string, args ...string) (string, error) {
			if exe != "systemctl" || args[0] != "--user" || !slices.Contains(args, relayID("cluster-1")+".service") || len(left) == 0 {
				t.Fatal("unexpected invocation", args)
			}
			r := left[0]
			left = left[1:]
			if r == "error" {
				return "", errors.New("unit unavailable")
			}
			return r, nil
		})
		if (err == nil) != tc.ok || len(left) != 0 {
			t.Fatal(tc.states, err)
		}
	}
}
