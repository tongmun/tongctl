package desk

import (
	"context"

	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRemoteLoginManualOnly(t *testing.T) {
	cl := testRemoteClient(t, serveAnonymousWeb)
	var out strings.Builder
	s := initSession{attempt: installAttempt{id: strings.Repeat("a", 64), uid: "uid", start: time.Now().Add(-30 * time.Second)}, desk: desk{out: &out, now: time.Now}, run: func(context.Context, []byte, ...string) ([]byte, error) { return nil, context.Canceled }}
	opened := ""
	err := s.verifyBrowserScope(t.Context(), cl, func(_ context.Context, address string) bool {
		opened = address
		return false
	}, nil)
	if err == nil || opened != cl.base.String()+"/" || !strings.Contains(out.String(), opened) {
		t.Fatal("로그인 화면만으로 일반 공개를 허용할 수 없습니다")
	}
}

func TestRemoteLoginCheck(t *testing.T) {
	for _, outcome := range []string{"ok", "earlier", "future", "other", "missing", "open"} {
		t.Run(outcome, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			var out strings.Builder
			opened := ""
			cl := testRemoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				if outcome == "open" && opened != "" && r.URL.Path == "/api/front/home" {
					w.WriteHeader(200)
					return
				}
				serveAnonymousWeb(w, r)
			})
			s := initSession{attempt: installAttempt{id: strings.Repeat("a", 64), uid: "uid", start: time.Now().Add(-30 * time.Second)}, desk: desk{out: &out, now: func() time.Time { return now }, pause: func(context.Context, time.Duration) error { return context.Canceled }}}
			s.run = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
				query := strings.Join(args, " ")
				if !strings.Contains(query, "logs deployment/tongmun --namespace=tongmun --container=tongmun --since-time=") || !strings.Contains(query, "--limit-bytes=") {
					t.Fatal("로그 조회 범위 초과")
				}
				id := s.attempt.id
				if opened != cl.base.String()+"/" || strings.Contains(query, id) {
					t.Fatal("설치 식별자 노출")
				}
				ts := now
				switch outcome {
				case "earlier":
					ts = ts.Add(-time.Minute)
				case "future":
					ts = ts.Add(time.Minute)
				case "other":
					id = strings.Repeat("0", 64)
				case "missing":
					return []byte("unrelated-log"), nil
				}
				return []byte(fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"tongmun.install.ready","installation":%q}`, ts.Format(time.RFC3339), id)), nil
			}
			err := s.verifyBrowserScope(t.Context(), cl, func(_ context.Context, address string) bool { opened = address; return true }, nil)
			if (err == nil) != (outcome == "ok") || strings.Contains(out.String(), opened) || strings.Contains(out.String(), "unrelated-log") {
				t.Fatal("일회 설치 응답 검증 오류")
			}
		})
	}
}

func testRemoteClient(t *testing.T, handler http.HandlerFunc) *client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	cl, err := newClient(server.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	cl.http.Transport = server.Client().Transport
	return cl
}

func serveAnonymousWeb(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		http.Redirect(w, r, webLoginPath, http.StatusSeeOther)
	case "/api/front/home":
		w.WriteHeader(http.StatusUnauthorized)
	case webLoginPath:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<button id=\"web-login\"></button><script>location.assign('/v1/login/start')</script>")
	default:
		http.NotFound(w, r)
	}
}

func TestRemoteAnonymousWeb(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     string
		code     int
		location string
	}{
		{"정상", "", 0, ""},
		{"홈 공개", "/", 200, ""},
		{"방화벽 거부", "/", 403, ""},
		{"다른 출처", "/", 303, "https://example.invalid/api/tongmun/login"},
		{"홈 API 공개", "/api/front/home", 200, ""},
		{"홈 API 미배포", "/api/front/home", 404, ""},
		{"일반 문서", webLoginPath, 200, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := testRemoteClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Method != "GET" {
					t.Error("미인증 요청 검사 오류")
				}
				if tc.path == r.URL.Path {
					w.Header().Set("Location", tc.location)
					w.WriteHeader(tc.code)
					fmt.Fprint(w, "sensitive-response")
					return
				}
				serveAnonymousWeb(w, r)
			})
			err := checkAnonymousWeb(t.Context(), cl)
			if (err == nil) != (tc.path == "") || (err != nil && strings.Contains(err.Error(), "sensitive-response")) {
				t.Fatal("미인증 응답 판정 오류")
			}
		})
	}
}

func TestRemotePropagationBeforeLogin(t *testing.T) {
	var retries int
	cl := testRemoteClient(t, func(w http.ResponseWriter, r *http.Request) {
		if retries < 7 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		serveAnonymousWeb(w, r)
	})
	var out strings.Builder
	s := initSession{attempt: installAttempt{id: strings.Repeat("a", 64), uid: "uid", start: time.Now().Add(-30 * time.Second)}, desk: desk{out: &out, now: time.Now, pause: func(_ context.Context, d time.Duration) error {
		if d > 15*time.Second || retries >= 7 {
			t.Fatal("재시도 한도 초과")
		}
		retries++
		return nil
	}}, run: func(context.Context, []byte, ...string) ([]byte, error) { return nil, context.Canceled }}
	opened := false
	err := s.verifyBrowserScope(t.Context(), cl, func(context.Context, string) bool { opened = true; return false }, nil)
	if !opened || retries != 7 || err == nil {
		t.Fatal("전파 지연 후 관리자 확인 단계 오류")
	}
}

func TestKoreaLoginOrder(t *testing.T) {
	for _, block := range []bool{false, true} {
		cl := testRemoteClient(t, func(w http.ResponseWriter, r *http.Request) {
			if block && r.URL.Path == "/api/front/home" {
				w.WriteHeader(200)
				return
			}
			serveAnonymousWeb(w, r)
		})
		var out strings.Builder
		s := initSession{attempt: installAttempt{id: strings.Repeat("a", 64), uid: "uid", start: time.Now().Add(-30 * time.Second)}, desk: desk{out: &out, now: time.Now}}
		extended := false
		err := s.verifyBrowserScope(t.Context(), cl, func(context.Context, string) bool {
			t.Fatal("WAF 변경 실패 후 로그인 요청")
			return false
		}, func() error { extended = true; return context.Canceled })
		if err == nil || extended == block {
			t.Fatal("인증 전 홈·API 차단 확인 순서 오류")
		}
	}
}
