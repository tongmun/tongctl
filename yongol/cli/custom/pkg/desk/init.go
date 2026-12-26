package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/mail"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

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
	return kubeCommand(path, prefix, nil), nil
}

func kubeCommand(path string, prefix, env []string) kubeRun {
	return func(ctx context.Context, data []byte, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, append(prefix, args...)...)
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stderr = io.Discard
		var diagnostic gateDiagnostic
		if isGatePatch(args) {
			cmd.Stderr = &diagnostic
			defer func() { clear(diagnostic.data) }()
		}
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
		err = cmd.Wait()
		if err != nil && isGatePatch(args) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if ex, ok := err.(*exec.ExitError); ok && ex.ExitCode() == 1 && !diagnostic.truncated {
				return nil, gateFailure(diagnostic.data)
			}
			return nil, errGateUnknown
		}
		return buf, err
	}
}

type initSession struct {
	selectedUID, selectedLabel string
	attempt                    installAttempt
	container                  *k3sContainer
	authenticate               func(context.Context) error
	admin, onlyTarget          string
	previousPort               int
	choice                     modeChoice
	remote                     *remoteSite
	cloudHost                  *cloudHost
	certman                    *installResource
	desk
	reader       *bufio.Scanner
	run          kubeRun
	current, uid string
	localServer  bool
}

func initialize(ctx context.Context, d desk, o options) error {
	var container *k3sContainer
	if _, ok := o["k3s-container"]; ok {
		if _, offline := o["bundle"]; offline {
			return errContainerTarget
		}
		var err error
		container, err = parseContainer(o.str("k3s-container"))
		if err != nil {
			return err
		}
	}
	if _, explicit := o["bundle"]; explicit {
		if o.str("bundle") == "" {
			return errors.New("--bundle에는 로컬 설치 묶음 경로를 지정하세요")
		}
		run, _ := localKube()
		return startInstall(ctx, d, o, run)
	}
	s := &initSession{desk: d, reader: bufio.NewScanner(d.in)}
	if o.str("email") == "" && !o.flag("json") && o.str("profile") == "" {
		c, err := s.chooseMode(ctx, "")
		if err != nil {
			return err
		}
		s.choice = c
		s.admin = c.admin
		if c.mode == "remote" {
			if err = s.remoteAWS(ctx, c.domain); err != nil {
				return err
			}
			if err = s.planWeb(ctx); err != nil {
				return err
			}
		}
	}
	if container != nil && s.choice.cloud != "" {
		return errContainerTarget
	}
	if s.choice.cloud != "" {
		return s.installCloud(ctx, o)
	}
	if o.flag("json") || o.str("profile") != "" {
		return errors.New("init은 대화형 승인이 필요합니다")
	}
	if err := s.discover(ctx, container); err != nil {
		return err
	}
	if s.run == nil {
		if err := s.prepareTarget(ctx, o); err != nil {
			return err
		}
	}
	catalog := newCatalog()
	catalog.certman = s.choice.requiresCertMan()
	if err := s.automatic(ctx, o, catalog, k3sAccess, localKube); err != nil {
		return err
	}
	if s.choice.mode == "" {
		return nil
	}
	return s.activate(ctx, s.choice, true)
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
func (s *initSession) confirmSetup(prompt string) error {
	for {
		answer, err := s.ask(prompt + " [Y/n]")
		if err != nil {
			return err
		}
		switch strings.ToLower(answer) {
		case "", "y", "yes":
		case "n", "no":
			return errors.New("설치를 취소했습니다")
		default:
			fmt.Fprintln(s.out, "계속하려면 Enter 또는 y, 취소하려면 n을 입력하세요.")
			continue
		}
		return nil
	}
}

func (s *initSession) proposeK3s(o options) error {
	retry := "tongctl init"
	for _, key := range []string{"email", "bundle"} {
		v := o.str(key)
		if v == "" || strings.IndexFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			continue
		}
		if strings.HasPrefix(v, "-") || strings.Trim(v, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./@+-") != "" {
			v = "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'"
		}
		if key == "email" {
			if !strings.HasPrefix(o.str(key), "-") {
				retry += " " + v
			}
			continue
		}
		sep := " "
		if strings.HasPrefix(o.str(key), "-") {
			sep = "="
		}
		retry += " --" + key + sep + v
	}
	guide := "아래 Google 계정을 통문의 최초 관리자로 등록합니다."
	if o.str("email") == "" {
		guide = `로컬 설치는 이메일 없이 시작합니다. 고급 설치는 AWS 구성을 선택한 뒤 Google 계정을 입력합니다.`
	}
	_, err := fmt.Fprintf(s.out, `[!] 사용할 Kubernetes 도구 또는 컨텍스트를 찾지 못했습니다.

기존 클러스터의 접속 설정과 권한을 먼저 확인하세요.
새 Linux 환경에서만 k3s 설치를 제안합니다. 기존 설정이 있으면 재설치하지 않습니다.

%s

%s

설치 대상이 하나면 자동으로 선택합니다. 관리자 설정 파일은 복사하지 않습니다.
--bundle을 지정하면 기존 kubectl 컨텍스트를 사용하므로 재실행 전에 접속 권한을 확인하세요.

공식 설치 안내  https://docs.k3s.io/quick-start
`, guide, retry)
	if err != nil {
		return err
	}
	return errors.New("자동 설치 없이 초기화를 중단했습니다")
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
func (s *initSession) readAdmin(o options) error {
	if s.admin != "" {
		return nil
	}
	var err error
	admin := o.str("email")
	if admin == "" {
		admin, err = s.ask("최초 관리자로 사용할 Google 계정의 이메일을 입력하세요.")
		if err != nil {
			return err
		}
	}
	addr, err := mail.ParseAddress(admin)
	if err != nil || addr.Address != admin || len(admin) > 254 || strings.ContainsAny(admin, " ,;\r\n\t\\\"") {
		return errors.New("최초 관리자로 사용할 Google 계정의 이메일 한 개를 확인하세요.")
	}
	s.admin = strings.ToLower(admin)
	return nil
}
func startInstall(ctx context.Context, d desk, o options, run kubeRun) error {
	if o.flag("json") || o.str("profile") != "" {
		return errors.New("init은 현재 kubectl 컨텍스트와 대화형 승인만 사용합니다. --json 및 --profile을 빼세요")
	}
	s := &initSession{desk: d, reader: bufio.NewScanner(d.in), run: run}
	return s.prepareInstall(ctx, o, nil)
}

func (s *initSession) prepareInstall(ctx context.Context, o options, source installSource) error {
	run := s.run
	if run == nil {
		return s.proposeK3s(o)
	}
	if err := s.readAdmin(o); err != nil {
		return err
	}
	admin := s.admin
	var bundle *initBundle
	var archives []imageAsset
	var files []string
	var err error
	if _, local := o["bundle"]; local {
		bundle, err = readBundle(o.str("bundle"))
	} else {
		fmt.Fprintln(s.out, "GitHub에서 필수 구성요소의 서명과 호환 버전을 확인합니다.")
		bundle, archives, err = source.resolve(ctx)
	}
	if err != nil {
		return err
	}
	plan, err := initPlan(bundle, admin)
	if err != nil {
		return err
	}
	if s.choice.requiresCertMan() != bundle.hasCertMan() {
		return errors.New("고급 3은 서명된 CertMan 묶음이 필수입니다")
	}
	if bundle.hasCertMan() {
		plan, err = s.stageCertMan(plan)
		if err != nil {
			return err
		}
	}
	managed, err := managedInputs(plan, s.choice.mode == "local")
	if err != nil {
		return err
	}
	if s.choice.mode == "local" {
		err = localWebPlan(plan, bundle)
	} else if s.choice.mode == "remote" {
		err = initialRegistry(plan, bundle)
	}
	if err != nil {
		return err
	}
	if len(archives) > 0 && (s.localServer || s.cloudHost != nil || s.container != nil) {
		fmt.Fprintln(s.out, "공식 이미지 다운로드 및 무결성 검사 중…")
		files, err = fetchImages(ctx, archives)
		if err != nil {
			return err
		}
	}
	if s.authenticate != nil {
		fmt.Fprintln(s.out, "설치 묶음 검증 완료. 로컬 k3s에 접근하려면 관리자 권한이 필요합니다.")
		if err := s.authenticate(ctx); err != nil {
			return err
		}
	}
	raw, err := run(ctx, nil, "config", "current-context")
	if s.localServer && (err != nil || len(bytes.TrimSpace(raw)) == 0) {
		return errors.New(k3sConfig + "에서 로컬 k3s 컨텍스트를 확인하지 못했습니다. 다른 설정으로 전환하지 않습니다")
	}
	if err != nil {
		if names, e := run(ctx, nil, "config", "get-contexts", "-o", "name"); e == nil && len(bytes.TrimSpace(names)) == 0 {
			return s.proposeK3s(o)
		}
		return errors.New("현재 컨텍스트를 확인하지 못했습니다. 기존 kubectl 또는 k3s 설정과 권한을 확인하세요. 새 설치는 중단합니다")
	}
	s.current = strings.TrimSpace(string(raw))
	if s.current == "" {
		return s.proposeK3s(o)
	}
	if len(s.current) > 256 || strings.ContainsAny(s.current, "\r\n\x00") {
		return errors.New("잘못된 kubectl 컨텍스트 이름")
	}
	s.uid, err = s.cluster(ctx)
	if err != nil {
		return err
	}
	if s.selectedUID != "" && s.uid != s.selectedUID {
		return errors.New("선택한 클러스터가 변경되었습니다")
	}
	if s.container != nil {
		if len(files) == 0 || s.container.validate(ctx, s.uid) != nil {
			return errContainerTarget
		}
	}
	if s.choice.mode == "remote" && managed {
		if resumed, e := s.resumeRemote(ctx, bundle.Digest); e != nil || resumed {
			// 관리형 워커 교체 시 검증된 이미지가 새 노드의 containerd에 아직 없을 수 있다.
			if resumed && e == nil && s.cloudHost != nil && len(s.cloudHost.workers) > 0 {
				if len(files) == 0 {
					return errImageLayout
				}
				if err := s.approveRemote(ctx, "두 EKS 워커에 서명 이미지를 다시 가져오시겠습니까?"); err != nil {
					return err
				}
				return s.cloudHost.importImages(ctx, files)
			}
			return e
		}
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
	if !managed {
		if err = s.roleInputs(ctx, admin); err != nil {
			return err
		}
	}
	plan, err = s.trustEgress(ctx, plan)
	if err != nil {
		return err
	}
	var out strings.Builder
	if o.flag("verbose") {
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
		fmt.Fprintln(&out, "Gmail과 Google Workspace 계정을 사용할 수 있습니다. 계정 소유는 Google 로그인에서 확인합니다.")
		if managed {
			fmt.Fprintln(&out, "새 설치에서는 PostgreSQL 역할·TLS·CA·불변 Secret을 생성합니다. Google 로그인·실감사·외부 공개는 별도입니다.")
		}
		fmt.Fprintln(&out, "RoleMan 빈 DB 최초 관리자만 route/front RootPage·FrontPage·FrontSlashPage·Home, route/roleman ManagePage·ReadState·SaveState, route/trman Catalog 허용. Change 제외.")
		fmt.Fprintln(&out, "최초 승인만, 파일 권한 없음. front spiffe://tongmun.com/ns/frontman/sa/frontman 구독 decision.requested 90일")
		fmt.Fprintln(&out, "auditman spiffe://tongmun.com/ns/auditman/sa/auditman 발행 audit.incident 구독 audit.observed 90일")
		fmt.Fprintln(&out, "verify-bootstrap spiffe://tongmun.com/ns/tongmun/sa/verify-bootstrap 발행 audit.observed 구독 audit.incident 1시간")
		fmt.Fprintln(&out, "누락 자원만 생성하고 기존 명세가 다르면 중단합니다. 현재 실행 검증용 Job은 매번 새로 만듭니다.")
	}
	var serverVersion string
	for _, part := range bundle.Parts {
		if part.Name == "tongmun" {
			serverVersion = part.Version
			break
		}
	}
	target := "현재 컨텍스트"
	if s.localServer {
		target = "로컬 k3s"
	}
	if s.selectedLabel != "" {
		target = s.selectedLabel
	}
	fmt.Fprintf(&out, "\n통문 v%s 비공개 설치\n", serverVersion)
	fmt.Fprintf(&out, "설치 대상    %s %q (%s)\n", target, s.current, v)
	if s.choice.mode == "local" {
		fmt.Fprintf(&out, "로컬 접속    http://localhost:%d/ (로그인 생략)\n", s.choice.port)
		fmt.Fprintln(&out, "로컬 권한    최초 관리자는 TRMan·MsgMan·GateMan·AuditMan 현황판을 볼 수 있습니다. 웹에서 명령 실행과 설치·변경은 허용하지 않습니다.")
	} else {
		fmt.Fprintf(&out, "최초 관리자  %s\n", admin)
		if s.choice.mode == "remote" {
			fmt.Fprintf(&out, "고급 접속    https://%s/ (Google 로그인·2단계 인증)\n", s.choice.domain)
			if s.remote != nil {
				fmt.Fprintln(&out, "웹 허용 범위   ", s.remote.web.description())
			}
			if s.cloudHost == nil {
				fmt.Fprintln(&out, "내부 설치 후 AWS 구성과 월 비용 발생을 별도로 확인합니다. Google OAuth 웹 클라이언트 JSON을 준비하세요.")
			}
		}
	}
	fmt.Fprintf(&out, "설치 구성    %s\n", strings.Join(withCertMan(initComponents, s.certman != nil), ", "))
	if s.certman != nil {
		fmt.Fprintln(&out, "고급 3 전용    CertMan의 certman.status 발행과 원본 전용 SSH 갱신·실제 TLS 확인을 설치합니다. 원본이 준비된 뒤 CertMan을 시작합니다.")
	}
	if _, local := o["bundle"]; local {
		fmt.Fprintf(&out, "로컬 묶음    구성 파일 검증 완료. 승인 전에 배포자의 SHA256과 대조하세요.\n%s\n", bundle.Digest)
	} else {
		fmt.Fprintln(&out, "검증 결과    공식 릴리스 서명과 호환성 확인 완료")
	}
	if s.container != nil && !s.container.self {
		fmt.Fprintf(&out, "이미지 대상   로컬 Docker %s (UID %s) · 단일 k3s\n", s.container.name, s.container.user)
	}
	if len(files) > 0 {
		fmt.Fprintf(&out, "이미지       검증한 묶음 %d개를 승인 후 가져옵니다.\n", len(files))
	} else if len(archives) > 0 {
		fmt.Fprintln(&out, "각 노드에 이미지를 미리 준비하세요. 이미지 목록은 --verbose로 확인하세요.")
	}
	if s.choice.mode == "" {
		fmt.Fprintln(&out, "기존 자원은 유지합니다. Google 로그인 설정과 외부 공개는 별도입니다.")
	}
	if !o.flag("verbose") {
		fmt.Fprintln(&out, "상세 설치 계획은 --verbose로 확인할 수 있습니다.")
	}
	if _, err = io.WriteString(s.out, out.String()); err != nil {
		return err
	}
	if err := s.confirmSetup("설치를 진행하시겠습니까?"); err != nil {
		return err
	}
	uid, err := s.cluster(ctx)
	if err != nil {
		return err
	}
	if uid != s.uid {
		return errors.New("설치 대상 클러스터가 변경되어 중단했습니다")
	}
	fmt.Fprintln(s.out, "[1/5] 설치 환경 준비 중...")
	if len(files) > 0 {
		importer := importImages
		if s.container != nil {
			if err = s.container.validate(ctx, s.uid); err != nil {
				return err
			}
			importer = func(ctx context.Context, files []string) error {
				return importVerified(ctx, files, s.container.command)
			}
		}
		if s.cloudHost != nil {
			importer = s.cloudHost.importImages
		}
		if err = importer(ctx, files); err != nil {
			return err
		}
	}
	if managed {
		return s.install(ctx, plan, admin, bootstrapID(s.uid, admin, bundle.Digest), o.flag("verbose"))
	}
	if err = s.roleInputs(ctx, admin); err != nil {
		return err
	}
	return s.install(ctx, plan, admin, "", o.flag("verbose"))
}
func (s *initSession) install(ctx context.Context, plan []installResource, admin, bootstrap string, verbose bool) error {
	var ready int
	var trusted, registered, verified bool
	var provisioned, pinned bool
	// 설치 계획은 phase 순으로 정렬된다. 같은 단계의 자원이 여러 개여도 한 번만 알린다.
	stages := []struct {
		phase   int
		message string
	}{
		{1, "[2/5] 데이터베이스 구성 중..."},
		{8, "[3/5] 인증 체계 구성 중..."},
		{12, "[4/5] 필수 토문 설치 중..."},
		{13, "[5/5] 서비스 정상 작동 확인 중..."},
	}
	for _, r := range plan {
		for len(stages) > 0 && r.phase >= stages[0].phase {
			fmt.Fprintln(s.out, stages[0].message)
			stages = stages[1:]
		}
		if bootstrap != "" && !provisioned && r.phase > 0 {
			if err := s.provision(ctx, admin, bootstrap); err != nil {
				return err
			}
			provisioned = true
		}
		if bootstrap != "" && !pinned && r.phase > 9 {
			if err := s.pinGateway(ctx, bootstrap); err != nil {
				return err
			}
			pinned = true
		}
		if r.kind == "Deployment" && r.part == "roleman" {
			if err := s.roleInputs(ctx, admin); err != nil {
				return err
			}
		}
		if err := s.ensure(ctx, r); err != nil {
			if r.kind == "Job" {
				return fmt.Errorf("%s 미완료: %w\n%s", r.label(), err, s.jobChecks(r))
			}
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
		if verbose {
			fmt.Fprintln(s.out, "확인", r.label())
		}
	}
	// 검증 Job을 기다리는 동안 상태가 바뀐 서비스는 완료로 보지 않는다.
	for _, r := range plan {
		if r.kind != "Deployment" && r.kind != "StatefulSet" {
			continue
		}
		current, err := s.get(ctx, r)
		if err != nil || !r.matches(current) || child(current, "metadata")["deletionTimestamp"] != nil || !workloadReady(current) {
			return fmt.Errorf("%s 최종 준비 재확인 실패", r.label())
		}
	}
	facts := tm.NewContext()
	facts.Set("init", obj{"ready": ready == len(initComponents[3:]), "trusted": trusted, "registered": registered, "verified": verified})
	score, _ := policy.CheckingInstallComplete(facts, nil)
	if score <= 0 {
		return errors.New("필수 7개 준비·신뢰·등록·실제 통신·방어·감사 검증 미완료")
	}
	if s.choice.mode != "" {
		return nil
	}
	if bootstrap != "" {
		_, err := fmt.Fprintln(s.out, "비공개 필수 구성 설치와 사전 준비 확인을 마쳤습니다. Google 로그인·실사용 감사·외부 공개는 완료되지 않았습니다.")
		return err
	}
	_, err := fmt.Fprintln(s.out, "비공개 필수 구성 설치와 검증을 마쳤습니다. 관리자 로그인과 외부 공개는 별도 절차입니다.")
	return err
}

// API 서버는 NetworkPolicy의 빈 규칙 목록을 생략한다. policyTypes로
// 명시한 방향만 복원하고, 실제 규칙이나 다른 자원의 필드는 그대로 비교한다.
func (r installResource) matches(got obj) bool {
	if r.kind == "NetworkPolicy" && child(got, "spec") != nil {
		got = maps.Clone(got)
		spec := maps.Clone(child(got, "spec"))
		got["spec"] = spec
		for _, direction := range []string{"Ingress", "Egress"} {
			key := strings.ToLower(direction)
			_, present := spec[key]
			if !present && slices.Contains(array(child(r.data, "spec"), "policyTypes"), any(direction)) {
				spec[key] = []any{}
			}
		}
	}
	return includes(got, r.data)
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
		if !r.matches(got) || child(got, "metadata")["deletionTimestamp"] != nil {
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

// 상태 메시지나 임의의 reason은 비밀을 포함할 수 있어 알려진 분류만 설명한다.
func jobFailure(r installResource, st obj) error {
	for _, condition := range array(st, "conditions") {
		c := object(condition)
		kind := word(c, "type")
		if word(c, "status") != "True" || kind != "Failed" && kind != "FailureTarget" {
			continue
		}
		reason := "Kubernetes가 작업 실패를 판정했습니다"
		switch word(c, "reason") {
		case "BackoffLimitExceeded":
			reason = "파드 재시도 한도를 초과했습니다 (BackoffLimitExceeded)"
		case "DeadlineExceeded":
			reason = "작업 실행 제한 시간을 넘겼습니다 (DeadlineExceeded)"
		case "PodFailurePolicy":
			reason = "파드 실패 정책에 따라 중단되었습니다 (PodFailurePolicy)"
		}
		if r.phase == 13 {
			return fmt.Errorf("%s. 원인을 해결한 뒤 같은 묶음과 관리자로 tongctl init을 다시 실행하면 새 검증 Job을 만듭니다. 만료된 검증 권한은 자동 연장되지 않습니다", reason)
		}
		return fmt.Errorf("%s. 실패한 초기화 Job이 남아 있어 같은 묶음으로 tongctl init을 다시 실행해도 이 Job은 다시 실행되지 않습니다. 기존 신뢰 자료와 데이터를 보존하고 운영자와 복구 계획을 확인하세요", reason)
	}
	return nil
}

// 승인한 컨텍스트의 Job과 파드 상태만 표시한다. 로그·환경변수·Secret은 출력하지 않는다.
func (s *initSession) jobChecks(r installResource) string {
	cmd := "kubectl"
	if s.container != nil {
		cmd = k3sBinary + " kubectl --kubeconfig='" + strings.ReplaceAll(s.container.config, "'", "'\\''") + "'"
		if !s.container.self {
			cmd = "docker --host unix:///var/run/docker.sock exec --user " + s.container.user + " " + s.container.id + " " + cmd
		}
	} else if s.localServer {
		cmd = k3sBinary + " kubectl --kubeconfig=" + k3sConfig
		if s.authenticate != nil {
			cmd = "sudo " + cmd
		}
	} else if _, err := exec.LookPath("kubectl"); err != nil {
		cmd = "k3s kubectl"
	}
	if strings.IndexFunc(s.current, func(c rune) bool { return !unicode.IsPrint(c) }) >= 0 {
		return "설치 대상 컨텍스트 이름을 확인한 뒤 해당 Job과 파드의 상태를 확인하세요."
	}
	cmd += " --context='" + strings.ReplaceAll(s.current, "'", `'"'"'`) + "' -n " + r.ns
	return fmt.Sprintf("Job과 파드 상태 확인\n%s get job %s\n%s get pods -l job-name=%s -o 'custom-columns=NAME:.metadata.name,PHASE:.status.phase,EXIT:.status.containerStatuses[*].state.terminated.exitCode'", cmd, r.name, cmd, r.name)
}

func (s *initSession) wait(parent context.Context, r installResource) error {
	timeout := 3 * time.Minute
	if r.part == "certman" && r.kind == "Deployment" {
		timeout = 7 * time.Minute
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	for {
		got, err := s.get(ctx, r)
		if err != nil {
			return err
		}
		if got == nil || !r.matches(got) || child(got, "metadata")["deletionTimestamp"] != nil {
			return errors.New("자원 또는 승인된 명세가 준비 도중 변경됨")
		}
		if err := r.checkCurrent(got); err != nil {
			return err
		}
		st := child(got, "status")
		if r.kind == "Job" {
			if err := jobFailure(r, st); err != nil {
				return err
			}
		}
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
					return errors.New("자원의 준비 상태가 실패로 표시되었습니다")
				}
				if word(c, "type") == want {
					return nil
				}
			}
		}
		if err := s.pause(ctx, 2*time.Second); err != nil {
			if r.kind == "Job" {
				return errors.New("Job 완료 대기가 중단되어 성공 여부를 확인하지 못했습니다. 상태를 먼저 확인하세요")
			}
			return errors.New("준비 증거를 기다리다 중단됨. 이미지, 인증서, Secret 참조, 권한 및 readiness를 확인하세요")
		}
	}
}

// 원격 전환 이후 Deployment는 최초 비공개 설치 명세와 다르다.
// 같은 설치라면 비공개 초기화 Job을 반복하지 않고 AWS와 로그인 검증부터 재개한다.
func (s *initSession) resumeRemote(ctx context.Context, digest string) (bool, error) {
	dep, err := s.get(ctx, gatewayResource)
	if err != nil {
		return false, err
	}
	ann := child(dep, "metadata", "annotations")
	if word(ann, modeKey) == "" {
		return false, nil
	}
	owner, e := s.inputExists(ctx, inputResource("ConfigMap/roleman/roleman-access"), bootstrapID(s.uid, s.admin, digest))
	if e != nil {
		return false, e
	}
	login, e := s.inputExists(ctx, inputResource("tongmun/"+googleSecret), bootstrapID(s.uid, s.admin, s.choice.domain))
	if e != nil {
		return false, e
	}
	facts := tm.NewContext()
	facts.Set("remote", obj{"domain": word(ann, modeKey) == "remote" && word(ann, domainKey) == s.choice.domain, "owner": owner, "login": login})
	score, _ := policy.CheckingResumeRemote(facts, nil)
	if score <= 0 {
		return false, errors.New("기존 운영 모드·도메인·관리자·설치 묶음이 일치하지 않습니다. 기존 설치는 tongctl mode로 확인하세요")
	}
	fmt.Fprintln(s.out, "기존 원격 설치를 확인했습니다. 초기화 작업을 반복하지 않고 AWS 연결과 관리자 인증을 다시 검증합니다.")
	return true, nil
}
