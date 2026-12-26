package desk

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

func (c modeChoice) requiresCertMan() bool {
	facts := tm.NewContext()
	facts.Set("site", obj{"mode": c.mode, "cloud": c.cloud != ""})
	score, _ := policy.CheckingRequireCertMan(facts, nil)
	return score > 0
}
func (a *remoteSite) koreaSetup() bool {
	facts := tm.NewContext()
	facts.Set("site", obj{"answer": a.setupChoice, "cloud": a.cloud != "", "certman": a.certMan, "checked": a.anonymousChecked})
	score, _ := policy.CheckingKoreaSetup(facts, nil)
	return score > 0
}

func withCertMan(names []string, required bool) []string {
	if !required {
		return names
	}
	return append(slices.Clone(names), "certman")
}
func (b *initBundle) hasCertMan() bool {
	return slices.ContainsFunc(b.Parts, func(p initPart) bool { return p.Name == "certman" })
}

// 바스티온의 IP와 호스트 키가 확정된 뒤에만 Deployment를 시작한다.
// 네임스페이스, 발급자, 메시지 신원과 네트워크 기본 차단은 먼저 적용한다.
func (s *initSession) stageCertMan(plan []installResource) ([]installResource, error) {
	bad := errors.New("CertMan·MsgMan 설치 계약이 일치하지 않습니다. 고급 3 설치판을 확인하세요")
	var sql, ingress, issuer, cert, network bool
	var result []installResource
	for i := range plan {
		r := &plan[i]
		spec := child(r.data, "spec")
		if r.part == "certman" {
			switch r.kind {
			case "Deployment":
				pod := child(spec, "template", "spec")
				containers := array(pod, "containers")
				if len(containers) != 1 || word(pod, "serviceAccountName") != "certman" || pod["automountServiceAccountToken"] != false || fmt.Sprint(child(object(containers[0]), "readinessProbe", "tcpSocket")["port"]) != "8081" {
					return nil, bad
				}
				s.certman = r
				continue
			case "NetworkPolicy":
				network = word(child(r.data, "metadata"), "name") == "certman" && slices.Contains(array(spec, "policyTypes"), any("Egress"))
			case "Issuer":
				issuer = r.name == "certman" && word(child(spec, "ca"), "secretName") == "certman-issuer-ca"
			case "Certificate":
				cert = word(spec, "secretName") == "certman-client-tls" && word(child(spec, "issuerRef"), "name") == "certman" && slices.Equal(array(spec, "uris"), []any{"spiffe://tongmun.com/ns/certman/sa/certman"})
			}
		}
		if r.part == "msgman" && r.kind == "Job" && r.name == "sql-bootstrap" {
			c := object(array(child(spec, "template", "spec"), "containers")[0])
			for _, v := range array(c, "env") {
				if word(object(v), "name") == "TONGMUN_INIT_CERTMAN" {
					return nil, bad
				}
			}
			c["env"] = append(array(c, "env"), obj{"name": "TONGMUN_INIT_CERTMAN", "value": "true"})
			sql = true
		}
		if r.part == "msgman" && r.kind == "NetworkPolicy" && r.name == "msgman" {
			for _, item := range array(spec, "ingress") {
				rule := object(item)
				ports := array(rule, "ports")
				if len(ports) != 1 || fmt.Sprint(object(ports[0])["port"]) != "8443" || word(object(ports[0]), "protocol") != "TCP" {
					continue
				}
				rule["from"] = append(array(rule, "from"), obj{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": "certman"}}, "podSelector": obj{"matchLabels": obj{"app.kubernetes.io/name": "certman"}}})
				ingress = true
			}
		}
		result = append(result, *r)
	}
	if s.certman == nil || !sql || !ingress || !issuer || !cert || !network {
		return nil, bad
	}
	return result, nil
}
func certManTrust(keys initMaterial) error {
	ca, err := newInitAuthority("certman", time.Now().UTC())
	if err != nil {
		return err
	}
	keys["certman/certman-issuer-ca"] = ca.data
	keys["ConfigMap/certman/certman-msgman-ca"] = keys["ConfigMap/tongmun/tongmun-msgman-ca"]
	trust := keys["ConfigMap/msgman/msgman-client-ca"]
	trust["ca.crt"] = append(trust["ca.crt"], ca.data["tls.crt"]...)
	return nil
}

func (s *initSession) certManKey(ctx context.Context, a *remoteSite) error {
	dir, err := relayDir(s.uid, a.domain)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "certman-identity")
	if a.host.StackId != "" {
		if _, err = os.Lstat(path); err != nil {
			return errors.New("기존 바스티온 전용 CertMan 키가 없습니다")
		}
	}
	pub, err := relayKeyAt(path, func(args ...string) ([]byte, error) { return exec.CommandContext(ctx, "ssh-keygen", args...).Output() })
	if err != nil {
		return err
	}
	id := bootstrapID(s.uid, a.domain, pub)
	ref := inputResource("certman/certman-origin-ssh")
	ok, err := s.inputExists(ctx, ref, id)
	if err != nil {
		return err
	}
	if !ok {
		b, err := os.ReadFile(path)
		if err != nil {
			return errors.New("CertMan 전용 키 읽기 실패")
		}
		defer clear(b)
		if err = s.createInput(ctx, ref, id, map[string][]byte{"id_ed25519": b}); err != nil {
			return err
		}
	}
	a.certKey = pub
	return nil
}

func (s *initSession) startCertMan(ctx context.Context, a *remoteSite, instance, ip string) error {
	if !relayPublicIP(ip) || !relayInstanceID.MatchString(instance) || !relayKeyOK(a.certKey) {
		return errors.New("CertMan 원본 확인 실패")
	}
	dir, err := relayDir(s.uid, a.domain)
	if err != nil {
		return err
	}
	known, err := relayHostPin(dir, instance, "")
	if err != nil {
		return err
	}
	key, err := os.ReadFile(known)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(key))
	if len(fields) != 3 || fields[0] != instance || fields[1] != "ssh-ed25519" {
		return errors.New("CertMan 원본 호스트 키 불일치")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(fields[2])
	if err != nil {
		return err
	}
	fp := sha256.Sum256(raw)
	config, _ := json.Marshal(obj{"mode": "certbot", "domain": a.domain, "ssh": ip + ":22", "host_key": "SHA256:" + base64.RawStdEncoding.EncodeToString(fp[:]), "key_file": "/run/origin-ssh/id_ed25519", "observe_only": false})
	id := bootstrapID(s.uid, instance, string(config))
	ref := inputResource("ConfigMap/certman/certman-config")
	ok, err := s.inputExists(ctx, ref, id)
	if err != nil {
		return err
	}
	if !ok {
		if err = s.createInput(ctx, ref, id, map[string][]byte{"config.json": config}); err != nil {
			return err
		}
	}
	egress := installResource{part: "certman", kind: "NetworkPolicy", name: "certman-origin-ssh", ns: "certman"}
	egress.data = obj{"apiVersion": "networking.k8s.io/v1", "kind": egress.kind, "metadata": obj{"name": egress.name, "namespace": egress.ns}, "spec": obj{"podSelector": obj{"matchLabels": obj{"app.kubernetes.io/name": "certman"}}, "policyTypes": []any{"Egress"}, "egress": []any{obj{"to": []any{obj{"ipBlock": obj{"cidr": ip + "/32"}}}, "ports": []any{obj{"port": json.Number("22"), "protocol": "TCP"}}}}}}
	if err = s.ensure(ctx, egress); err != nil {
		return err
	}
	if s.certman == nil {
		return errors.New("CertMan 배포 계획 없음")
	}
	if s.certman.data == nil {
		deployed, e := s.get(ctx, *s.certman)
		if e != nil || !workloadReady(deployed) {
			return errors.New("기존 CertMan 상태를 확인할 수 없습니다")
		}
		return nil
	}
	if err = s.ensure(ctx, *s.certman); err != nil {
		return fmt.Errorf("CertMan 원본 인증서 갱신·실제 TLS 대조 미완료: %w", err)
	}
	fmt.Fprintln(s.out, "CertMan · Let's Encrypt 갱신 점검과 원본의 실제 TLS 인증서 일치를 확인했습니다.")
	return nil
}

const certManReceiver = `#!/bin/bash
set -euo pipefail
umask 077
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
domain=@DOMAIN@
cd "/etc/letsencrypt/live/$domain"
# 키·경로·대상은 수신하지 않는다. 실패 시 인증서나 도구 출력을 반환하지 않는다.
exec 3>&1 >/dev/null 2>&1
trap 'printf "%s\n" "{\"stage\":\"critical\"}" >&3' ERR
request=$(timeout 10 head -c 1025)
test "${#request}" -le 1024
op=$(jq -ser --arg domain "$domain" 'select(length==1)|.[0]|select(.Domain==$domain and .Pair==null and (keys==["Domain","Pair","operation"]))|.operation|select(.=="inspect" or .=="renew")' <<<"$request")
if [[ $op == renew ]]; then
 timeout 260 certbot renew --cert-name "$domain" --non-interactive --quiet
fi
# 요청마다 캐시를 쓰지 않고 nginx에 직접 새 TLS 세션을 연다.
served=$(timeout 12 openssl s_client -connect 127.0.0.1:443 -servername "$domain" -verify_hostname "$domain" -verify_return_error -showcerts </dev/null)
disk=$(openssl x509 -in cert.pem -outform DER | sha256sum | cut -d' ' -f1)
actual=$(openssl x509 -outform DER <<<"$served" | sha256sum | cut -d' ' -f1)
test "$disk" = "$actual"
until=$(openssl x509 -noout -enddate <<<"$served" | cut -d= -f2)
expires=$(date -u -d "$until" +%FT%TZ)
jq -cn --arg d "$domain" --arg h "$actual" --arg e "$expires" '{stage:"current",domain:$d,verified:true,served:{fingerprint:$h,expires:$e},disk_fingerprint:$h}' >&3
`

func certManBoot(boot, key, domain string) (string, error) {
	if !relayKeyOK(key) || !wizardDomain(domain) {
		return "", errors.New("CertMan 전용 키 또는 도메인 오류")
	}
	const marker = "read -r kind pub _ </etc/ssh/ssh_host_ed25519_key.pub"
	if strings.Count(boot, marker) != 1 {
		return "", errors.New("바스티온 설치 확인 지점 누락")
	}
	setup := `useradd -m -s /bin/bash certman
cat >/usr/local/sbin/tm-origin-cert <<'ORIGIN'
` + strings.ReplaceAll(certManReceiver, "@DOMAIN@", domain) + `ORIGIN
chmod 700 /usr/local/sbin/tm-origin-cert
printf '%s\n' 'certman ALL=(root) NOPASSWD: /usr/local/sbin/tm-origin-cert ""' >/etc/sudoers.d/tm-origin-cert
chmod 440 /etc/sudoers.d/tm-origin-cert
visudo -cf /etc/sudoers.d/tm-origin-cert
dir=/home/certman/.ssh
install -d -m700 -o certman -g certman "$dir"
printf '%s\n' 'restrict,command="sudo -n /usr/local/sbin/tm-origin-cert" ` + key + `' >"$dir/authorized_keys"
chown certman:certman "$dir/authorized_keys"
restorecon -RF "$dir"
`
	return strings.Replace(boot, marker, setup+marker, 1), nil
}
