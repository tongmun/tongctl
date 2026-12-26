package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleWebJSON = "{\"web\":{\"client_id\":\"123-example.apps.googleusercontent.com\",\"client_secret\":\"synthetic-only\",\"redirect_uris\":[\"https://site.example.org/v1/login\"]}}"

func TestModeGoogleInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "web client.json")
	if err := os.WriteFile(path, []byte(sampleWebJSON), 0600); err != nil {
		t.Fatal(err)
	}
	const admin = "admin@example.org"
	const redirect = "https://site.example.org/v1/login"
	var out bytes.Buffer
	s := initSession{reader: bufio.NewScanner(strings.NewReader("\"" + path + "\"\n")), desk: desk{out: &out}}
	s.run = func(_ context.Context, data []byte, args ...string) ([]byte, error) {
		if len(data) != 0 || !strings.Contains(strings.Join(args, " "), "get secret") {
			t.Fatal("설정 준비 중 쓰기 시도")
		}
		if strings.Contains(strings.Join(args, " "), "tongmun-login") {
			return []byte("bootstrap"), nil
		}
		return nil, nil
	}
	m, err := s.googleInput(t.Context(), modeChoice{admin: admin, domain: "site.example.org"})
	if err != nil || len(m) != 6 || string(m["TONGMUN_OIDC_ALLOWED_EMAILS"]) != admin ||
		string(m["TONGMUN_OIDC_REDIRECT_URL"]) != redirect || string(m["TONGMUN_OIDC_CLIENT_SECRET"]) != "synthetic-only" {
		t.Fatalf("Google 설정 변환 실패 %v", err)
	}
	if !strings.Contains(out.String(), "JSON") || strings.Contains(out.String(), "synthetic-only") || strings.Contains(out.String(), path) {
		t.Fatal("설정 안내 출력 오류")
	}
	for _, name := range []string{"TONGMUN_MFA_KEY", "TONGMUN_JWT_SECRET"} {
		b, err := hex.DecodeString(string(m[name]))
		if err != nil || len(b) != 32 || bytes.Contains(out.Bytes(), m[name]) {
			t.Fatal("키 길이 또는 출력 오류")
		}
	}
	if bytes.Equal(m["TONGMUN_MFA_KEY"], m["TONGMUN_JWT_SECRET"]) {
		t.Fatal("키 중복")
	}
}

func TestModeGoogleReuse(t *testing.T) {
	for _, tc := range []struct {
		current, legacy string
		fail            bool
	}{
		{"true:live", "", false},
		{"true:deleting", "", true},
		{"false:live", "", true},
		{"", "configured", true},
		{"denied", "", true},
	} {
		calls := 0
		s := initSession{run: func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
			calls++
			if tc.current == "denied" {
				return nil, errors.New("denied")
			}
			if calls == 1 {
				return []byte(tc.current), nil
			}
			return []byte(tc.legacy), nil
		}}
		m, err := s.googleInput(t.Context(), modeChoice{})
		if (err != nil) != tc.fail || m != nil || (tc.current != "" && calls != 1) {
			t.Fatal("기존 키를 보존하지 않았습니다")
		}
	}
}

func TestModeGoogleReject(t *testing.T) {
	for _, pair := range [][2]string{
		{"web", "installed"},
		{"apps.googleusercontent.com", "apps.googleusercontent.com.example"},
		{"synthetic-only", ""},
		{"synthetic-only", "synthetic-only\\n"},
		{"client_secret", "client_secret\":\"duplicate\",\"client_secret"},
		{"/v1/login", "/v1/login/"},
		{"https://", "http://"},
		{"redirect_uris", "other"},
	} {
		raw := strings.Replace(sampleWebJSON, pair[0], pair[1], 1)
		m, err := googleCredentials([]byte(raw), "admin@example.org", "https://site.example.org/v1/login")
		if err == nil || m != nil || strings.Contains(err.Error(), "synthetic-only") {
			t.Fatal("잘못된 Google OAuth 입력 처리 오류")
		}
	}
}

func TestMissingGoogleCallback(t *testing.T) {
	const redirect = "https://site.example.org/v1/login"
	const list = `,"redirect_uris":["https://site.example.org/v1/login"]`
	for _, c := range []struct {
		field, answer string
		ask, ok       bool
	}{
		{"", redirect, true, true}, {"", "y", true, false}, {"", redirect + "/", true, false},
		{`,"redirect_uris":null`, redirect, false, false}, {`,"redirect_uris":[]`, redirect, false, false},
		{`,"redirect_uris":["https://other.example.org/v1/login"]`, redirect, false, false}, {list, "", false, true},
	} {
		raw := strings.Replace(sampleWebJSON, list, c.field, 1)
		asked := false
		data := []byte(raw)
		m, err := googleCredentialsConfirm(data, "admin@example.org", redirect, func() (string, error) { asked = true; return c.answer, nil })
		if asked != c.ask || (err == nil) != c.ok || string(data) != raw || c.ok && string(m["TONGMUN_OIDC_REDIRECT_URL"]) != redirect {
			t.Fatal("콜백 확인 범위 오류")
		}
	}
}
