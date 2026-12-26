package desk

import (
	"errors"
	"regexp"
	"strings"
)

var relayZone = regexp.MustCompile("^Z[A-Z0-9]{1,31}$")

// CloudFormation에 전달할 첫 부팅 스크립트다. 정적 자격 증명은 넣지 않는다.
// 전용 인스턴스 역할은 해당 영역의 _acme-challenge 한 건만 CREATE·DELETE한다.
func relayProxySetup(domain, zoneID string) (string, error) {
	if len(domain) > 64 || !wizardDomain(domain) || domain != strings.ToLower(domain) || !relayZone.MatchString(zoneID) {
		return "", errors.New("인증서 발급 대상 도메인 또는 Route 53 공개 영역 ID 오류")
	}
	headers := strings.Builder{}
	for _, name := range strings.Fields("Accept Accept-Language Accept-Encoding Content-Type Content-Encoding Authorization Cookie Origin If-Match If-None-Match Range User-Agent Sec-Fetch-Dest Sec-Fetch-Mode Sec-Fetch-Site Sec-Fetch-User Sec-WebSocket-Key Sec-WebSocket-Version Sec-WebSocket-Protocol Sec-WebSocket-Extensions X-CSRF-Token X-Requested-With Idempotency-Key") {
		headers.WriteString("proxy_set_header " + name + " $http_" + strings.ReplaceAll(strings.ToLower(name), "-", "_") + ";\n")
	}
	return strings.NewReplacer("@DOMAIN@", domain, "@ZONE@", zoneID, "@HEADERS@", headers.String()).Replace(relayHTTPS), nil
}

// AWS CLI는 AL2023 표준 AMI에 포함된다. DNS 검사 결과를 로그에 쓰지 않는다.
// nginx는 표준 출력·오류에 요청이나 인증 자료를 남기지 않는다.
const relayHTTPS = `
swap=/var/tm-swap
dd if=/dev/zero of=$swap bs=1M count=1024 status=none
chmod 600 $swap
mkswap $swap
swapon $swap
dnf -qy install nginx certbot openssl jq
swapoff $swap
truncate -s 0 $swap
command -v aws >/dev/null
cat >/usr/local/sbin/tm-dns <<'DNS'
#!/bin/bash
set -euo pipefail
[[ $1 == CREATE || $1 == DELETE ]]
[[ $CERTBOT_VALIDATION =~ ^[a-zA-Z0-9_-]{43}$ ]]
export AWS_PAGER="" AWS_RETRY_MODE=standard AWS_MAX_ATTEMPTS=5
batch=$(jq -cn --arg a "$1" --arg v "$CERTBOT_VALIDATION" '{Changes:[{Action:$a,ResourceRecordSet:{Name:"_acme-challenge.@DOMAIN@",Type:"TXT",TTL:30,ResourceRecords:[{Value:($v|tojson)}]}}]}')
id=$(aws route53 change-resource-record-sets --hosted-zone-id @ZONE@ --change-batch "$batch" --query ChangeInfo.Id --output text)
aws route53 wait resource-record-sets-changed --id "$id"
if [[ $1 == CREATE ]]; then sleep 30; fi
DNS
cat >/usr/local/sbin/tm-cert <<'CERT'
#!/bin/bash
set -euo pipefail
cd /etc/letsencrypt/live/@DOMAIN@
openssl verify -purpose sslserver -verify_hostname @DOMAIN@ -untrusted chain.pem cert.pem
nginx -t
systemctl reload-or-restart nginx
CERT
chmod 700 /usr/local/sbin/tm-{dns,cert}
cat >/etc/nginx/nginx.conf <<'PROXY'
user nginx;
error_log /dev/null;
events {}
http {
access_log off;
server_tokens off;
server_names_hash_bucket_size 128;
map $http_cloudfront_viewer_address $viewer {
default "";
"~^([0-9]{1,3}(?:[.][0-9]{1,3}){3}):[1-9][0-9]{0,4}$" $1;
}
map $http_upgrade $upgrade {default ""; websocket websocket;}
map $upgrade $connection_type {default close; websocket upgrade;}
map "$request_method:$request_uri:$http_tongctl_setup" $proof {
default "";
"~^POST:/api/tongmun/session:([a-f0-9]{64})$" $1;
}
server {
listen 443 ssl;
server_name @DOMAIN@;
ssl_protocols TLSv1.2 TLSv1.3;
ssl_certificate /etc/letsencrypt/live/@DOMAIN@/fullchain.pem;
ssl_certificate_key /etc/letsencrypt/live/@DOMAIN@/privkey.pem;
if ($http_host != @DOMAIN@) {return 403;}
if ($http_cloudfront_viewer_country != KR) {return 403;}
if ($viewer = "") {return 403;}
location / {
client_max_body_size 1m;
proxy_http_version 1.1;
proxy_request_buffering off;
proxy_buffering off;
proxy_read_timeout 300s;
proxy_pass_request_headers off;
proxy_set_header Host @DOMAIN@;
proxy_set_header X-GateMan-Viewer-IP $viewer;
proxy_set_header Tongctl-Setup $proof;
proxy_set_header Upgrade $upgrade;
proxy_set_header Connection $connection_type;
@HEADERS@proxy_pass http://127.0.0.1:18444;
}
}
}
PROXY
certbot certonly -n --agree-tos --register-unsafely-without-email --manual --preferred-challenges dns --manual-auth-hook '/usr/local/sbin/tm-dns CREATE' --manual-cleanup-hook '/usr/local/sbin/tm-dns DELETE' -d @DOMAIN@
install -m700 /usr/local/sbin/tm-cert /etc/letsencrypt/renewal-hooks/deploy/tm-cert
/usr/local/sbin/tm-cert
systemctl enable nginx
systemctl enable --now certbot-renew.timer
systemctl is-active --quiet nginx
systemctl is-active --quiet certbot-renew.timer
`
