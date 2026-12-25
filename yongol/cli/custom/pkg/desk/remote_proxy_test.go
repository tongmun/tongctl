package desk

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestRelayProxyBootstrap(t *testing.T) {
	for _, bad := range [][2]string{{"test.example.org", ""}, {"test.example.org", "Z12\nA"}, {"test.example.org", "Z12;A"}, {"EXAMPLE.org", "ZA"}, {"*.example.org", "ZA"}, {"localhost", "ZA"}, {strings.Repeat("x", 59) + ".example.org", "ZA"}} {
		if _, e := relayProxySetup(bad[0], bad[1]); e == nil {
			t.Fatalf("허용하지 않은 도메인·호스팅 영역 %q", bad)
		}
	}
	setup, e := relayProxySetup("test.example.org", "Z1234")
	if e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{
		"listen 443 ssl;", "ssl_protocols TLSv1.2 TLSv1.3;", "if ($http_host != test.example.org)",
		"$http_cloudfront_viewer_country != KR", "$http_cloudfront_viewer_address",
		"proxy_set_header X-GateMan-Viewer-IP $viewer;", "proxy_pass_request_headers off;",
		"proxy_set_header Authorization $http_authorization;", "proxy_set_header Tongctl-Setup $proof;",
		"~^POST:/api/tongmun/session:([a-f0-9]{64})$", "proxy_pass http://127.0.0.1:18444;",
		"access_log off;", "--preferred-challenges dns", "--manual-cleanup-hook",
		"openssl verify -purpose sslserver -verify_hostname test.example.org",
		"renewal-hooks/deploy/tm-cert", "systemctl is-active --quiet certbot-renew.timer",
	} {
		if !strings.Contains(setup, want) {
			t.Errorf("누락 %q", want)
		}
	}
	for _, bad := range []string{"listen 80", "AWS_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY_ID", "UPSERT", "$http_x_forwarded_for", "$http_x_gateman_viewer_ip", "@DOMAIN@", "@ZONE@", "@HEADERS@"} {
		if strings.Contains(setup, bad) {
			t.Errorf("금지된 항목 %q", bad)
		}
	}
}

func TestRelayProxyDNSHook(t *testing.T) {
	for _, name := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(name)
		}
	}
	setup, e := relayProxySetup("test.example.org", "Z1234")
	if e != nil {
		t.Fatal(e)
	}
	_, tail, ok := strings.Cut(setup, "<<'DNS'\n")
	script, _, end := strings.Cut(tail, "\nDNS\n")
	if !ok || !end {
		t.Fatal("DNS hook 누락")
	}
	// 외부 실행 파일 대신 셸 함수만 사용해 DNS 변경 청을 캡처한다.
	mock := `aws(){
if [[ "$1 $2" == "route53 change-resource-record-sets" && $3 == --hosted-zone-id && $4 == Z1234 && $5 == --change-batch ]]; then
  echo "$6" >&2
  echo /change/ID
else
  [[ "$*" == "route53 wait resource-record-sets-changed --id /change/ID" ]]
fi
}
sleep(){ :; }
`
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefg"
	for _, action := range []string{"CREATE", "DELETE", "UPSERT"} {
		cmd := exec.CommandContext(t.Context(), "bash", "-c", mock+script, "tm-dns", action)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "CERTBOT_VALIDATION=" + token}
		out, err := cmd.CombinedOutput()
		if action == "UPSERT" {
			if err == nil || len(out) > 0 {
				t.Fatal("기존 TXT 덮어쓰기 금지")
			}
			continue
		}
		var data struct {
			Changes []struct {
				Action            string
				ResourceRecordSet struct {
					Name, Type      string
					TTL             int
					ResourceRecords []struct{ Value string }
				}
			}
		}
		if err != nil || json.Unmarshal(out, &data) != nil || len(data.Changes) != 1 {
			t.Fatalf("TXT 요청 생성 실패 %v %s", err, out)
		}
		r := data.Changes[0].ResourceRecordSet
		if data.Changes[0].Action != action || r.Name != "_acme-challenge.test.example.org" || r.Type != "TXT" || r.TTL != 30 || len(r.ResourceRecords) != 1 || r.ResourceRecords[0].Value != "\""+token+"\"" {
			t.Fatal("TXT 요청이 승인된 범위와 다릅니다")
		}
	}
}
