package desk

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

const wizardLocalAdmin = "local@localhost.invalid"

type modeChoice struct {
	mode, admin, domain, cloud string
	port                       int
}

// 입력을 마칠 때까지 기존 관리자와 클러스터 상태를 바꾸지 않는다.
func (s *initSession) chooseMode(ctx context.Context, target string) (modeChoice, error) {
	cloud := ""
	for target == "" {
		v, err := s.modeAnswer(ctx, `통문을 어떻게 사용하시겠습니까?

1. 로컬 설치 (권장)   이 컴퓨터에서만 사용합니다.
2. 고급 설치          도메인을 연결해 외부에서도 사용합니다.

선택 [1] · 취소 [q]`)
		if err != nil {
			return modeChoice{}, err
		}
		switch v {
		case "", "1", "local":
			target = "local"
		case "2", "remote":
			for target == "" {
				choice, err := s.modeAnswer(ctx, `고급 설치 방식을 선택하세요.

1. AWS EC2 인스턴스에 k3s 설치
2. AWS EKS와 워커 노드 2개 사용 (준비 중)
3. 로컬 컴퓨터를 AWS 바스티온(t4g.nano)을 통해 연결

세 방식 모두 CloudFront와 AWS WAF를 사용하며 AWS 이용 요금이 발생합니다.

선택 [1/2/3] · 취소 [q]`)
				if err != nil {
					return modeChoice{}, err
				}
				switch choice {
				case "3":
					target = "remote"
				case "1":
					target, cloud = "remote", "ec2"
				case "2":
					return modeChoice{}, errors.New("선택한 고급 설치 방식은 준비 중입니다. 설치를 시작하지 않았습니다")
				default:
					fmt.Fprintln(s.out, "1, 2, 3 중 하나를 선택하세요.")
				}
			}
		default:
			fmt.Fprintln(s.out, "1 또는 2를 선택하세요.")
		}
	}
	switch target {
	case "local":
		admin := s.admin
		if admin == "" {
			admin = wizardLocalAdmin
		}
		port, err := s.chooseLocalPort(ctx)
		if err != nil {
			return modeChoice{}, err
		}
		return modeChoice{mode: target, admin: admin, port: port}, nil
	case "remote":
		c, err := s.chooseRemote(ctx)
		c.cloud = cloud
		return c, err
	default:
		return modeChoice{}, errors.New("운영 모드는 local 또는 remote를 지정하세요")
	}
}

func (s *initSession) modeAnswer(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	answer, err := s.ask(prompt)
	if strings.EqualFold(answer, "q") {
		return "", errors.New("운영 모드 선택을 취소했습니다")
	}
	return answer, err
}

func (s *initSession) chooseLocalPort(ctx context.Context) (int, error) {
	fmt.Fprintln(s.out, "로그인 없이 이 PC에서 관리자 화면이 열립니다. 공용 PC에서는 사용하지 마세요.")
	port := s.previousPort
	if port < 1024 || port > 65535 {
		port = 18080
	}
	prompt := fmt.Sprintf("웹 화면에 사용할 포트를 입력하세요.\nEnter를 누르면 기본 포트 %d번을 사용합니다.\n\n포트 [%d]", port, port)
	for {
		raw, err := s.modeAnswer(ctx, prompt)
		if err != nil {
			return 0, err
		}
		if raw == "" {
			raw = strconv.Itoa(port)
		}
		n, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || n < 1024 {
			fmt.Fprintln(s.out, "포트 번호는 1024부터 65535 사이의 정수로 입력하세요.")
			continue
		}
		// 실제 연결을 시작할 때에도 같은 루프백 주소에서 바인딩에 성공해야 한다.
		var lc net.ListenConfig
		l, err := lc.Listen(ctx, "tcp4", "127.0.0.1:"+strconv.Itoa(int(n)))
		if err != nil {
			fmt.Fprintf(s.out, "%d번 포트를 사용할 수 없습니다. 다른 포트를 입력하세요. (%v)\n", n, err)
			continue
		}
		return int(n), l.Close()
	}
}

// 영문 DNS 이름과 ASCII로 변환한 국제화 도메인만 받는다.
var wizardDNS = regexp.MustCompile(`^(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+(?:[a-zA-Z]{2,63}|[xX][nN]--[a-zA-Z0-9-]{0,58}[a-zA-Z0-9])$`)

func wizardDomain(name string) bool {
	if len(name) > 253 || !wizardDNS.MatchString(name) {
		return false
	}
	switch strings.ToLower(name[strings.LastIndexByte(name, '.')+1:]) {
	case "localhost", "local", "invalid":
		return false
	}
	return true
}

func (s *initSession) chooseRemote(ctx context.Context) (modeChoice, error) {
	admin := s.admin
	for admin == "" || admin == wizardLocalAdmin {
		raw, err := s.modeAnswer(ctx, "관리자로 사용할 Google 계정의 이메일을 입력하세요. Gmail과 Google Workspace 계정을 사용할 수 있습니다.")
		if err != nil {
			return modeChoice{}, err
		}
		_, host, ok := strings.Cut(raw, "@")
		var candidate initSession
		if !ok || !wizardDomain(host) || candidate.readAdmin(options{"email": raw}) != nil {
			fmt.Fprintln(s.out, "관리자 이메일 주소 한 개를 정확히 입력하세요.")
			continue
		}
		admin = candidate.admin
	}
	for {
		raw, err := s.modeAnswer(ctx, "서비스 도메인 이름만 입력하세요. 예) tm.example.com")
		if err != nil {
			return modeChoice{}, err
		}
		if !wizardDomain(raw) {
			fmt.Fprintln(s.out, "프로토콜, 포트, 경로 없이 도메인만 입력하세요. 국제화 도메인은 퓨니코드로 입력하세요.")
			continue
		}
		domain := strings.ToLower(raw)
		_, err = fmt.Fprintf(s.out, "Google Cloud 콘솔의 웹 애플리케이션 OAuth 클라이언트에 다음 리디렉션 URI를 등록하세요.\nhttps://%s/v1/login\n관리자 계정은 Google 로그인과 2단계 인증으로 확인합니다.\n", domain)
		if err != nil {
			return modeChoice{}, err
		}
		return modeChoice{mode: "remote", admin: admin, domain: domain}, nil
	}
}
