package desk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

// 기존 키를 다시 만들면 이미 등록한 인증 앱을 사용할 수 없으므로,
// 자원 상태를 확인하지 못한 경우에도 새 키를 만들지 않는다.
func (s *initSession) googleInput(ctx context.Context, c modeChoice) (map[string][]byte, error) {
	const state = "go-template={{.immutable}}:{{if .metadata.deletionTimestamp}}deleting{{else}}live{{end}}"
	existing, err := s.call(ctx, nil, "get", "secret", "tongmun-mode-google", "--namespace", "tongmun", "--ignore-not-found", "-o", state)
	if err != nil {
		return nil, errors.New("Google 로그인 설정 조회에 실패했습니다. 기존 인증 키를 보존합니다")
	}
	switch string(existing) {
	case "true:live":
		return nil, nil
	case "":
	default:
		return nil, errors.New("기존 Google 로그인 설정의 불변 여부와 삭제 상태를 확인하세요")
	}
	// 구형 설치는 같은 Secret에 초기 설정만 들어 있거나 실제 로그인 키도 들어 있다.
	const legacy = "go-template={{if or (index .data \"TONGMUN_MFA_KEY\") (index .data \"TONGMUN_JWT_SECRET\") (index .data \"TONGMUN_OIDC_CLIENT_SECRET\")}}configured{{else}}bootstrap{{end}}"
	old, err := s.call(ctx, nil, "get", "secret", "tongmun-login", "--namespace", "tongmun", "--ignore-not-found", "-o", legacy)
	if err != nil || (len(old) != 0 && string(old) != "bootstrap") {
		return nil, errors.New("기존 통문 로그인 키 보존을 위해 중단했습니다. tongmun-login 설정을 확인하세요")
	}
	redirect := "https://" + c.domain + "/v1/login"
	path, err := s.modeAnswer(ctx, "내려받은 Google OAuth 클라이언트 JSON 파일의 경로를 입력하세요.\n비밀번호나 파일 내용은 입력하지 마세요. 취소 [q]")
	if err != nil {
		return nil, err
	}
	path = strings.Trim(path, "\"'")
	if !strings.EqualFold(filepath.Ext(path), ".json") {
		return nil, errors.New("Google 웹 클라이언트의 .json 파일을 지정하세요")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, errors.New("Google 클라이언트 JSON의 폴더를 열 수 없습니다")
	}
	defer root.Close()
	data, err := bundleFile(root, filepath.Base(path), 256<<10)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	if !wizardDomain(c.domain) {
		return nil, errors.New("Google 로그인 도메인 오류")
	}
	return googleCredentialsConfirm(data, c.admin, redirect, func() (string, error) {
		return s.modeAnswer(ctx, "JSON에 리디렉션 목록이 없습니다. Google 콘솔에 등록한 콜백이 다음 주소와 일치할 때만 주소 전체를 입력하세요. 취소 [q]\n"+redirect)
	})
}

var googleWebID = regexp.MustCompile("^[a-zA-Z0-9_-]+[.]apps[.]googleusercontent[.]com$")

func googleCredentials(data []byte, admin, redirect string) (map[string][]byte, error) {
	return googleCredentialsConfirm(data, admin, redirect, nil)
}
func googleCredentialsConfirm(data []byte, admin, redirect string, confirm func() (string, error)) (map[string][]byte, error) {
	v, err := bundleJSON(data)
	obj, _ := v.(map[string]any)
	web, _ := obj["web"].(map[string]any)
	if err != nil || len(obj) != 1 || web == nil {
		return nil, errors.New("Google 웹 애플리케이션용 OAuth 클라이언트 JSON을 확인하세요")
	}
	id, _ := web["client_id"].(string)
	secret, _ := web["client_secret"].(string)
	if len(id) > 512 || !googleWebID.MatchString(id) || len(secret) == 0 || len(secret) > 4096 ||
		strings.IndexFunc(secret, func(r rune) bool { return r < 33 || r > 126 }) != -1 {
		return nil, errors.New("Google 클라이언트 ID 또는 보안 비밀번호 형식을 확인하세요")
	}
	uris, _ := web["redirect_uris"].([]any)
	_, present := web["redirect_uris"]
	if !present && confirm != nil {
		answer, e := confirm()
		if e != nil {
			return nil, e
		}
		domain := strings.TrimSuffix(strings.TrimPrefix(redirect, "https://"), "/v1/login")
		facts := tm.NewContext()
		facts.Set("callback", map[string]any{"confirmed": answer == redirect && wizardDomain(domain) && redirect == "https://"+domain+"/v1/login", "present": present})
		score, _ := policy.CheckingConfirmCallback(facts, nil)
		if score <= 0 {
			return nil, errors.New("등록한 HTTPS 콜백 주소와 설치 주소가 일치하지 않습니다")
		}
	} else if !slices.Contains(uris, any(redirect)) {
		return nil, errors.New("Google 콘솔에 " + redirect + " 주소를 정확히 등록하고 JSON을 다시 내려받으세요")
	}
	// OAuth 제공자의 주소는 파일에서 읽지 않는다. 통문의 Google issuer를 사용한다.
	values := map[string][]byte{
		"TONGMUN_OIDC_CLIENT_ID":      []byte(id),
		"TONGMUN_OIDC_CLIENT_SECRET":  []byte(secret),
		"TONGMUN_OIDC_REDIRECT_URL":   []byte(redirect),
		"TONGMUN_OIDC_ALLOWED_EMAILS": []byte(admin),
	}
	for _, name := range []string{"TONGMUN_JWT_SECRET", "TONGMUN_MFA_KEY"} {
		var key [32]byte
		rand.Read(key[:])
		values[name] = hex.AppendEncode(nil, key[:])
		clear(key[:])
	}
	return values, nil
}
