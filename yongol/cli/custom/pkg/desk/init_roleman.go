package desk

import (
	"context"
	"errors"
	"fmt"
	"maps"
)

// 서비스별 용골 산출물에서 관리 화면과 키 기반 기능에 필요한 항목을 확인한다.
// 이 목록을 읽는 것은 권한 부여나 실제 인증 성공의 증거가 아니다.
var requiredRoutes = map[string]map[string]string{
	"frontman": {"GET /": "RootPage", "GET /front": "FrontPage", "GET /front/": "FrontSlashPage", "GET /api/front/home": "Home"},
	"roleman":  {"GET /roleman/": "ManagePage", "GET /api/roleman/state": "ReadState", "PUT /api/roleman/state": "SaveState"},
	"trman":    {"GET /api/trman/catalog": "Catalog"},
	"tongmun": {
		"GET /v1/whoami": "Whoami", "GET /v1/files/{id}": "GetFile", "POST /v1/files": "StartFile",
		"POST /v1/files/complete": "CompleteFile", "POST /v1/files/content": "ReadFile",
		"PUT /v1/files/content": "WriteFile", "POST /v1/files/download": "DownloadFile",
	},
}

func validateRoutes(data obj, local bool) error {
	services := []string{"frontman", "roleman", "trman", "tongmun"}
	routes := requiredRoutes
	if local {
		routes = maps.Clone(requiredRoutes)
		routes["trman"] = maps.Clone(requiredRoutes["trman"])
		routes["trman"]["GET /trman/"] = "RegistryPage"
		routes["msgman"] = map[string]string{"GET /msgman/": "StatusPage"}
		routes["gateman"] = map[string]string{"GET /gateman/": "ReadPage"}
		routes["auditman"] = map[string]string{"GET /auditman/": "AuditPage"}
		for _, app := range localWebApps {
			services = append(services, app.namespace)
		}
	}
	for _, service := range services {
		raw := word(data, service+".json")
		value, err := bundleJSON([]byte(raw))
		doc := object(value)
		if err != nil || word(doc, "schema") != "yongol-authz/v1" || word(doc, "service") != service || len(array(doc, "operations")) == 0 {
			return fmt.Errorf("tongmun-roleman-routes의 %s.json 확인 필요", service)
		}
		ops := map[string]string{}
		for _, entry := range array(doc, "operations") {
			op := object(entry)
			path := word(op, "method") + " " + word(op, "path")
			id := word(op, "operation_id")
			if ops[path] != "" || id == "" {
				return fmt.Errorf("%s.json의 중복 경로 또는 작업 이름 누락", service)
			}
			ops[path] = id
		}
		for path, id := range routes[service] {
			if ops[path] != id {
				return fmt.Errorf("%s.json에 %s (%s) 필요", service, path, id)
			}
		}
	}
	return nil
}

func (s *initSession) roleInputs(ctx context.Context, admin string) error {
	for _, pair := range [][2]string{{"roleman", "roleman-tls"}, {"roleman", "roleman-db"}, {"tongmun", "tongmun-roleman-tls"}} {
		ns, name := pair[0], pair[1]
		raw, err := s.call(ctx, nil, "get", "secret", name, "--namespace", ns, "-o", "name")
		if err != nil || len(raw) == 0 {
			return fmt.Errorf("%s/Secret/%s 사전 준비 확인 실패", ns, name)
		}
	}
	access, err := s.get(ctx, installResource{kind: "ConfigMap", ns: "roleman", name: "roleman-access"})
	fields := child(access, "data")
	if err != nil || word(fields, "admin-emails") != admin || word(fields, "bootstrap-trman") != "true" {
		return errors.New("roleman-access의 admin-emails는 승인한 관리자 한 명, bootstrap-trman은 true여야 합니다. 기존 권한은 변경하지 않습니다")
	}
	routes, err := s.get(ctx, installResource{kind: "ConfigMap", ns: "tongmun", name: "tongmun-roleman-routes"})
	if err != nil {
		return errors.New("tongmun-roleman-routes 조회 실패")
	}
	return validateRoutes(child(routes, "data"), s.choice.mode == "local")
}

func validateRoleDeployment(r installResource) error {
	pod := child(r.data, "spec", "template", "spec")
	container := object(array(pod, "containers")[0])
	secrets := map[string]bool{}
	for _, v := range array(pod, "volumes") {
		secrets[word(child(object(v), "secret"), "secretName")] = true
	}
	env := map[string]obj{}
	for _, v := range array(container, "env") {
		env[word(object(v), "name")] = object(v)
	}
	if r.part == "tongmun" {
		if !secrets["tongmun-roleman-tls"] || word(env["TONGMUN_ROLEMAN_URL"], "value") != "https://roleman.roleman.svc:8443/v1/authorize" {
			return errors.New("통문 RoleMan 인가 주소와 전용 인증서 필요")
		}
		for _, v := range array(pod, "volumes") {
			if word(child(object(v), "configMap"), "name") == "tongmun-roleman-routes" && word(env["TONGMUN_ROLEMAN_ROUTES"], "value") != "" {
				return nil
			}
		}
		return errors.New("통문 RoleMan 인가 명세 볼륨 필요")
	}
	if !secrets["roleman-tls"] || !secrets["roleman-db"] {
		return errors.New("RoleMan 서버 인증서와 DB 참조 필요")
	}
	for key, field := range map[string]string{"ROLEMAN_ADMIN_EMAILS": "admin-emails", "ROLEMAN_BOOTSTRAP_TRMAN": "bootstrap-trman"} {
		ref := child(env[key], "valueFrom", "configMapKeyRef")
		if word(ref, "name") != "roleman-access" || word(ref, "key") != field {
			return fmt.Errorf("roleman-access.%s 참조 필요", field)
		}
	}
	return nil
}
