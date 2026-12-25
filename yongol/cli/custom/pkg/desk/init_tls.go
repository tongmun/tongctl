package desk

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net/url"
	"time"
)

// newInitTLS는 빈 설치용 신뢰 자료를 메모리에만 만든다.
// 기존 Secret을 교체하거나 누락된 신뢰 영역만 다시 만드는 용도로 쓰지 않는다.
func newInitTLS() (map[string]map[string][]byte, error) {
	now := time.Now().UTC()
	out := make(map[string]map[string][]byte)
	fail := errors.New("설치용 TLS 인증서 생성 실패")
	for _, ns := range []string{"frontman", "auditman", "msgman", "tongmun", "tongmun-delegation"} {
		scope := ns
		if ns == "tongmun-delegation" {
			scope = "tongmun"
		}
		ca, err := newInitAuthority(ns, now)
		if err != nil {
			return nil, fail
		}
		out[scope+"/"+ns+"-issuer-ca"] = ca.data
	}
	// 독립적인 서명 키로 각 연결 방향을 분리한다. 일회 발급 CA의 개인 키는 반환하지 않는다.
	for _, p := range []struct {
		name, serverDNS, clientDNS string
	}{
		{"postgres/postgres-server-tls", "postgres.postgres.svc", ""},
		{"gateman/gateman-tongmun-tls", "gateman-tongmun.gateman.svc", ""},
		{"roleman/roleman-tls", "roleman.roleman.svc", ""},
		{"tongmun/tongmun-roleman-tls", "", "tongmun"},
		{"tongmun/verify-bootstrap-gate", "", ""},
		{"tongmun/verify-bootstrap-msgman", "", ""},
	} {
		ca, err := newInitAuthority(p.name, now)
		if err != nil {
			return nil, fail
		}
		leaf := &x509.Certificate{NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
		switch {
		case p.serverDNS != "":
			leaf.Subject.CommonName = p.serverDNS
			leaf.DNSNames = []string{p.serverDNS}
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		case p.clientDNS != "":
			leaf.Subject.CommonName = p.clientDNS
			leaf.DNSNames = []string{p.clientDNS}
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		default:
			leaf.Subject.CommonName = "verify-bootstrap"
			leaf.URIs = []*url.URL{{Scheme: "spiffe", Host: "tongmun.com", Path: "/ns/tongmun/sa/verify-bootstrap"}}
			leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		issued, err := issueInitTLS(leaf, ca)
		if err != nil {
			return nil, fail
		}
		issued.data["ca.crt"] = ca.data["tls.crt"]
		out[p.name] = issued.data
	}
	// ca.crt는 각 리스너 또는 클라이언트가 상대편을 확인할 때 사용한다.
	gate, probe := out["gateman/gateman-tongmun-tls"], out["tongmun/verify-bootstrap-gate"]
	gate["verify-ca.crt"], gate["verify.crt"] = probe["ca.crt"], probe["tls.crt"]
	probe["ca.crt"] = gate["ca.crt"]
	gate["ca.crt"] = out["tongmun/tongmun-issuer-ca"]["tls.crt"]
	role, client := out["roleman/roleman-tls"], out["tongmun/tongmun-roleman-tls"]
	role["ca.crt"], client["ca.crt"] = client["ca.crt"], role["ca.crt"]
	return out, nil
}

type initKeyPair struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	data map[string][]byte
}

func newInitAuthority(name string, now time.Time) (*initKeyPair, error) {
	return issueInitTLS(&x509.Certificate{
		Subject:   pkix.Name{CommonName: "tongmun init " + name},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		IsCA:     true, BasicConstraintsValid: true, MaxPathLenZero: true,
	}, nil)
}

func issueInitTLS(template *x509.Certificate, ca *initKeyPair) (*initKeyPair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	parent, signer := template, key
	if ca != nil {
		parent, signer = ca.cert, ca.key
	}
	// SerialNumber를 지정하지 않아 crypto/x509에서 난수로 발급한다.
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &initKeyPair{cert: cert, key: key, data: map[string][]byte{
		"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}),
	}}, nil
}
