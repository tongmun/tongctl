package desk

import (
	"errors"
	"strings"
)

// 새 EC2의 첫 부팅 스크립트다. 전용 계정만 제약하고 기존 SSH 설정을
// 교체하지 않는다. 설정 검증과 reload 전에는 공개키조차 등록하지 않는다.
func relayUserData(publicKey, homeIPv4, domain, zoneID string) (string, error) {
	if !relayKeyOK(publicKey) || !relayPublicIP(homeIPv4) || !wizardDomain(domain) || !awsResourceID.MatchString(zoneID) {
		return "", errors.New("전용 공개키, 접속지 공인 IPv4, 도메인 및 DNS 영역을 확인하세요")
	}
	proxy, err := relayProxySetup(domain, zoneID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(proxy) == "" {
		return "", errors.New("원본 서버 설정 누락")
	}
	const setup = `#!/bin/bash
set -euo pipefail
umask 077
useradd -m -s /sbin/nologin tm-web
cfg=/etc/ssh/sshd_config
tmp=$(mktemp)
cat "$cfg" >"$tmp"
cat >>"$tmp" <<'TONGMUN_SSH'

Match User tm-web
    AuthenticationMethods publickey
    AuthorizedKeysFile .ssh/authorized_keys
    PasswordAuthentication no
    MaxSessions 0
    PermitTTY no
    PermitUserRC no
    X11Forwarding no
    AllowAgentForwarding no
    PermitTunnel no
    AllowStreamLocalForwarding no
    AllowTcpForwarding remote
    PermitOpen none
    PermitListen 127.0.0.1:18444
    GatewayPorts no
    ClientAliveInterval 15
    ClientAliveCountMax 3
TONGMUN_SSH
/usr/sbin/sshd -t -f "$tmp"
opts=$(/usr/sbin/sshd -T -f "$tmp" -C user=tm-web,host=localhost,addr=HOME_IP)
for spec in 'authenticationmethods publickey' 'maxsessions 0' 'allowtcpforwarding remote' 'permitopen none' 'permitlisten 127.0.0.1:18444' 'gatewayports no'; do
  grep -Fxiq "$spec" <<<"$opts"
done
cat "$tmp" >"$cfg"
systemctl reload sshd
dir=$(getent passwd tm-web | cut -d: -f6)/.ssh
install -d -m700 -o tm-web -g tm-web "$dir"
# 접속지 /32는 전용 보안 그룹 한 곳에서 관리한다.
printf '%s\n' 'restrict,port-forwarding,permitlisten="127.0.0.1:18444" KEY_HERE' >"$dir/authorized_keys"
chown tm-web:tm-web "$dir/authorized_keys"
restorecon -RF "$dir"
`
	const report = `
read -r kind pub _ </etc/ssh/ssh_host_ed25519_key.pub
test "$kind" = ssh-ed25519
printf '\nTONGMUN_HOST_ED25519=%s %s\n' "$kind" "$pub" >/dev/console
`
	return strings.NewReplacer("HOME_IP", homeIPv4, "KEY_HERE", publicKey).Replace(setup) + proxy + report, nil
}
