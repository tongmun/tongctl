package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

const conflictText = `Error from server (Conflict): Operation cannot be fulfilled on deployments.apps "gateman-tongmun": the object has been modified; please apply your changes to the latest version and try again`

func TestGateDiagnostic(t *testing.T) {
	shell, e := exec.LookPath("sh")
	if e != nil {
		t.Skip("no shell")
	}
	for _, tc := range []struct {
		msg  string
		want error
	}{
		{conflictText, errGateConflict},
		{strings.Replace(conflictText, gatePrivate, "other", 1), errGateUnknown},
		{"Error from server (Forbidden): private-data", errGateDenied},
		{"Error from server (Unauthorized): private-data", errGateDenied},
		{"Error from server (NotFound): private-data", errGateMissing},
		{"The request is invalid: private-data", errGateInvalid},
		{"Error from server (Conflict): private-data", errGateUnknown},
		{strings.Repeat(" ", 4097) + conflictText, errGateUnknown},
		{"private-data\n" + conflictText, errGateUnknown},
	} {
		s := initSession{run: kubeCommand(shell, []string{"-c", `printf '%s\n' "$DIAG" >&2; exit 1`}, []string{"DIAG=" + tc.msg})}
		_, e = s.call(t.Context(), nil, "patch", "deployment", gatePrivate, "--namespace", "gateman", "--type=json", "-p", "[]", "-o", "name")
		if e != tc.want || strings.Contains(e.Error(), "private-data") {
			t.Fatal("진단 분류 또는 정보 노출 오류")
		}
	}
}

func TestGatePatchBoundedRefresh(t *testing.T) {
	const host = "portal.example.org"
	for _, tc := range []struct {
		name    string
		failure error
		count   int
		ok      bool
	}{
		{"after-prepare", nil, 1, true},
		{"status", errGateConflict, 2, true},
		{"unchanged", errGateConflict, 1, false},
		{"repeated", errGateConflict, 2, false},
		{"changed-before", nil, 0, false},
		{"changed-uid", errGateConflict, 1, false},
		{"changed-spec", errGateConflict, 1, false},
		{"changed-annotation", errGateConflict, 1, false},
		{"changed-cluster", errGateConflict, 1, false},
		{"changed-auth", errGateConflict, 1, false},
		{"deleted", errGateConflict, 1, false},
		{"forbidden", errGateDenied, 1, false},
		{"invalid", errGateInvalid, 1, false},
		{"ordinary", errors.New("private-data"), 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, dep := gateFixture(t), gateFixture(t)
			meta := child(dep, "metadata")
			meta["resourceVersion"] = "26"
			if tc.name == "changed-before" {
				meta["generation"] = json.Number("5")
			}
			auth := modeFixture()
			auth["status"] = dep["status"]
			child(auth, "metadata")["generation"] = json.Number("3")
			child(auth, "metadata")["annotations"] = obj{modeKey: "remote", domainKey: host}
			con := object(array(child(auth, "spec", "template", "spec"), "containers")[0])
			con["envFrom"] = []any{obj{"secretRef": obj{"name": googleSecret}}}
			con["env"] = []any{obj{"name": "TONGMUN_OIDC_ALLOWED_EMAILS", "valueFrom": obj{"secretKeyRef": obj{"name": googleSecret, "key": "TONGMUN_OIDC_ALLOWED_EMAILS"}}}}
			count := 0
			s := initSession{uid: "cluster", current: "default"}
			s.run = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
				switch args[3] {
				case "get":
					switch args[5] {
					case "kube-system":
						if count > 0 && tc.name == "changed-cluster" {
							return []byte("another"), nil
						}
						return []byte("cluster"), nil
					case "tongmun":
						if count > 0 && tc.name == "changed-auth" {
							child(auth, "metadata", "annotations")[modeKey] = "local"
						}
						return json.Marshal(auth)
					case gatePrivate:
						return json.Marshal(dep)
					}
				case "patch":
					count++
					if count > 2 {
						t.Fatal("패치 횟수 초과")
					}
					var ops []obj
					if !isGatePatch(args) || json.Unmarshal([]byte(args[10]), &ops) != nil || len(ops) < 2 || ops[0]["path"] != "/metadata/uid" || ops[0]["value"] != "gate-uid" || ops[0]["op"] != "test" || ops[1]["path"] != "/metadata/resourceVersion" || ops[1]["op"] != "replace" || ops[1]["value"] != fmt.Sprint(count+25) {
						t.Fatal("최신 배포 기준 패치 재계산 누락")
					}
					if count == 2 && tc.name != "repeated" {
						return nil, nil
					}
					if tc.name != "unchanged" {
						meta["resourceVersion"] = "27"
					}
					child(dep, "status")["availableReplicas"] = json.Number("0")
					switch tc.name {
					case "changed-uid":
						meta["uid"] = "different"
					case "changed-spec":
						child(dep, "spec")["replicas"] = json.Number("2")
					case "changed-annotation":
						meta["annotations"] = obj{"example.org/mark": "other"}
					case "deleted":
						meta["deletionTimestamp"] = "2026-01-01T00:00:00Z"
					}
					return nil, tc.failure
				}
				t.Fatal("예상하지 않은 명령")
				return nil, nil
			}
			err := s.applyGatePatch(t.Context(), before, host, true)
			if (err == nil) != tc.ok || count != tc.count || err != nil && strings.Contains(err.Error(), "private-data") {
				t.Fatalf("패치 횟수 %d, 결과 %v", count, err)
			}
		})
	}
}
