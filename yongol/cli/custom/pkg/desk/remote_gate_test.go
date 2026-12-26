package desk

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func gateFixture(t *testing.T) obj {
	t.Helper()
	dep, err := bundleJSON([]byte(`{
	"metadata":{"uid":"gate-uid","resourceVersion":"25","generation":3},
	"status":{"observedGeneration":3,"replicas":1,"updatedReplicas":1,"readyReplicas":1},
	"spec":{"replicas":1,"template":{"spec":{
	    "automountServiceAccountToken":false,"securityContext":{"runAsNonRoot":true},
	    "containers":[{"name":"gateman","image":"example.org/gateman@sha256:` + strings.Repeat("a", 64) + `",
	        "resources":{"requests":{"cpu":"50m","memory":"64Mi"},"limits":{"cpu":"500m","memory":"128Mi"}},
	        "livenessProbe":{"periodSeconds":20,"tcpSocket":{"port":"https"}},
	        "readinessProbe":{"httpGet":{"path":"/readyz","port":8081}}}],
	    "volumes":[{"name":"tls","secret":{"secretName":"gateman-tongmun-tls"}},
	        {"name":"config","projected":{"sources":[
	            {"configMap":{"name":"gateman-tongmun","items":[{"key":"entry.json","path":"entry.json"}]}},
	            {"configMap":{"name":"gateman-tongmun-policy-123","items":[{"key":"tongmun.yaml","path":"tongmun.yaml"}]}}
	        ]}}]
	}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	return object(dep)
}

func TestRemoteGateRollout(t *testing.T) {
	const host = "portal.example.org"
	dep := gateFixture(t)
	google := modeFixture()
	google["status"] = dep["status"]
	child(google, "metadata")["generation"] = json.Number("3")
	child(google, "metadata")["annotations"] = obj{modeKey: "remote", domainKey: host}
	con := object(array(child(google, "spec", "template", "spec"), "containers")[0])
	con["envFrom"] = []any{obj{"secretRef": obj{"name": googleSecret}}}
	con["env"] = []any{obj{"name": "TONGMUN_OIDC_ALLOWED_EMAILS", "valueFrom": obj{"secretKeyRef": obj{"name": googleSecret, "key": "TONGMUN_OIDC_ALLOWED_EMAILS"}}}}
	tlsData, err := newInitTLS()
	if err != nil {
		t.Fatal(err)
	}
	origin := child(dep, "spec", "template", "spec")
	before, _ := json.Marshal(origin)
	objects := map[string]obj{}
	patches := 0
	s := initSession{uid: "uid", current: "cluster"}
	s.run = func(ctx context.Context, data []byte, args ...string) ([]byte, error) {
		args = args[3:]
		switch args[0] {
		case "get":
			switch args[2] {
			case "kube-system":
				return []byte(s.uid), nil
			case gatePrivate:
				return json.Marshal(dep)
			case "tongmun":
				return json.Marshal(google)
			}
			query := strings.Join(args, " ")
			if strings.Contains(query, ".metadata.annotations") {
				if o := objects[args[2]]; o != nil {
					return []byte(word(child(o, "metadata", "annotations"), "tongmun.com/init") + ":true:live"), nil
				}
				return nil, nil
			}
			if args[2] == gateRemote {
				return json.Marshal(objects[gateRemote])
			}
			for _, key := range []string{"tls.crt", "ca.crt", "verify-ca.crt"} {
				if !strings.Contains(query, `index .data "`+key+`"`) {
					continue
				}
				if args[2] == gateClient {
					return []byte(word(child(objects[gateClient], "data"), key)), nil
				}
				return []byte(base64.StdEncoding.EncodeToString(tlsData[args[4]+"/"+args[2]][key])), nil
			}
		case "create":
			parsed, err := bundleJSON(data)
			if err != nil {
				return nil, err
			}
			o := object(parsed)
			name := word(child(o, "metadata"), "name")
			if objects[name] != nil || o["immutable"] != true {
				t.Fatal("기존 자원 변경")
			}
			objects[name] = o
			return nil, nil
		case "patch":
			patches++
			parsed, err := bundleJSON([]byte(args[7]))
			if err != nil {
				return nil, err
			}
			meta := child(dep, "metadata")
			for _, it := range parsed.([]any) {
				op := object(it)
				val := op["value"]
				switch word(op, "path") {
				case "/metadata/uid":
					if val != meta["uid"] || word(op, "op") != "test" {
						t.Fatal("UID 확인 누락")
					}
				case "/metadata/resourceVersion":
					if val != meta["resourceVersion"] || word(op, "op") != "replace" {
						t.Fatal("경합 확인 누락")
					}
				case "/metadata/annotations":
					meta["annotations"] = val
				case "/metadata/annotations/tongmun.com~1mode":
					child(meta, "annotations")[modeKey] = val
				case "/metadata/annotations/tongmun.com~1domain":
					child(meta, "annotations")[domainKey] = val
				case "/spec/template/spec/containers/0/livenessProbe":
					object(array(origin, "containers")[0])["livenessProbe"] = val
				case "/spec/template/spec/volumes/1/projected/sources/0":
					if word(op, "op") != "replace" {
						t.Fatal("투영 목록에 중복 삽입")
					}
					array(child(object(array(origin, "volumes")[1]), "projected"), "sources")[0] = val
				default:
					t.Fatal("허용 범위 밖 변경")
				}
			}
			return nil, nil
		}
		return nil, errors.New("예상하지 않은 조회")
	}
	child(google, "metadata", "annotations")[modeKey] = "local"
	if err = s.setRemoteGate(t.Context(), host, true); err == nil || patches != 0 || len(objects) != 0 {
		t.Fatal("인증 준비 전 적용")
	}
	child(google, "metadata", "annotations")[modeKey] = "remote"
	s.admin = "owner@example.org"
	s.attempt = installAttempt{id: strings.Repeat("a", 64), uid: "old"}
	c := modeChoice{admin: s.admin, mode: "remote", domain: host, installation: s.attempt.id}
	con["env"] = append(array(con, "env"), obj{"name": "TONGMUN_INSTALL_ID", "value": c.installation})
	for _, enabled := range []bool{true, true, false, false} {
		if err = s.setRemoteGate(t.Context(), host, enabled); err != nil {
			t.Fatal(err)
		}
		if ok := s.confirmDeployment(t.Context(), c) == nil; ok != enabled {
			t.Fatal("설치 완료 전 원격 설정 검증 오류")
		}
		if enabled {
			child(google, "metadata")["uid"] = "changed"
			if s.confirmDeployment(t.Context(), c) == nil {
				t.Fatal("통문 교체 후 완료")
			}
			child(google, "metadata")["uid"] = "old"
		}
	}
	after, _ := json.Marshal(origin)
	if !reflect.DeepEqual(before, after) || patches != 2 || len(objects) != 2 {
		t.Fatal("비공개 복귀 또는 멱등성 실패")
	}
	client := child(objects[gateClient], "data")
	cert, _ := base64.StdEncoding.DecodeString(word(client, "tls.crt"))
	key, _ := base64.StdEncoding.DecodeString(word(client, "tls.key"))
	if _, e := tls.X509KeyPair(cert, key); e != nil || string(cert) != word(child(objects[gateRemote], "data"), "verify.crt") {
		t.Fatal("릴레이 키 연결 불일치")
	}
	if len(child(objects[gateRemote], "data")) != 3 || child(objects[gateRemote], "data")["tls.key"] != nil {
		t.Fatal("비밀키 노출")
	}
	child(objects[gateRemote], "data")["entry.json"] = "{}"
	if err = s.setRemoteGate(t.Context(), host, true); err == nil || patches != 2 {
		t.Fatal("기존 설정 불일치 수락")
	}
}
