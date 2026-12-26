package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func modeFixture() obj {
	return obj{"metadata": obj{"resourceVersion": "12", "uid": "old"}, "spec": obj{"strategy": obj{"type": "Recreate"}, "template": obj{"spec": obj{"containers": []any{obj{"name": "tongmun", "envFrom": []any{obj{"secretRef": obj{"name": "tongmun-login"}}}, "env": []any{obj{"name": "TONGMUN_OIDC_ALLOWED_EMAILS", "valueFrom": obj{"secretKeyRef": obj{"name": "tongmun-admins", "key": "emails"}}}}}}}}}}
}
func TestModeTransitions(t *testing.T) {
	dep := modeFixture()
	local := modeChoice{mode: "local", admin: wizardLocalAdmin, port: 18080}
	remote := modeChoice{mode: "remote", admin: "user@example.org", domain: "tm.example.org"}
	check := func(c modeChoice, includes ...string) {
		t.Helper()
		b, err := modePatch(dep, c, wizardLocalAdmin)
		if err != nil || !json.Valid(b) {
			t.Fatal(err, string(b))
		}
		var ops []struct{ Op, Path string }
		if err := json.Unmarshal(b, &ops); err != nil {
			t.Fatal(err)
		}
		for _, op := range ops {
			if strings.Contains(op.Path, "/env/") && !strings.HasSuffix(op.Path, "/-") && op.Op == "add" {
				t.Fatalf("array insert duplicates env: %s", op.Path)
			}
		}
		for _, part := range includes {
			if !strings.Contains(string(b), part) {
				t.Fatal(part, string(b))
			}
		}
	}
	check(local, "resourceVersion", "18080", "TONGMUN_LOCAL_ADMIN")
	con := object(array(child(dep, "spec", "template", "spec"), "containers")[0])
	con["env"] = append(array(con, "env"), obj{"name": "TONGMUN_LOCAL_ADMIN", "value": wizardLocalAdmin}, obj{"name": "TONGMUN_LOCAL_PORT", "value": "18080"})
	child(dep, "metadata")["annotations"] = obj{modeKey: "local", portKey: "18080"}
	if b, e := modePatch(dep, local, wizardLocalAdmin); e != nil || len(b) != 0 {
		t.Fatal(e, string(b))
	}
	remote.installation = "bad"
	if _, err := modePatch(dep, remote, wizardLocalAdmin); err == nil {
		t.Fatal("설치 식별자 검증 누락")
	}
	remote.installation = strings.Repeat("a", 64)
	check(remote, "TONGMUN_REMOTE_ADMIN", googleSecret, "/env/2", "/env/1", "remove", "TONGMUN_INSTALL_ID", remote.installation)
	if _, e := modePatch(dep, remote, "other@example.org"); e == nil {
		t.Fatal("owner changed")
	}
	con["env"] = []any{obj{"name": "TONGMUN_OIDC_ALLOWED_EMAILS", "valueFrom": obj{"secretKeyRef": obj{"name": googleSecret, "key": "TONGMUN_OIDC_ALLOWED_EMAILS"}}}, obj{"name": "TONGMUN_REMOTE_ADMIN", "value": remote.admin}}
	con["envFrom"] = []any{obj{"secretRef": obj{"name": googleSecret}}}
	child(dep, "metadata")["annotations"] = obj{modeKey: "remote", domainKey: remote.domain}
	con["env"] = append(array(con, "env"), obj{"name": "TONGMUN_INSTALL_ID", "value": remote.installation})
	if b, e := modePatch(dep, remote, wizardLocalAdmin); e != nil || len(b) != 0 {
		t.Fatal("동일 설치 재확인 실패")
	}
	remote.installation = strings.Repeat("b", 64)
	check(remote, "replace", "TONGMUN_INSTALL_ID", remote.installation)
	check(local, "tongmun-login", "tongmun-admins", "remove", "TONGMUN_LOCAL_PORT", "/env/2")
	child(dep, "spec", "template", "spec")["hostNetwork"] = true
	if _, e := modePatch(dep, local, wizardLocalAdmin); e == nil {
		t.Fatal("host network accepted")
	}
}
func TestModeReadOnly(t *testing.T) {
	var buf bytes.Buffer
	s := initSession{desk: desk{out: &buf}, run: func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if args[3] != "get" {
			t.Fatal("mutation")
		}
		return json.Marshal(modeFixture())
	}}
	if err := s.manageMode(t.Context(), ""); err != nil || !strings.Contains(buf.String(), "미등록") {
		t.Fatal(err, buf.String())
	}
	if err := changeMode(t.Context(), desk{}, options{"target": "oops"}); err == nil {
		t.Fatal("invalid option")
	}
}
