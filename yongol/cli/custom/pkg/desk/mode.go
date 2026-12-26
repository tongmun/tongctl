package desk

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const googleSecret = "tongmun-mode-google"
const modeKey = "tongmun.com/mode"
const portKey = "tongmun.com/local-port"
const domainKey = "tongmun.com/domain"

var gatewayResource = installResource{kind: "Deployment", ns: "tongmun", name: "tongmun"}

func changeMode(ctx context.Context, d desk, o options) error {
	target := o.str("target")
	if target != "" && target != "local" && target != "remote" {
		return errors.New("사용법  tongctl mode [local|remote]")
	}
	if o.flag("json") || o.str("profile") != "" {
		return errors.New("mode는 설치 관리자용입니다. --json 및 --profile을 빼세요")
	}
	s := &initSession{desk: d, reader: bufio.NewScanner(d.in), onlyTarget: detectTarget(ctx)}
	if err := s.discover(ctx, nil); err != nil {
		return err
	}
	if err := s.selectCluster(ctx, o, k3sAccess, localKube); err != nil {
		return err
	}
	if s.authenticate != nil {
		if err := s.authenticate(ctx); err != nil {
			return err
		}
	}
	name, err := s.run(ctx, nil, "config", "current-context")
	s.current = strings.TrimSpace(string(name))
	if err != nil || s.current == "" || strings.ContainsAny(s.current, "\r\n\x00") {
		return errors.New("클러스터 접속 설정을 확인하세요")
	}
	s.uid, err = s.cluster(ctx)
	if s.selectedUID != "" && s.selectedUID != s.uid {
		return errors.New("선택한 클러스터가 변경되었습니다")
	}
	if err != nil {
		return err
	}
	return s.manageMode(ctx, target)
}

func (s *initSession) manageMode(ctx context.Context, target string) error {
	dep, err := s.get(ctx, gatewayResource)
	if err != nil || dep == nil {
		return errors.New("통문 설치를 확인할 수 없습니다. tongctl init을 먼저 실행하세요")
	}
	a := child(dep, "metadata", "annotations")
	current := word(a, modeKey)
	s.previousPort, _ = strconv.Atoi(word(a, portKey))
	if target == "" {
		fmt.Fprintf(s.out, "클러스터    %s\n", s.current)
		if !workloadReady(dep) {
			fmt.Fprintln(s.out, "전환 중 또는 준비되지 않음")
		}
		switch current {
		case "local":
			fmt.Fprintf(s.out, "로컬    http://localhost:%d/   로그인 생략\n", s.previousPort)
			if !frontReady(ctx, s.previousPort) {
				fmt.Fprintln(s.out, "화면 연결 안 됨. tongctl mode local로 다시 연결하세요.")
			}
		case "remote":
			fmt.Fprintf(s.out, "고급 설정    https://%s/   마지막 확인 상태 · %s (AWS 실시간 조회 제외)\n", word(a, domainKey), accessText(word(a, accessKey)))
		default:
			fmt.Fprintln(s.out, "운영 모드 미등록. 기존 외부 연결 여부를 확인하세요.")
		}
		if word(a, domainKey) != "" {
			fmt.Fprintln(s.out, residualCosts)
		}
		return nil
	}
	access, err := s.get(ctx, installResource{ns: "roleman", name: "roleman-access", kind: "ConfigMap"})
	if err != nil {
		return err
	}
	owner := word(child(access, "data"), "admin-emails")
	if owner == "" || s.readAdmin(options{"email": owner}) != nil {
		return errors.New("기존 단일 관리자 확인 실패")
	}
	if current == target && target == "local" && workloadReady(dep) && s.previousPort >= 1024 && s.previousPort <= 65535 {
		if frontReady(ctx, s.previousPort) {
			fmt.Fprintf(s.out, "http://localhost:%d/\n", s.previousPort)
			return nil
		}
	}
	c, err := s.chooseMode(ctx, target)
	if err != nil {
		return err
	}
	if target == "remote" {
		if err = s.remoteAWS(ctx, c.domain); err != nil {
			return err
		}
		ref := installResource{kind: "Deployment", name: "certman", ns: "certman", part: "certman"}
		deployed, e := s.get(ctx, ref)
		if e != nil {
			return e
		}
		if deployed != nil {
			if word(a, domainKey) != c.domain || !workloadReady(deployed) {
				return errors.New("고급 3 CertMan의 원본 또는 준비 상태가 다릅니다. 같은 설정으로 tongctl init을 재실행하세요")
			}
			s.certman = &ref
		}
	}
	return s.activate(ctx, c, false)
}

// 인증용 Secret은 갱신하지 않는다. 클러스터, 관리자 및 도메인이 모두 같아야 재사용한다.
func (s *initSession) prepareGoogle(ctx context.Context, c modeChoice) error {
	data, err := s.googleInput(ctx, c)
	if err != nil {
		return err
	}
	ref := installResource{ns: "tongmun", name: googleSecret, kind: "Secret"}
	id := bootstrapID(s.uid, c.admin, c.domain)
	if data != nil {
		return s.createInput(ctx, ref, id, data)
	}
	ok, err := s.inputExists(ctx, ref, id)
	if err != nil || !ok {
		return errors.New("기존 Google 관리자 또는 도메인이 다릅니다. 인증 설정은 변경하지 않았습니다")
	}
	return nil
}

func (s *initSession) activate(ctx context.Context, c modeChoice, fresh bool) error {
	dep, err := s.get(ctx, gatewayResource)
	if err != nil || dep == nil {
		return errors.New("통문 Deployment 조회 실패")
	}
	ann := child(dep, "metadata", "annotations")
	domain := word(ann, domainKey)
	if c.mode == "remote" {
		if domain != "" && domain != c.domain {
			return errors.New("기존 통문의 도메인이 다릅니다. 외부 설정을 변경하지 않았습니다")
		}
		return s.remoteMode(ctx, c, fresh)
	}
	if word(ann, modeKey) == "remote" {
		if err = s.disconnect(ctx, domain); err != nil {
			return err
		}
	}
	if err = s.switchGateway(ctx, c, fresh); err != nil {
		return err
	}
	if err = s.startForward(ctx, c.port); err != nil {
		return fmt.Errorf("로컬 화면 연결 실패. tongctl mode local로 재시도하세요. %w", err)
	}
	fmt.Fprintf(s.out, "통문 로컬 화면이 준비되었습니다.\nhttp://localhost:%d/\n", c.port)
	if domain != "" {
		fmt.Fprintln(s.out, residualCosts)
	}
	return nil
}

func (s *initSession) switchGateway(ctx context.Context, c modeChoice, fresh bool) error {
	dep, err := s.get(ctx, gatewayResource)
	if err != nil || dep == nil {
		return errors.New("통문 Deployment 조회 실패")
	}
	patch, err := modePatch(dep, c, s.admin)
	if err != nil {
		return err
	}
	if !fresh {
		fmt.Fprintf(s.out, "대상 클러스터 %q · %s 전환\n", s.current, c.mode)
	}
	if id, e := s.cluster(ctx); e != nil || id != s.uid {
		return errors.New("클러스터가 변경되었습니다")
	}
	if len(patch) > 0 {
		_, err = s.call(ctx, nil, "patch", "deployment", "tongmun", "--namespace", "tongmun", "--type=json", "-p", string(patch), "-o", "name")
		if err != nil {
			return errors.New("통문 설정 적용 실패. 변경 충돌 또는 권한을 확인하세요")
		}
	}
	if c.installation != "" {
		s.attempt.uid = word(child(dep, "metadata"), "uid")
	}
	if err = s.waitMode(ctx, c, word(child(dep, "metadata"), "uid")); err != nil {
		return err
	}
	return nil
}

func (s *initSession) waitMode(ctx context.Context, c modeChoice, uid string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		dep, err := s.get(ctx, gatewayResource)
		if err != nil || word(child(dep, "metadata"), "uid") != uid {
			return errors.New("전환 도중 통문 대상이 변경되었습니다")
		}
		pending, err := modePatch(dep, c, s.admin)
		if err != nil || len(pending) > 0 {
			return errors.New("전환 도중 설정이 변경되었습니다")
		}
		if workloadReady(dep) {
			return nil
		}
		if sleep(ctx, time.Second) != nil {
			return errors.New("통문 전환 준비를 확인하지 못했습니다. tongctl mode로 확인하세요")
		}
	}
}

// 기존 Secret과 권한 대장은 그대로 두고 게이트웨이 컨테이너의 참조만 바꾼다.
// Recreate 방식은 이전 Pod의 접속이 끊긴 후에만 새 리스너를 띄운다.
func modePatch(dep obj, c modeChoice, owner string) ([]byte, error) {
	meta := child(dep, "metadata")
	spec := child(dep, "spec", "template", "spec")
	containers := array(spec, "containers")
	bad := errors.New("지원하지 않는 통문 배포 설정입니다. 기존 인증을 보존합니다")
	if word(meta, "uid") == "" || word(meta, "resourceVersion") == "" || word(child(dep, "spec", "strategy"), "type") != "Recreate" || len(containers) != 1 || spec["hostNetwork"] == true || owner == "" {
		return nil, bad
	}
	container := object(containers[0])
	sources := array(container, "envFrom")
	if word(container, "name") != "tongmun" || len(sources) != 1 {
		return nil, bad
	}
	src := word(child(object(sources[0]), "secretRef"), "name")
	if src != "tongmun-login" && src != googleSecret {
		return nil, bad
	}
	ann := child(meta, "annotations")
	const base = "/spec/template/spec/containers/0/"
	var ops []obj
	replace := func(path string, value any) { ops = append(ops, obj{"op": "replace", "path": path, "value": value}) }
	set := func(path string, value any) { ops = append(ops, obj{"op": "add", "path": path, "value": value}) }
	if ann == nil {
		set("/metadata/annotations", obj{})
	}
	mark := func(key, val string) {
		if word(ann, key) != val {
			set("/metadata/annotations/"+strings.ReplaceAll(key, "/", "~1"), val)
		}
	}
	mark(modeKey, c.mode)
	secret, key, from := "tongmun-admins", "emails", "tongmun-login"
	desired := map[string]string{}
	switch c.mode {
	case "local":
		if c.port < 1024 || c.port > 65535 || c.admin != owner {
			return nil, bad
		}
		mark(portKey, strconv.Itoa(c.port))
		desired["TONGMUN_LOCAL_ADMIN"] = owner
		desired["TONGMUN_LOCAL_PORT"] = strconv.Itoa(c.port)
	case "remote":
		if !wizardDomain(c.domain) || c.admin == "" || c.admin == wizardLocalAdmin || (owner != wizardLocalAdmin && owner != c.admin) {
			return nil, bad
		}
		if c.installation != "" {
			if !bundleSum.MatchString(c.installation) {
				return nil, bad
			}
			desired["TONGMUN_INSTALL_ID"] = c.installation
		}
		secret, key, from = googleSecret, "TONGMUN_OIDC_ALLOWED_EMAILS", googleSecret
		mark(domainKey, c.domain)
		if owner == wizardLocalAdmin {
			desired["TONGMUN_REMOTE_ADMIN"] = c.admin
		}
	default:
		return nil, bad
	}
	if src != from {
		set(base+"envFrom/0/secretRef/name", from)
	}
	found := false
	seen := map[string]bool{}
	env := array(container, "env")
	for i := len(env) - 1; i >= 0; i-- {
		v := object(env[i])
		name := word(v, "name")
		path := base + "env/" + strconv.Itoa(i)
		if seen[name] {
			return nil, bad
		}
		seen[name] = true
		switch name {
		case "TONGMUN_OIDC_ALLOWED_EMAILS":
			found = true
			ref := child(v, "valueFrom", "secretKeyRef")
			if word(ref, "name") != secret || word(ref, "key") != key {
				replace(path, obj{"name": name, "valueFrom": obj{"secretKeyRef": obj{"name": secret, "key": key}}})
			}
		case "TONGMUN_LOCAL_PORT", "TONGMUN_LOCAL_ADMIN", "TONGMUN_REMOTE_ADMIN", "TONGMUN_INSTALL_ID":
			if val, ok := desired[name]; !ok {
				ops = append(ops, obj{"op": "remove", "path": path})
			} else if word(v, "value") != val {
				replace(path, obj{"name": name, "value": val})
			}
		}
	}
	if !found {
		return nil, bad
	}
	for _, name := range []string{"TONGMUN_LOCAL_ADMIN", "TONGMUN_LOCAL_PORT", "TONGMUN_REMOTE_ADMIN", "TONGMUN_INSTALL_ID"} {
		if val, ok := desired[name]; ok && !seen[name] {
			set(base+"env/-", obj{"name": name, "value": val})
		}
	}
	if len(ops) == 0 {
		return nil, nil
	}
	return json.Marshal(append([]obj{{"op": "test", "path": "/metadata/resourceVersion", "value": word(meta, "resourceVersion")}}, ops...))
}
