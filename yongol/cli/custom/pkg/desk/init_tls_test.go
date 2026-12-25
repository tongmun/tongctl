package desk

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"testing"
)

func TestInitPrivateRedirect(t *testing.T) {
	inputs, err := makeInputs(wizardLocalAdmin, true)
	if err != nil {
		t.Fatal(err)
	}
	login := inputs["tongmun/tongmun-login"]
	if string(login["TONGMUN_OIDC_REDIRECT_URL"]) != "https://bootstrap.tongmun.invalid/v1/login" ||
		string(login["TONGMUN_OIDC_ALLOWED_EMAILS"]) != wizardLocalAdmin {
		t.Fatal("비공개 설치용 Host 또는 관리자 불일치")
	}
}

func TestNewInitTLS(t *testing.T) {
	data, err := newInitTLS()
	if err != nil || len(data) != 11 {
		t.Fatal("인증서 묶음")
	}
	certs := map[string]*x509.Certificate{}
	for name, pair := range data {
		parsed, err := tls.X509KeyPair(pair["tls.crt"], pair["tls.key"])
		if err != nil || len(parsed.Certificate) != 1 {
			t.Fatal(name)
		}
		cert, err := x509.ParseCertificate(parsed.Certificate[0])
		if err != nil {
			t.Fatal(name)
		}
		for _, seen := range certs {
			if bytes.Equal(cert.RawSubjectPublicKeyInfo, seen.RawSubjectPublicKeyInfo) {
				t.Fatal("서명 키 재사용")
			}
		}
		certs[name] = cert
	}
	for _, id := range []string{"frontman/frontman", "auditman/auditman", "msgman/msgman", "tongmun/tongmun", "tongmun/tongmun-delegation"} {
		name := id + "-issuer-ca"
		ca := certs[name]
		if ca == nil || !ca.IsCA || !ca.MaxPathLenZero || ca.CheckSignatureFrom(ca) != nil || len(data[name]) != 2 {
			t.Fatal(name)
		}
	}
	gate := "gateman/gateman-tongmun-tls"
	probe := "tongmun/verify-bootstrap-gate"
	msg := "tongmun/verify-bootstrap-msgman"
	role := "roleman/roleman-tls"
	client := "tongmun/tongmun-roleman-tls"
	pg := "postgres/postgres-server-tls"
	if !bytes.Equal(data[gate]["verify.crt"], data[probe]["tls.crt"]) ||
		!bytes.Equal(data[gate]["ca.crt"], data["tongmun/tongmun-issuer-ca"]["tls.crt"]) || len(data[gate]) != 5 {
		t.Fatal("검증 Job 신뢰 연결")
	}
	if c := certs[client]; c == nil || c.Subject.CommonName != "tongmun" || len(c.DNSNames) != 1 || c.DNSNames[0] != "tongmun" {
		t.Fatal("통문 신원")
	}
	for _, id := range []string{probe, msg} {
		c := certs[id]
		if c == nil || len(c.URIs) != 1 || c.URIs[0].String() != "spiffe://tongmun.com/ns/tongmun/sa/verify-bootstrap" {
			t.Fatal(id)
		}
	}
	roots := map[string][]byte{pg: data[pg]["ca.crt"], gate: data[probe]["ca.crt"], role: data[client]["ca.crt"], client: data[role]["ca.crt"], probe: data[gate]["verify-ca.crt"], msg: data[msg]["ca.crt"]}
	dns := map[string]string{pg: "postgres.postgres.svc", gate: "gateman-tongmun.gateman.svc", role: "roleman.roleman.svc"}
	for id, root := range roots {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(root) {
			t.Fatal(id)
		}
		for leaf := range roots {
			for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
				_, err := certs[leaf].Verify(x509.VerifyOptions{Roots: pool, DNSName: dns[leaf], KeyUsages: []x509.ExtKeyUsage{usage}})
				want := id == leaf && ((dns[leaf] != "") == (usage == x509.ExtKeyUsageServerAuth))
				if (err == nil) != want {
					t.Fatal("신뢰 경계", id, leaf, usage)
				}
			}
		}
	}
}
