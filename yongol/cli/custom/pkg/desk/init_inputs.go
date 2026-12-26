package desk

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type initMaterial map[string]map[string][]byte

// 완성된 묶음만 자동 준비한다. 기존 수동 묶음의 사전 조건은 바꾸지 않는다.
func managedInputs(plan []installResource, local bool) (bool, error) {
	for _, r := range plan {
		if r.label() == "tongmun/ConfigMap/tongmun-roleman-routes" {
			return true, validateRoutes(child(r.data, "data"), local)
		}
	}
	return false, nil
}

// 로컬 설치 검증과 통문 서비스 등록에 같은 웹 진입점 목록을 쓴다.
type webApp struct{ name, title, service, namespace string }

var initialWebApps = []webApp{
	{"front", "FrontMan", "frontman", "frontman"},
	{"roleman", "RoleMan", "roleman-web", "roleman"},
	{"trman", "TRMan", "trman", "trman"},
}

var localWebApps = []webApp{
	{"msgman", "MsgMan", "msgman", "msgman"},
	{"gateman", "GateMan", "gateman", "gateman"},
	{"auditman", "AuditMan", "auditman", "auditman"},
}

func webAppsFor(local bool) []webApp {
	apps := make([]webApp, 0, len(initialWebApps)+len(localWebApps))
	apps = append(apps, initialWebApps...)
	if local {
		apps = append(apps, localWebApps...)
	}
	return apps
}

// 설치가 끝나면 TRMan이 읽을 초기 구성이다. 별도 설치 후보나 실행 상태로 사용하지 않는다.
func localWebPlan(plan []installResource, bundle *initBundle) error {
	if err := checkLocalWebApps(plan); err != nil {
		return err
	}
	return initialRegistry(plan, bundle)
}

func initialRegistry(plan []installResource, bundle *initBundle) error {
	var catalog *installResource
	for i := range plan {
		r := &plan[i]
		if r.part != "trman" || r.ns != "trman" || r.kind != "ConfigMap" || !strings.HasPrefix(r.name, "trman-catalog-") {
			continue
		}
		fields := child(r.data, "data")
		empty, ok := fields["installed.json"]
		if !ok {
			continue
		}
		if catalog != nil || r.data["immutable"] != true || word(fields, "catalog.json") == "" || empty != `{"items":[]}` {
			return errors.New("TRMan 초기 설치 명부는 불변 카탈로그의 빈 installed.json 한 개여야 합니다")
		}
		catalog = r
	}
	// 두 설치 모드 모두 설치 명부를 작성한다. 웹 권한과 별개다.
	if catalog == nil {
		return errors.New("TRMan 초기 설치 명부 installed.json이 없습니다. 공식 TRMan 묶음을 확인하세요")
	}
	names := withCertMan(initComponents, bundle.hasCertMan())
	var items []obj
	for _, part := range bundle.Parts {
		if slices.Contains(names[3:], part.Name) {
			items = append(items, obj{"name": part.Name, "version": part.Version})
		}
	}
	if len(items) != len(names[3:]) {
		return errors.New("필수 초기 설치 명부 불일치")
	}
	raw, err := json.Marshal(obj{"items": items})
	if err != nil {
		return err
	}
	// 설치용 사본만 채운다. 서명 원본이나 등록 후보 catalog.json은 건드리지 않는다.
	fields := maps.Clone(child(catalog.data, "data"))
	fields["installed.json"] = string(raw)
	catalog.data = maps.Clone(catalog.data)
	catalog.data["data"] = fields
	return nil
}

func checkLocalWebApps(plan []installResource) error {
	services := map[string]obj{}
	for _, r := range plan {
		if r.kind == "Service" {
			services[r.ns+"/"+r.name] = child(r.data, "spec")
		}
	}
	for _, app := range webAppsFor(true) {
		key := app.namespace + "/" + app.service
		spec := services[key]
		found := false
		for _, v := range array(spec, "ports") {
			port := object(v)
			protocol := word(port, "protocol")
			if fmt.Sprint(port["port"]) == "8080" && (protocol == "" || protocol == "TCP") {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("로컬 %s 화면에 필요한 Service %s TCP 8080을 확인하세요", app.title, key)
		}
	}
	return nil
}

func makeInputs(admin string, local bool) (initMaterial, error) {
	keys, err := newInitTLS()
	if err != nil {
		return nil, err
	}
	db, err := newInitPostgres()
	if err != nil {
		return nil, err
	}
	pg := keys["postgres/postgres-server-tls"]["ca.crt"]
	for name, values := range db {
		if values["pgpass"] != nil {
			values["ca.crt"] = pg
		}
		keys[name] = values
	}
	for _, ns := range []string{"frontman", "msgman", "tongmun"} {
		keys["ConfigMap/"+ns+"/"+ns+"-postgres-ca"] = map[string][]byte{"ca.crt": pg}
	}
	for _, ns := range []string{"frontman", "auditman", "tongmun"} {
		keys["ConfigMap/"+ns+"/"+ns+"-msgman-ca"] = map[string][]byte{"ca.crt": keys["msgman/msgman-issuer-ca"]["tls.crt"]}
	}
	keys["ConfigMap/tongmun/verify-bootstrap-msgman-ca"] = keys["ConfigMap/tongmun/tongmun-msgman-ca"]
	var clients []byte
	for _, ref := range []string{"frontman/frontman-issuer-ca", "auditman/auditman-issuer-ca", "tongmun/tongmun-delegation-issuer-ca"} {
		clients = append(clients, keys[ref]["tls.crt"]...)
	}
	clients = append(clients, keys["tongmun/verify-bootstrap-msgman"]["ca.crt"]...)
	keys["ConfigMap/msgman/msgman-client-ca"] = map[string][]byte{"ca.crt": clients}
	// 최초 기기용 인증서는 발급하지 않는다. 이 CA의 비밀키는 보관하지 않는다.
	ca, err := newInitAuthority("tongmun-device", time.Now().UTC())
	if err != nil {
		return nil, errors.New("기기 신뢰 준비 실패")
	}
	keys["ConfigMap/tongmun/tongmun-client-ca"] = map[string][]byte{"client-ca.crt": ca.data["tls.crt"]}
	keys["ConfigMap/tongmun/tongmun-web-ca"] = map[string][]byte{"ca.crt": keys["tongmun/tongmun-issuer-ca"]["tls.crt"]}
	keys["ConfigMap/roleman/roleman-access"] = map[string][]byte{"admin-emails": []byte(admin), "bootstrap-trman": []byte("true")}
	keys["msgman/msgman-admins"] = map[string][]byte{"emails": []byte(admin)}
	keys["tongmun/tongmun-login"] = map[string][]byte{"TONGMUN_OIDC_REDIRECT_URL": []byte("https://bootstrap.tongmun.invalid/v1/login"), "TONGMUN_OIDC_ALLOWED_EMAILS": []byte(admin)}
	var apps []obj
	for _, a := range webAppsFor(local) {
		apps = append(apps, obj{"name": a.name, "title": a.title, "group": "MAN", "origin": "http://" + a.service + "." + a.namespace + ".svc:8080", "emails": []string{admin}})
	}
	services, err := json.Marshal(apps)
	if err != nil {
		return nil, err
	}
	keys["tongmun/tongmun-services"] = map[string][]byte{"services": services}
	return keys, nil
}

func inputResource(key string) installResource {
	kind := "Secret"
	if strings.HasPrefix(key, "ConfigMap/") {
		kind = "ConfigMap"
		key = strings.TrimPrefix(key, "ConfigMap/")
	}
	ns, name, _ := strings.Cut(key, "/")
	return installResource{kind: kind, ns: ns, name: name}
}

func bootstrapID(uid, admin, digest string) string {
	sum := sha256.Sum256([]byte(uid + "\x00" + admin + "\x00" + digest))
	return hex.EncodeToString(sum[:])
}

// 기존 비밀의 내용은 조회하지 않는다. 설치 단위와 불변성만 대조한다.
func (s *initSession) inputExists(ctx context.Context, r installResource, id string) (bool, error) {
	query := `go-template={{index .metadata.annotations "tongmun.com/init"}}:{{.immutable}}:{{if .metadata.deletionTimestamp}}deleting{{else}}live{{end}}`
	value, err := s.call(ctx, nil, resourceArgs(r, "get", strings.ToLower(r.kind), r.name, "--ignore-not-found", "-o", query)...)
	if err != nil {
		return false, errors.New(r.label() + " 초기 자원 상태 확인 실패")
	}
	if len(value) == 0 {
		return false, nil
	}
	if string(value) != id+":true:live" {
		return false, errors.New(r.label() + " 기존 신뢰·권한 보존을 위해 중단")
	}
	return true, nil
}

func (s *initSession) createInput(ctx context.Context, r installResource, id string, data map[string][]byte) error {
	uid, err := s.cluster(ctx)
	if err != nil || uid != s.uid {
		return errors.New("승인한 클러스터가 달라졌습니다")
	}
	fields := obj{}
	for key, v := range data {
		if len(v) == 0 {
			return errors.New(r.label() + " 빈 초기값")
		}
		if r.kind == "ConfigMap" {
			fields[key] = string(v)
		} else {
			fields[key] = base64.StdEncoding.EncodeToString(v)
		}
	}
	item := obj{"apiVersion": "v1", "kind": r.kind, "metadata": obj{"name": r.name, "namespace": r.ns, "annotations": obj{"tongmun.com/init": id}}, "immutable": true, "data": fields}
	if strings.HasSuffix(r.name, "-issuer-ca") {
		item["type"] = "kubernetes.io/tls"
	}
	body, err := json.Marshal(item)
	if err != nil {
		return errors.New("초기값 직렬화 실패")
	}
	_, err = s.call(ctx, body, resourceArgs(r, "create", "-f", "-", "--validate=strict", "-o", "name")...)
	if err != nil {
		return errors.New(r.label() + " 생성 실패. 기존 초기값은 교체하지 않습니다")
	}
	return nil
}

func (s *initSession) provision(ctx context.Context, admin, id string) error {
	inputs, err := makeInputs(admin, s.choice.mode == "local")
	if err != nil {
		return err
	}
	if s.certman != nil {
		if err = certManTrust(inputs); err != nil {
			return err
		}
	}
	names := slices.Sorted(maps.Keys(inputs))
	var present int
	for _, n := range names {
		exists, err := s.inputExists(ctx, inputResource(n), id)
		if err != nil {
			return err
		}
		if exists {
			present++
		}
	}
	if present == len(names) {
		return nil
	}
	if present != 0 {
		return errors.New("일부만 있는 초기 신뢰 자료입니다. 기존 비밀과 다른 세대를 섞을 수 없습니다")
	}
	for _, n := range names {
		if err = s.createInput(ctx, inputResource(n), id, inputs[n]); err != nil {
			return err
		}
	}
	return nil
}

// cert-manager가 생성한 위임 공개 인증서만 읽는다. 비밀키를 CLI에 전달하지 않는다.
func (s *initSession) pinGateway(ctx context.Context, id string) error {
	get := func(name, field string) ([]byte, error) {
		encoded, err := s.call(ctx, nil, "get", "secret", name, "--namespace", "tongmun", "-o", "jsonpath={.data."+field+"}")
		if err != nil {
			return nil, errors.New("위임 공개 인증서 조회 실패")
		}
		return base64.StdEncoding.DecodeString(string(encoded))
	}
	raw, e1 := get("tongmun-delegation-tls", `tls\.crt`)
	ca, e2 := get("tongmun-delegation-issuer-ca", `tls\.crt`)
	cert, rest := pem.Decode(raw)
	roots := x509.NewCertPool()
	invalid := errors.New("통문 위임 인증서 신뢰 검증 실패")
	if e1 != nil || e2 != nil || cert == nil || cert.Type != "CERTIFICATE" || len(rest) != 0 || !roots.AppendCertsFromPEM(ca) {
		return invalid
	}
	leaf, err := x509.ParseCertificate(cert.Bytes)
	if err != nil || len(leaf.URIs) != 1 || leaf.URIs[0].String() != "spiffe://tongmun.com/ns/tongmun/sa/tongmun" {
		return invalid
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return invalid
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(cert.Bytes))
	r := inputResource("msgman/msgman-gateway")
	marker := bootstrapID(id, r.name, hash)
	exists, err := s.inputExists(ctx, r, marker)
	if err != nil || exists {
		return err
	}
	return s.createInput(ctx, r, marker, map[string][]byte{"sha256": []byte(hash)})
}
