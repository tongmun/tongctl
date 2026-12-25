package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

// 실행 파일은 두 개의 고정된 kubectl 경로 중 하나다. 묶음의 명령줄을 실행하지 않는다.
type kubeRun func(context.Context, []byte, ...string) ([]byte, error)

func localKube() (kubeRun, error) {
	path, err := exec.LookPath("kubectl")
	var prefix []string
	if err != nil {
		path, err = exec.LookPath("k3s")
		if err != nil {
			return nil, exec.ErrNotFound
		}
		prefix = []string{"kubectl"}
	}
	return func(ctx context.Context, data []byte, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, append(prefix, args...)...)
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stderr = io.Discard
		output, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err = cmd.Start(); err != nil {
			return nil, err
		}
		buf, err := io.ReadAll(io.LimitReader(output, 8<<20+1))
		if err != nil || len(buf) > 8<<20 {
			cancel()
			_ = cmd.Wait()
			return nil, errors.New("클러스터 응답 크기 또는 읽기 오류")
		}
		return buf, cmd.Wait()
	}, nil
}

type initSession struct {
	desk
	reader       *bufio.Scanner
	run          kubeRun
	current, uid string
}

func initialize(ctx context.Context, d desk, o options) error {
	run, _ := localKube()
	return startInstall(ctx, d, o, run)
}
func (s *initSession) ask(prompt string) (string, error) {
	if _, err := fmt.Fprint(s.out, prompt+"\n> "); err != nil {
		return "", err
	}
	if !s.reader.Scan() {
		return "", errors.New("입력 또는 명시 승인이 필요합니다. 작업을 중단했습니다")
	}
	return strings.TrimSpace(s.reader.Text()), nil
}
func (s *initSession) proposeK3s() error {
	answer, err := s.ask("사용 가능한 kubectl 또는 k3s 컨텍스트가 없습니다. 기존 클러스터 설정을 먼저 확인하세요. 새 호스트에 k3s 설치를 검토하려면 'k3s 검토'를 입력하세요")
	if err != nil || answer != "k3s 검토" {
		return errors.New("k3s 설치 미승인. 호스트를 변경하지 않았습니다")
	}
	return errors.New("운영자가 공식 k3s 설치 절차와 권한을 검토해 직접 설치한 뒤 컨텍스트를 지정하고 다시 실행하세요. 자동 설치는 하지 않습니다")
}
func (s *initSession) call(ctx context.Context, data []byte, args ...string) ([]byte, error) {
	head := []string{"--context", s.current, "--request-timeout=30s"}
	return s.run(ctx, data, append(head, args...)...)
}
func (s *initSession) cluster(ctx context.Context) (string, error) {
	raw, err := s.call(ctx, nil, "get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	uid := strings.TrimSpace(string(raw))
	if err != nil || !initNames.MatchString(uid) {
		return "", errors.New("현재 클러스터의 kube-system UID 확인 실패. 접속과 조회 권한을 확인하세요")
	}
	return uid, nil
}
func startInstall(ctx context.Context, d desk, o options, run kubeRun) error {
	if o.flag("json") || o.str("profile") != "" {
		return errors.New("init은 현재 kubectl 컨텍스트와 대화형 승인만 사용합니다. --json 및 --profile을 빼세요")
	}
	s := &initSession{desk: d, reader: bufio.NewScanner(d.in), run: run}
	if run == nil {
		return s.proposeK3s()
	}
	raw, err := run(ctx, nil, "config", "current-context")
	if err != nil {
		return errors.New("현재 컨텍스트를 확인하지 못했습니다. 기존 kubectl 또는 k3s 설정과 권한을 확인하세요. 새 설치는 중단합니다")
	}
	s.current = strings.TrimSpace(string(raw))
	if s.current == "" {
		return s.proposeK3s()
	}
	if len(s.current) > 256 || strings.ContainsAny(s.current, "\r\n\x00") {
		return errors.New("잘못된 kubectl 컨텍스트 이름")
	}
	s.uid, err = s.cluster(ctx)
	if err != nil {
		return err
	}
	raw, err = s.call(ctx, nil, "version", "-o", "json")
	var version obj
	if err != nil || json.Unmarshal(raw, &version) != nil || word(child(version, "serverVersion"), "gitVersion") == "" {
		return errors.New("Kubernetes 서버 버전 조회 실패")
	}
	v := word(child(version, "serverVersion"), "gitVersion")
	fields := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(fields) < 2 {
		return errors.New("Kubernetes 버전 형식 불일치")
	}
	minor, convErr := strconv.Atoi(fields[1])
	if convErr != nil || fields[0] != "1" || minor < 30 {
		return errors.New("ValidatingAdmissionPolicy v1에 Kubernetes 1.30 이상이 필요합니다")
	}
	family := "Kubernetes"
	if strings.Contains(v, "k3s") {
		family = "k3s"
	}
	dir := o.str("bundle")
	if dir == "" {
		dir, err = s.ask("오프라인 설치 묶음 경로")
		if err != nil {
			return err
		}
	}
	bundle, err := readBundle(dir)
	if err != nil {
		return err
	}
	admin := o.str("admin")
	if admin == "" {
		admin, err = s.ask("최초 관리자 이메일")
		if err != nil {
			return err
		}
	}
	addr, err := mail.ParseAddress(admin)
	if err != nil || addr.Address != admin || len(admin) > 254 || strings.ContainsAny(admin, " ,;\r\n\t\\\"") {
		return errors.New("최초 관리자 이메일 한 개를 확인하세요")
	}
	plan, err := initPlan(bundle, admin)
	if err != nil {
		return err
	}
	if err = s.roleInputs(ctx, admin); err != nil {
		return err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s %q 컨텍스트 %q 클러스터 UID %s\n묶음 SHA256 %s\n", family, v, s.current, s.uid, bundle.Digest)
	for _, part := range bundle.Parts {
		fmt.Fprintf(&out, "%s %s  %s\n", part.Name, part.Version, part.SHA256)
		for _, img := range part.Images {
			fmt.Fprintln(&out, " ", img)
		}
	}
	for _, r := range plan {
		fmt.Fprintln(&out, " ", r.label())
	}
	fmt.Fprintf(&out, "비공개 설치. 최초 관리자 %q. 기존 자원·권한·인증서 변경 및 자동 연장 금지.\n", admin)
	fmt.Fprintln(&out, "RoleMan 빈 DB 최초 관리자만 route/front RootPage·FrontPage·FrontSlashPage·Home, route/roleman ManagePage·ReadState·SaveState, route/trman Catalog 허용. Change 제외.")
	fmt.Fprintln(&out, "최초 승인만, 파일 권한 없음. front spiffe://tongmun.com/ns/frontman/sa/frontman 구독 decision.requested 90일")
	fmt.Fprintln(&out, "auditman spiffe://tongmun.com/ns/auditman/sa/auditman 발행 audit.incident 구독 audit.observed 90일")
	fmt.Fprintln(&out, "verify-bootstrap spiffe://tongmun.com/ns/tongmun/sa/verify-bootstrap 발행 audit.observed 구독 audit.incident 1시간")
	fmt.Fprintln(&out, "누락 자원만 생성하고 기존 명세가 다르면 중단합니다. 현재 실행 검증용 Job은 매번 새로 만듭니다.")
	if _, err = io.WriteString(s.out, out.String()); err != nil {
		return err
	}
	answer, err := s.ask("대상 확인을 위해 위 클러스터 UID를 입력하세요")
	if err != nil || answer != s.uid {
		return errors.New("클러스터 선택 미확인. 변경하지 않았습니다")
	}
	answer, err = s.ask("독립적으로 확인한 묶음 지문과 변경 내용을 승인하면 '설치 <SHA256 전체>'를 입력하세요")
	if err != nil || answer != "설치 "+bundle.Digest {
		return errors.New("변경 미승인. 설치하지 않았습니다")
	}
	if err = s.roleInputs(ctx, admin); err != nil {
		return err
	}
	return s.install(ctx, plan, admin)
}
func (s *initSession) install(ctx context.Context, plan []installResource, admin string) error {
	var ready int
	var trusted, registered, verified bool
	for _, r := range plan {
		if r.kind == "Deployment" && r.part == "roleman" {
			if err := s.roleInputs(ctx, admin); err != nil {
				return err
			}
		}
		if err := s.ensure(ctx, r); err != nil {
			return fmt.Errorf("%s 미완료: %w. 원인을 해결하고 같은 묶음으로 다시 실행하세요", r.label(), err)
		}
		switch {
		case r.kind == "Deployment" && slices.Contains(initComponents[3:], r.part):
			ready++
		case r.kind == "Job" && r.name == "trust-bootstrap":
			trusted = true
		case r.kind == "Job" && r.name == "sql-bootstrap":
			registered = true
		case r.kind == "Job" && r.phase == 13:
			verified = true
		}
		fmt.Fprintln(s.out, "확인", r.label())
	}
	// 검증 Job을 기다리는 동안 상태가 바뀐 서비스는 완료로 보지 않는다.
	for _, r := range plan {
		if r.kind != "Deployment" && r.kind != "StatefulSet" {
			continue
		}
		current, err := s.get(ctx, r)
		if err != nil || !includes(current, r.data) || child(current, "metadata")["deletionTimestamp"] != nil || !workloadReady(current) {
			return fmt.Errorf("%s 최종 준비 재확인 실패", r.label())
		}
	}
	facts := tm.NewContext()
	facts.Set("init", obj{"ready": ready == len(initComponents[3:]), "trusted": trusted, "registered": registered, "verified": verified})
	score, _ := policy.CheckingInstallComplete(facts, nil)
	if score <= 0 {
		return errors.New("필수 7개 준비·신뢰·등록·실제 통신·방어·감사 검증 미완료")
	}
	_, err := fmt.Fprintln(s.out, "비공개 필수 구성 설치와 검증을 마쳤습니다. 관리자 로그인과 외부 공개는 별도 절차입니다.")
	return err
}

// 서버가 더한 기본 속성은 허용하되 요청한 값과 순서가 하나라도 다르면 인수하지 않는다.
func includes(have, want any) bool {
	switch w := want.(type) {
	case obj:
		m, ok := have.(obj)
		if !ok {
			return false
		}
		for k, v := range w {
			if !includes(m[k], v) {
				return false
			}
		}
		return true
	case []any:
		a, ok := have.([]any)
		if !ok || len(a) != len(w) {
			return false
		}
		for i, v := range w {
			if !includes(a[i], v) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(have, want)
	}
}
func resourceArgs(r installResource, args ...string) []string {
	if r.ns != "" {
		args = append(args, "--namespace", r.ns)
	}
	return args
}
func (s *initSession) get(ctx context.Context, r installResource) (obj, error) {
	resource := strings.ToLower(r.kind)
	if r.kind == "Certificate" || r.kind == "Issuer" {
		resource += "s.cert-manager.io"
	}
	raw, err := s.call(ctx, nil, resourceArgs(r, "get", resource, r.name, "--ignore-not-found", "-o", "json")...)
	if err != nil {
		return nil, errors.New("조회 실패. 권한, API 설치 및 연결 상태를 확인하세요")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	v, err := bundleJSON(raw)
	if err != nil || object(v) == nil {
		return nil, errors.New("자원 조회 응답 형식 불일치")
	}
	return object(v), nil
}

// 서버 상태와 바인딩된 PVC의 동적 필드는 입력 명세 제한과 구분한다.
func (r installResource) checkCurrent(got obj) error {
	if r.kind == "PersistentVolumeClaim" {
		return nil
	}
	r.data = got
	if r.phase == 13 {
		r.name = "verify-bootstrap"
	}
	return r.private()
}
func (s *initSession) ensure(ctx context.Context, r installResource) error {
	got, err := s.get(ctx, r)
	if err != nil {
		return err
	}
	if got != nil {
		if r.phase == 13 {
			return errors.New("새 검증 Job 이름 충돌")
		}
		if !includes(got, r.data) || child(got, "metadata")["deletionTimestamp"] != nil {
			return errors.New("기존 자원과 설치 계획이 다릅니다. 자동 교체하지 않습니다")
		}
		if err = r.checkCurrent(got); err != nil {
			return err
		}
	} else {
		if r.kind == "Certificate" {
			ref := word(child(r.data, "spec"), "secretName")
			raw, err := s.call(ctx, nil, resourceArgs(r, "get", "secret", ref, "--ignore-not-found", "-o", "name")...)
			if err != nil || len(bytes.TrimSpace(raw)) != 0 {
				return errors.New("인증서 Secret이 이미 있거나 부재 확인 실패. 기존 인증서 보존을 위해 중단")
			}
		}
		uid, err := s.cluster(ctx)
		if err != nil || uid != s.uid {
			return errors.New("승인된 클러스터 재확인 실패")
		}
		body, err := json.Marshal(r.data)
		if err != nil {
			return err
		}
		_, err = s.call(ctx, body, resourceArgs(r, "create", "-f", "-", "--validate=strict", "-o", "name")...)
		if err != nil {
			return errors.New("생성 실패. 승인된 입력과 권한, 사전 준비 자원을 확인하세요")
		}
	}
	if !slices.Contains([]string{"Deployment", "StatefulSet", "Job", "Certificate", "Issuer", "CustomResourceDefinition"}, r.kind) {
		return nil
	}
	return s.wait(ctx, r)
}
func workloadReady(got obj) bool {
	st := child(got, "status")
	generation := child(got, "metadata")["generation"]
	return generation != nil && st["observedGeneration"] == generation && st["replicas"] == json.Number("1") && st["readyReplicas"] == json.Number("1") && st["updatedReplicas"] == json.Number("1")
}

func (s *initSession) wait(parent context.Context, r installResource) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	for {
		got, err := s.get(ctx, r)
		if err != nil {
			return err
		}
		if got == nil || !includes(got, r.data) || child(got, "metadata")["deletionTimestamp"] != nil {
			return errors.New("자원 또는 승인된 명세가 준비 도중 변경됨")
		}
		if err := r.checkCurrent(got); err != nil {
			return err
		}
		st := child(got, "status")
		switch r.kind {
		case "Deployment", "StatefulSet":
			if workloadReady(got) {
				return nil
			}
		default:
			want := map[string]string{"Job": "Complete", "Certificate": "Ready", "Issuer": "Ready", "CustomResourceDefinition": "Established"}[r.kind]
			for _, v := range array(st, "conditions") {
				c := object(v)
				if word(c, "status") != "True" {
					continue
				}
				if word(c, "type") == "Failed" {
					return errors.New("작업이 실패했습니다. 운영자가 해당 Job과 신뢰·등록·감사 준비 상태를 확인하세요")
				}
				if word(c, "type") == want {
					return nil
				}
			}
		}
		if err := s.pause(ctx, 2*time.Second); err != nil {
			return errors.New("준비 증거를 기다리다 중단됨. 이미지, 인증서, Secret 참조, 권한 및 readiness를 확인하세요")
		}
	}
}
