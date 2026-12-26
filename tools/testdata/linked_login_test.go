package login

import (
	"os"
	"testing"
)

func TestLinkedLogin(t *testing.T) {
	for _, tc := range []string{"initial", "partial", "complete"} {
		t.Run(tc, func(t *testing.T) {
			clearSettings(t)
			t.Setenv("TONGMUN_LOCAL_PORT", "")
			t.Setenv("TONGMUN_LOCAL_ADMIN", "")
			t.Setenv(emailsEnv, "admin@example.org")
			t.Setenv(redirectEnv, "https://bootstrap.tongmun.invalid/v1/login")
			if tc == "partial" {
				t.Setenv(startEnvs[0], "example")
			}
			if tc == "complete" {
				for _, k := range startEnvs[:4] {
					t.Setenv(k, "example")
				}
			}
			if e := Prepare(nil, nil); e != nil {
				t.Fatal(e)
			}
			switch tc {
			case "initial":
				if isOpen() || !closed.Load() {
					t.Fatal("초기 로그인 열림")
				}
				for _, k := range startEnvs[:4] {
					if len(os.Getenv(k)) != 64 {
						t.Fatal("비공개 구성 누락")
					}
				}
			case "partial":
				if os.Getenv(startEnvs[0]) != "example" || os.Getenv(startEnvs[1]) != "" {
					t.Fatal("일부 입력을 자동 완성함")
				}
			case "complete":
				if !isOpen() {
					t.Fatal("정상 인증 설정 거부")
				}
				for _, k := range startEnvs[:4] {
					if os.Getenv(k) != "example" {
						t.Fatal("실제 설정 덮어쓰기")
					}
				}
			}
		})
	}
}
