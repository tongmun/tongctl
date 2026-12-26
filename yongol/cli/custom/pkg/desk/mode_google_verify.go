package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

type installAttempt struct {
	id, uid string
	start   time.Time
}

const webLoginPath = "/api/tongmun/login"

var errRemotePending = errors.New("관리자 전용 HTTPS 연결을 확인할 수 없습니다")

func (s *initSession) confirmRemoteLogin(ctx context.Context, c modeChoice) error {
	if c.mode != "remote" || !wizardDomain(c.domain) || c.admin == "" || c.admin == wizardLocalAdmin {
		return errors.New("고급 설치의 관리자와 도메인을 확인하세요")
	}
	cl, err := newClient("https://"+c.domain, "", "")
	if err != nil {
		return err
	}
	defer cl.http.CloseIdleConnections()
	cl.http.Timeout = 15 * time.Second
	open := openLoginBrowser
	var extend func() error
	if a := s.remote; a != nil && (a.setupChoice == "한국" || a.web.scope != "" && a.web.scope != webSelf) {
		open = func(context.Context, string) bool { return false }
		extend = func() error {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			if id, e := s.cluster(ctx); e != nil || id != s.uid {
				return errors.New("웹 접속 승인 후 클러스터가 변경되었습니다")
			}
			a.anonymousChecked = true
			if !a.koreaSetup() && !a.permitSelectedWeb() {
				return errors.New("최초 웹 로그인 허용 조건을 확인하세요")
			}
			a.publicApproved = true
			if err := a.access(ctx, "Open"); err != nil {
				return err
			}
			return checkAnonymousWeb(ctx, cl)
		}
	}
	if err := s.verifyBrowserScope(ctx, cl, open, extend); err != nil {
		return err
	}
	if err := s.confirmDeployment(ctx, c); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "관리자 Google 로그인, 2단계 인증과 FrontMan 홈 화면·API 응답을 확인했습니다.")
	return nil
}

func (s *initSession) confirmDeployment(ctx context.Context, c modeChoice) error {
	if id, e := s.cluster(ctx); e != nil || id != s.uid {
		return errGatePlan
	}
	dep, err := s.get(ctx, gatewayResource)
	if err != nil || !workloadReady(dep) || word(child(dep, "metadata"), "uid") != s.attempt.uid || c.installation != s.attempt.id {
		return errGatePlan
	}
	if p, e := modePatch(dep, c, s.admin); e != nil || len(p) > 0 {
		return errGatePlan
	}
	gate, err := s.get(ctx, gateDeployment)
	if err != nil || !workloadReady(gate) {
		return errGatePlan
	}
	if p, e := gatePatch(gate, c.domain, true); e != nil || len(p) > 0 {
		return errGatePlan
	}
	return s.checkRemoteAuth(ctx, c.domain)
}

func (s *initSession) verifyBrowserScope(ctx context.Context, cl *client, open func(context.Context, string) bool, extend func() error) error {
	// 배포 직후의 DNS 전파·원본 준비 지연만 재시도한다. 인증 없는 성공은 즉시 거절한다.
	for delay, attempt := time.Second, 0; ; delay, attempt = min(15*time.Second, delay*2), attempt+1 {
		err := checkAnonymousWeb(ctx, cl)
		if err == nil {
			break
		}
		if !errors.Is(err, errRemotePending) || attempt >= 21 || s.pause(ctx, delay) != nil {
			return err
		}
	}
	if extend != nil {
		if err := extend(); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	a := s.attempt
	if !bundleSum.MatchString(a.id) || a.uid == "" || a.start.IsZero() {
		return errors.New("이번 설치의 통문 배포를 확인하지 못했습니다")
	}
	deadline := s.now().Add(10 * time.Minute)
	address := cl.base.String() + "/"
	if !open(ctx, address) {
		fmt.Fprintln(s.out, "브라우저에서 다음 주소를 여세요.", address)
	}
	fmt.Fprintln(s.out, "최초 관리자 Google 계정으로 로그인하고 인증 앱의 2단계 인증을 완료하세요. FrontMan 홈 응답을 최대 10분간 기다립니다.")
	for ctx.Err() == nil && s.now().Before(deadline) {
		logs, err := s.call(ctx, nil, "logs", "deployment/tongmun", "--namespace=tongmun", "--container=tongmun", "--since-time="+a.start.Format(time.RFC3339Nano), "--tail=-1", "--limit-bytes=1048576")
		if err != nil {
			return errors.New("통문 설치 확인 기록 조회 실패. 관리자 화면과 로그 조회 권한을 확인하세요. 일반 공개를 보류합니다")
		}
		if a.ready(logs, s.now()) {
			if err := checkAnonymousWeb(ctx, cl); err != nil {
				return err
			}

			return nil
		}
		if s.pause(ctx, 3*time.Second) != nil {
			break
		}
	}
	return errors.New("관리자 로그인과 FrontMan 홈 응답을 확인하지 못했습니다. 일반 공개를 보류합니다")
}

// 통문은 지정 관리자가 Google과 2단계 인증을 마친 같은 세션으로
// FrontMan 루트와 홈 API를 모두 열었을 때만 이 이벤트를 남긴다.
func (a installAttempt) ready(logs []byte, now time.Time) bool {
	for line := range bytes.Lines(logs) {
		if !bytes.Contains(line, []byte("tongmun.install.ready")) {
			continue
		}
		var event struct {
			Time                     time.Time
			Msg, Installation, Level string
		}
		if json.Unmarshal(line, &event) != nil || event.Level != "INFO" || event.Msg != "tongmun.install.ready" {
			continue
		}
		facts := tm.NewContext()
		facts.Set("completion", obj{"same": event.Installation == a.id && bundleSum.MatchString(a.id), "current": !a.start.IsZero() && !event.Time.Before(a.start) && !event.Time.After(now)})
		if score, _ := policy.CheckingConfirmInstallation(facts, nil); score > 0 {
			return true
		}
	}
	return false
}

// 인증 전에는 홈페이지와 API가 닫혀 있고 로그인 화면만 열려 있어야 한다.
// WAF나 원본 연결 오류가 반환한 거절 페이지는 로그인 성공의 근거가 아니다.
func checkAnonymousWeb(ctx context.Context, cl *client) error {
	for _, path := range []string{"/", "/api/front/home", webLoginPath} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cl.base.String()+path, nil)
		if err != nil {
			return errors.New("관리자 확인용 주소를 만들지 못했습니다")
		}
		req.Header.Set("Cache-Control", "no-cache")
		resp, err := cl.http.Do(req)
		if err != nil {
			return errRemotePending
		}
		valid := anonymousResponse(resp, path, cl.base.String())
		resp.Body.Close()
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusForbidden {
			return errRemotePending
		}
		if !valid {
			return errors.New("로그인 전 통문의 접근 제한 또는 로그인 화면 확인 실패 (" + path + "). 일반 공개를 중단합니다")
		}
	}
	return nil
}

func anonymousResponse(resp *http.Response, path, site string) bool {
	switch path {
	case "/":
		loc := resp.Header.Values("Location")
		return resp.StatusCode == http.StatusSeeOther && len(loc) == 1 && (loc[0] == webLoginPath || loc[0] == site+webLoginPath)
	case "/api/front/home":
		return resp.StatusCode == http.StatusUnauthorized
	case webLoginPath:
		kind, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if resp.StatusCode != http.StatusOK || err != nil || kind != "text/html" {
			return false
		}
		// 로그인 화면은 로고와 QR 구현을 내장한다.
		const limit = 4 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		return err == nil && len(data) <= limit && bytes.Contains(data, []byte("id=\"web-login\"")) &&
			bytes.Contains(data, []byte("/v1/login/start"))
	}
	return false
}

// 주소를 명령 문자열에 합치지 않고 운영체제의 URL 처리기에 한 인자로 넘긴다.
func openLoginBrowser(ctx context.Context, address string) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch {
	case runtime.GOOS == "windows":
		cmd = exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", address)
	case runtime.GOOS == "linux" && (os.Getenv("WSL_DISTRO_NAME") != "" || os.Getenv("WSL_INTEROP") != ""):
		cmd = exec.CommandContext(ctx, "/mnt/c/Windows/System32/rundll32.exe", "url.dll,FileProtocolHandler", address)
	case runtime.GOOS == "darwin":
		cmd = exec.CommandContext(ctx, "/usr/bin/open", address)
	case runtime.GOOS == "linux" && (os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""):
		cmd = exec.CommandContext(ctx, "xdg-open", address)
	default:
		return false
	}
	return cmd.Run() == nil
}
