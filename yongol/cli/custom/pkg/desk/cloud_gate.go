package desk

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
)

// 전용 호스트에서도 기존 CLI의 mTLS 검증·헤더 처리와 GateMan 파드 루프백을 사용한다.
// 인증서는 서비스 시작 때마다 파이프로 읽는다. PC 세션과 무관하게 파드 교체 후 재연결한다.
func (s *initSession) startCloudGate(ctx context.Context) error {
	h := s.cloudHost
	if !wizardDomain(s.choice.domain) || !initNames.MatchString(s.uid) || !initNames.MatchString(s.current) {
		return errGatePlan
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if _, err = h.command(ctx, f, "sudo -n install -m 0700 /dev/stdin /usr/local/sbin/tongctl-next && sudo -n mv /usr/local/sbin/tongctl-next /usr/local/sbin/tongctl-origin"); err != nil {
		return errors.New("EC2 중계 프로그램 전송 실패")
	}
	unit := cloudUnit
	if s.choice.cloud == "eks" {
		if err = s.eksOriginRole(ctx); err != nil {
			return err
		}
		unit = strings.Replace(unit, "[Service]", "[Service]\nEnvironment=KUBECONFIG=/etc/tongmun-eks.json", 1)
	}
	script := strings.NewReplacer("@KUBE@", h.kubectl, "@UID@", s.uid, "@CTX@", s.current, "@DOMAIN@", s.choice.domain).Replace(unit)
	if _, err = h.command(ctx, strings.NewReader(script), "sudo -n /bin/bash -se"); err != nil {
		return errors.New("EC2 GateMan 중계 시작 실패")
	}
	return nil
}
func (h *cloudHost) stopGate(ctx context.Context) error {
	_, err := h.command(ctx, nil, "if systemctl cat tongmun-origin.service >/dev/null 2>&1; then sudo -n systemctl disable --now tongmun-origin.service; fi")
	if err != nil {
		return errors.New("EC2 GateMan 중계 종료 확인 실패")
	}
	return nil
}

const cloudUnit = `umask 077
cat >/usr/local/sbin/tongmun-origin <<'RUN'
#!/bin/bash
set -euo pipefail
test "$(@KUBE@ --context=@CTX@ get namespace kube-system -o jsonpath='{.metadata.uid}')" = '@UID@'
@KUBE@ --context=@CTX@ -n gateman get secret gateman-remote-client -o 'go-template={"UID":"@UID@","Domain":"@DOMAIN@","Current":"@CTX@","Credential":{"ca.crt":"{{index .data "ca.crt"}}","tls.key":"{{index .data "tls.key"}}","tls.crt":"{{index .data "tls.crt"}}"}}' | TONGCTL_INTERNAL_GATE_RELAY=origin /usr/local/sbin/tongctl-origin
RUN
chmod 700 /usr/local/sbin/tongmun-origin
cat >/etc/systemd/system/tongmun-origin.service <<'UNIT'
[Unit]
After=network-online.target k3s.service
Wants=network-online.target
[Service]
ExecStart=/usr/local/sbin/tongmun-origin
Restart=always
RestartSec=5
NoNewPrivileges=true
StandardOutput=null
StandardError=null
[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable tongmun-origin.service
systemctl restart tongmun-origin.service
for i in {1..60}; do
 if systemctl is-active --quiet tongmun-origin.service && (echo > /dev/tcp/127.0.0.1/18444) 2>/dev/null; then exit 0; fi
 sleep 1
done
exit 1
`
