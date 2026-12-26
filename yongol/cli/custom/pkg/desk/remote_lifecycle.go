package desk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const remoteCosts = "EC2 t4g.nano·EBS·공인 IPv4·Route 53·CloudWatch 로그·WAF 등에는 월 유지비가 발생합니다. CloudFront 전송량과 요청, DNS 쿼리, 로그량 등에 따라 이용료가 달라집니다. https://calculator.aws/"
const residualCosts = "AWS 스택은 삭제하지 않습니다. 로컬로 전환하거나 설치가 중단되어도 바스티온·디스크·공인 IPv4·WAF·DNS·로그 비용이 계속 발생할 수 있습니다."
const accessKey = "tongmun.com/edge-state"

func (s *initSession) approveRemote(ctx context.Context, prompt string) error {
	ans, err := s.modeAnswer(ctx, prompt+" [y/N]")
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"y", "yes"}, strings.ToLower(ans)) {
		return errors.New("승인하지 않아 변경을 취소했습니다")
	}
	return nil
}

func (a *remoteSite) explain(out io.Writer) {
	action := func(st siteStack) string {
		if st.StackId == "" {
			return "신규 생성"
		}
		return "기존 재사용"
	}
	fmt.Fprintf(out, "\n고급 설치 · AWS 계정 ****%s · https://%s/\n", a.accountID[8:], a.domain)
	fmt.Fprintf(out, "재사용    Route 53 공개 호스팅 영역 %s · 도메인 구매와 호스팅 영역 생성 없음\n", a.zone)
	if a.cloud != "" {
		a.explainCloud(out, action(a.host))
	} else {
		fmt.Fprintf(out, "%s    %s · 서울 VPC·서브넷·인터넷 게이트웨이·라우팅·보안 그룹, EC2 t4g.nano·EBS·공인 IPv4, VPC Flow Logs와 CloudWatch 로그, 로그 기록 및 DNS 인증 전용 IAM 역할·프로필\n", action(a.host), a.stackName(hostRegion))
	}
	fmt.Fprintf(out, "%s    %s · CloudFront VPC 원본·배포·원본 요청 정책, ACM 인증서·DNS 검증과 서비스 A 별칭, WAF·IP 집합\n", action(a.edge), a.stackName(edgeRegion))
	fmt.Fprintf(out, "변경    SSH 접근은 %s/32, 원본 HTTPS는 CloudFront 관리 보안 그룹으로 제한합니다. 기존 터널을 중단한 뒤 비로그인 차단 상태를 검사합니다.\n", a.homeIP)
	fmt.Fprintln(out, "웹 허용 범위   ", a.web.description(), "· Google 로그인 및 2단계 인증 필수")
	fmt.Fprintln(out, "사전 조건    원격 설치 검증을 지원하는 통문·GateMan 이미지가 필요합니다. 구버전에서는 검증이 실패해도 이미 생성한 자원에 요금이 발생합니다.")
	fmt.Fprintln(out, "통문 로그인·GateMan mTLS·전용 SSH 연결을 설정합니다. WAF의 동적 차단 목록 동기화는 포함하지 않습니다.")
	fmt.Fprintln(out, "Let's Encrypt 약관 https://letsencrypt.org/repository/ · 원본 공개 인증서 발급과 자동 갱신에 Route 53 인증용 TXT 레코드를 일시 변경합니다. 도메인은 인증서 투명성 로그에 공개됩니다.")
	if a.cloud == "" {
		fmt.Fprintln(out, remoteCosts)
	}
	if a.certMan {
		fmt.Fprintln(out, "CertMan에 인증서 갱신·조회만 가능한 전용 SSH 키와 바스티온 접근을 설정합니다. 개인 키와 DNS 자격은 원본 밖으로 전달하지 않습니다.")
	}
	fmt.Fprintln(out, residualCosts)
}

func (a *remoteSite) approve(ctx context.Context, s *initSession) error {
	ip, err := s.modeAnswer(ctx, "SSH에 사용할 이 PC의 현재 공인 IPv4 한 개를 입력하세요. 웹 허용 범위와 별도로 적용합니다.")
	if err != nil {
		return err
	}
	if !relayPublicIP(ip) {
		return errors.New("공인 IPv4 한 개를 지정하세요. 사설 주소와 범위 지정은 허용하지 않습니다")
	}
	a.homeIP = ip
	a.explain(s.out)
	a.setupChoice = ""
	if a.web.scope != "" {
		if err = s.approveRemote(ctx, "약관 동의와 유료 자원·권한 변경 및 위 웹 접속 범위 적용을 승인하시겠습니까?"); err != nil {
			return err
		}
	} else if a.certMan && a.cloud == "" {
		answer, e := s.modeAnswer(ctx, "약관 동의 및 유료 자원·권한 변경 승인과 웹 허용 범위를 선택하세요. y는 관리자 IP만, 한국은 최초 로그인부터 한국 내 모든 IP에 로그인 화면을 허용합니다. 한국 외·국가 미확인은 차단하고 SSH는 지정 IP만 유지합니다. [y/한국/N]")
		if e != nil {
			return e
		}
		if answer == "한국" {
			a.setupChoice = answer
		} else if !slices.Contains([]string{"y", "yes"}, strings.ToLower(answer)) {
			return errors.New("승인하지 않아 변경을 취소했습니다")
		}
	} else if err = s.approveRemote(ctx, "위 약관에 동의하고 유료 자원과 권한 변경 및 관리자 전용 접속을 승인하시겠습니까?"); err != nil {
		return err
	}
	if a.cloud == "" {
		id, err := s.cluster(ctx)
		if err != nil || id != s.uid {
			return errors.New("계획을 확인한 클러스터와 현재 대상이 다릅니다")
		}
	}
	account, err := a.account(ctx, a.profile)
	if err != nil || account != a.accountID {
		return errors.New("승인한 AWS 계정이 변경되었습니다")
	}
	zone, err := a.publicZone(ctx, a.domain)
	if err != nil {
		return err
	}
	if zone != a.zone {
		return errors.New("승인한 Route 53 공개 호스팅 영역이 변경되었습니다")
	}
	a.approved = true
	return nil
}

func (s *initSession) remoteMode(ctx context.Context, c modeChoice, fresh bool) (retErr error) {
	a := s.remote
	if a == nil || c.domain != a.domain {
		return errors.New("AWS 사전 점검이 필요합니다")
	}
	if a.cloud == "" {
		a.certMan = s.certman != nil
		if err := a.inventory(ctx, s.uid); err != nil {
			return err
		}
		if err := a.approve(ctx, s); err != nil {
			return err
		}
	} else if !a.approved || s.cloudHost == nil {
		return errors.New("AWS 설치 대상 미확인")
	}
	if err := s.prepareGoogle(ctx, c); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 종료 신호나 중도 오류가 나면 기존 로컬 화면을 외부에 연결하지 않는다.
	// 통문 자체의 무인증 모드 활성화는 명시적인 local 전환에서만 수행한다.
	gateStarted := false
	defer func() {
		if retErr == nil {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		closeErr := s.closeExternal(cleanup, a, gateStarted)
		fmt.Fprintln(s.out, residualCosts)
		if closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("외부 차단을 완전히 확인하지 못했습니다. AWS와 터널 상태를 확인하세요. %w", closeErr))
		}
	}()
	if a.cloud == "" {
		if err := stopRelay(ctx, s.uid); err != nil {
			return err
		}
		if a.certMan {
			if err := s.certManKey(ctx, a); err != nil {
				return err
			}
		}
		if err := a.provision(ctx, s.uid); err != nil {
			return err
		}
	}
	if s.authenticate != nil {
		if err := s.authenticate(ctx); err != nil {
			return err
		}
	}
	// 새 파드가 시작되기 전에 이번 실행의 식별자와 최초 허용 시각을 정한다.
	var raw [32]byte
	rand.Read(raw[:])
	c.installation = hex.EncodeToString(raw[:])
	s.attempt = installAttempt{id: c.installation, start: s.now().UTC()}
	if err := s.switchGateway(ctx, c, fresh); err != nil {
		return err
	}
	if err := s.edgeMarker(ctx, c.domain, "Closed"); err != nil {
		return err
	}
	gateStarted = true
	if err := s.setRemoteGate(ctx, c.domain, true); err != nil {
		return err
	}
	if a.cloud != "" {
		if err := s.startCloudGate(ctx); err != nil {
			return err
		}
	} else if err := a.connect(ctx, s); err != nil {
		return err
	}
	if err := a.access(ctx, "Verify"); err != nil {
		return err
	}
	if err := s.confirmRemoteLogin(ctx, c); err != nil {
		return err
	}
	a.verified = true
	level := "Verify"
	if a.web.scope != "" {
		level = a.selectedLevel()
		if level == "" {
			return errors.New("웹 허용 범위 미확인")
		}
	} else if a.koreaSetup() {
		level = "Open"
	} else {
		decision, err := s.modeAnswer(ctx, "관리자 로그인과 FrontMan 화면·홈 API 확인 완료. 한국 내 다른 IP에서도 로그인할 수 있도록 열까요? Enter는 관리자 IP만 유지합니다. [y/N]")
		if err != nil {
			return err
		}
		if slices.Contains([]string{"y", "yes"}, strings.ToLower(decision)) {
			if id, e := s.cluster(ctx); e != nil || id != s.uid {
				return errors.New("외부 공개 전에 승인한 클러스터가 변경되었습니다")
			}
			a.publicApproved = true
			if err := a.access(ctx, "Open"); err != nil {
				return err
			}
			level = "Open"
		}
	}
	if err := s.edgeMarker(ctx, c.domain, level); err != nil {
		return err
	}
	fmt.Fprintf(s.out, "통문 고급 설치 완료 · %s\nhttps://%s/\n", accessText(level), c.domain)
	return nil
}

func accessText(level string) string {
	if code, ok := strings.CutPrefix(level, "Country-"); ok && webCountry(code) {
		return "국가 " + code + " 한정 · Google 로그인과 2FA 확인"
	}
	switch level {
	case "Self":
		return "설치 PC IP 한정 · Google 로그인과 2FA 확인"
	case "Worldwide":
		return "지역·IP 제한 없음 · Google 로그인과 2FA 확인"
	case "Verify":
		return "관리자 IP 한정 · Google 로그인과 2FA 확인"
	case "Open":
		return "한국 접속 허용 · Google 로그인과 2FA 확인"
	case "Closed":
		return "외부 차단"
	default:
		return "외부 접속 미검증"
	}
}

func (s *initSession) edgeMarker(ctx context.Context, domain, level string) error {
	dep, err := s.get(ctx, gatewayResource)
	if err != nil || word(child(dep, "metadata", "annotations"), domainKey) != domain {
		return errors.New("외부 접속 상태를 기록할 설치가 다릅니다")
	}
	ver := word(child(dep, "metadata"), "resourceVersion")
	if !initNames.MatchString(ver) {
		return errors.New("통문 버전을 확인하지 못했습니다")
	}
	patch := fmt.Sprintf(`[{"op":"test","path":"/metadata/resourceVersion","value":"%s"},{"op":"add","path":"/metadata/annotations/tongmun.com~1edge-state","value":"%s"}]`, ver, level)
	if _, err = s.call(ctx, nil, "patch", "deployment", "tongmun", "--namespace", "tongmun", "--type=json", "-p", patch, "-o", "name"); err != nil {
		return errors.New("외부 접속 상태 기록 실패")
	}
	return nil
}

// 바스티온과 웹 입구 중 한쪽이 끊겨도 나머지 차단 절차를 각각 시도한다.
func (s *initSession) closeExternal(ctx context.Context, a *remoteSite, gate bool) error {
	var relayErr error
	if a.cloud == "" {
		relayErr = stopRelay(ctx, s.uid)
	} else if gate {
		relayErr = s.cloudHost.stopGate(ctx)
	}
	var gateErr error
	if gate {
		gateErr = s.setRemoteGate(ctx, a.domain, false)
	}
	var edgeErr error
	st, err := a.readyStack(ctx, edgeRegion, true)
	if err != nil {
		edgeErr = err
	} else if st.StackId != "" {
		a.edge = st
		edgeErr = a.access(ctx, "Closed")
	} else if gate {
		edgeErr = errors.New("외부 배포 스택을 확인할 수 없습니다")
	}
	if err := errors.Join(relayErr, gateErr, edgeErr); err != nil {
		return err
	}
	if gate {
		return s.edgeMarker(ctx, a.domain, "Closed")
	}
	return nil
}

func (s *initSession) disconnect(ctx context.Context, domain string) error {
	if !wizardDomain(domain) {
		return errors.New("기존 원격 도메인을 확인할 수 없어 로컬 모드로 전환하지 않습니다")
	}
	check, profile, err := s.awsProfile(ctx)
	if err != nil {
		return err
	}
	account, err := check.account(ctx, profile)
	if err != nil {
		return err
	}
	a := &remoteSite{remoteInspection: check, domain: domain, profile: profile, accountID: account, owner: bootstrapID(s.uid, domain, account)}
	st, err := a.readyExternalStack(ctx)
	if err != nil {
		return err
	}
	a.zone = st.param("HostedZoneId")
	fmt.Fprintf(s.out, "%s · 터널·GateMan 외부 경로를 중단하고 WAF 기본 차단 및 CloudFront 비활성화를 확인합니다.\n%s\n", domain, residualCosts)
	if err = s.approveRemote(ctx, "외부 접속을 닫고 로컬 전용으로 전환하시겠습니까?"); err != nil {
		return err
	}
	if id, e := s.cluster(ctx); e != nil || id != s.uid {
		return errors.New("승인한 클러스터가 변경되었습니다")
	}
	a.approved = true
	return s.closeExternal(ctx, a, true)
}

func (a *remoteSite) readyExternalStack(ctx context.Context) (siteStack, error) {
	st, err := a.stack(ctx, edgeRegion)
	if err != nil {
		return st, err
	}
	if st.StackId == "" || st.param("Domain") != a.domain || !awsResourceID.MatchString(st.param("HostedZoneId")) {
		return st, errors.New("이 계정에서 관리하는 통문 원격 스택을 찾을 수 없습니다. 로컬 인증 생략을 보류합니다")
	}
	a.web, err = savedWeb(st)
	if err != nil {
		return st, err
	}
	return st, a.inspectTemplate(ctx, st, edgeRegion)
}
