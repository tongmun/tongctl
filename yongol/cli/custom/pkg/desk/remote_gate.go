package desk

import (
	"bytes"
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

const (
	gatePrivate = "gateman-tongmun"
	gateRemote  = "gateman-remote"
	gateClient  = "gateman-remote-client"
)

var gateDeployment = installResource{part: "gateman", ns: "gateman", kind: "Deployment", name: gatePrivate}
var errGatePlan = errors.New("GateMan의 비공개 설치 구성, 인증 또는 대상 도메인이 일치하지 않습니다")

// 기존 검증 Job과 서버의 키를 읽지 않는다. 서버 신뢰 루트와 릴레이의
// 공개 인증서만 명시적으로 조회하고 새 클라이언트 개인키는 Secret으로만 보낸다.
func (s *initSession) gatePublic(ctx context.Context, ns, name, key string) ([]byte, error) {
	raw, err := s.call(ctx, nil, "get", "secret", name, "--namespace", ns, "-o", `go-template={{index .data "`+key+`"}}`)
	b, decodeErr := base64.StdEncoding.DecodeString(string(raw))
	if err != nil || decodeErr != nil || len(b) > 16<<10 {
		return nil, errGatePlan
	}
	if _, err := gateCert(b); err != nil {
		return nil, err
	}
	return b, nil
}

func gateCert(data []byte) (*x509.Certificate, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) > 0 || len(block.Headers) != 0 || !bytes.Equal(pem.EncodeToMemory(block), data) {
		return nil, errGatePlan
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	now := time.Now()
	if err != nil || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		return nil, errGatePlan
	}
	return cert, nil
}

func (s *initSession) prepareGate(ctx context.Context, domain string) error {
	id := bootstrapID(s.uid, gateRemote, domain)
	client := inputResource("gateman/" + gateClient)
	cfg := inputResource("ConfigMap/gateman/" + gateRemote)
	hasClient, err := s.inputExists(ctx, client, id)
	if err != nil {
		return err
	}
	hasConfig, err := s.inputExists(ctx, cfg, id)
	if err != nil {
		return err
	}
	if hasConfig && !hasClient {
		return errGatePlan
	}
	serverCA, err := s.gatePublic(ctx, "tongmun", "verify-bootstrap-gate", "ca.crt")
	if err != nil {
		return err
	}
	server, err := s.gatePublic(ctx, "gateman", "gateman-tongmun-tls", "tls.crt")
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	leaf, err := gateCert(server)
	if err != nil || !pool.AppendCertsFromPEM(serverCA) {
		return errGatePlan
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "gateman-tongmun.gateman.svc"}); err != nil {
		return errGatePlan
	}
	if !hasClient {
		now := time.Now().UTC()
		ca, err := newInitAuthority(gateClient, now)
		if err != nil {
			return errGatePlan
		}
		issued, err := issueInitTLS(&x509.Certificate{
			Subject: pkix.Name{CommonName: gateClient}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(1, 0, 0),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true,
		}, ca)
		if err != nil {
			return errGatePlan
		}
		issued.data["ca.crt"] = serverCA
		issued.data["verify-ca.crt"] = ca.data["tls.crt"]
		defer clear(issued.data["tls.key"])
		if err = s.createInput(ctx, client, id, issued.data); err != nil {
			return err
		}
	}
	workerCA, err := s.gatePublic(ctx, "gateman", gateClient, "ca.crt")
	if err != nil || !bytes.Equal(serverCA, workerCA) {
		return errGatePlan
	}
	root, err := s.gatePublic(ctx, "gateman", gateClient, "verify-ca.crt")
	if err != nil {
		return err
	}
	pub, err := s.gatePublic(ctx, "gateman", gateClient, "tls.crt")
	if err != nil {
		return err
	}
	crt, err := gateCert(pub)
	clientRoots := x509.NewCertPool()
	if err != nil || crt.IsCA || crt.Subject.CommonName != gateClient || !clientRoots.AppendCertsFromPEM(root) {
		return errGatePlan
	}
	if _, err = crt.Verify(x509.VerifyOptions{Roots: clientRoots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return errGatePlan
	}
	entry, err := json.Marshal(obj{"mode": "remote", "host": domain, "upstream": "https://tongmun-https.tongmun.svc:8444", "policy": "tongmun"})
	if err != nil {
		return err
	}
	fields := map[string][]byte{"entry.json": entry, "verify-ca.crt": root, "verify.crt": pub}
	if !hasConfig {
		return s.createInput(ctx, cfg, id, fields)
	}
	cm, err := s.get(ctx, cfg)
	if err != nil {
		return err
	}
	for key, val := range fields {
		if word(child(cm, "data"), key) != string(val) {
			return errGatePlan
		}
	}
	return nil
}

// 원본 정책 ConfigMap, TLS·DB Secret, 서비스와 NetworkPolicy는 교체하지 않는다.
// 원격 리스너는 파드 루프백 전용이므로 kubelet은 기존 준비 확인 경로를 사용한다.
func gatePatch(dep obj, domain string, enabled bool) ([]byte, error) {
	if err := gateDeployment.checkCurrent(dep); err != nil {
		return nil, err
	}
	meta := child(dep, "metadata")
	ann := child(meta, "annotations")
	pod := child(dep, "spec", "template", "spec")
	con := object(array(pod, "containers")[0])
	if word(meta, "uid") == "" || word(meta, "resourceVersion") == "" || meta["deletionTimestamp"] != nil ||
		word(con, "name") != "gateman" || !bundleImage.MatchString(word(con, "image")) ||
		pod["automountServiceAccountToken"] != false || word(child(con, "readinessProbe", "httpGet"), "path") != "/readyz" ||
		child(con, "readinessProbe", "httpGet")["port"] != json.Number("8081") {
		return nil, errGatePlan
	}
	idx := -1
	for i, v := range array(pod, "volumes") {
		if word(object(v), "name") == "config" {
			idx = i
		}
	}
	if idx < 0 {
		return nil, errGatePlan
	}
	src := array(child(object(array(pod, "volumes")[idx]), "projected"), "sources")
	if len(src) != 2 || !strings.HasPrefix(word(child(object(src[1]), "configMap"), "name"), "gateman-tongmun-policy-") {
		return nil, errGatePlan
	}
	projection := func(remote bool) obj {
		name := gatePrivate
		items := []any{obj{"key": "entry.json", "path": "entry.json"}}
		if remote {
			name = gateRemote
			for _, key := range []string{"verify-ca.crt", "verify.crt"} {
				items = append(items, obj{"key": key, "path": key})
			}
		}
		return obj{"configMap": obj{"name": name, "items": items}}
	}
	wasRemote := word(ann, modeKey) == "remote"
	if !reflect.DeepEqual(src[0], projection(wasRemote)) || !wasRemote && word(ann, modeKey) != "" && word(ann, modeKey) != "private" {
		return nil, errGatePlan
	}
	if enabled && (!wizardDomain(domain) || domain != strings.ToLower(domain)) || wasRemote && domain != "" && word(ann, domainKey) != domain {
		return nil, errGatePlan
	}
	probe := child(con, "livenessProbe")
	if wasRemote && (word(child(probe, "httpGet"), "path") != "/readyz" || child(probe, "httpGet")["port"] != json.Number("8081")) || !wasRemote && word(child(probe, "tcpSocket"), "port") != "https" {
		return nil, errGatePlan
	}
	if enabled == wasRemote {
		return nil, nil
	}
	ops := []obj{{"op": "test", "path": "/metadata/resourceVersion", "value": word(meta, "resourceVersion")}}
	add := func(path string, val any) { ops = append(ops, obj{"op": "add", "path": path, "value": val}) }
	if ann == nil {
		add("/metadata/annotations", obj{})
	}
	mode := "private"
	live := obj{"tcpSocket": obj{"port": "https"}}
	if enabled {
		mode = "remote"
		live = obj{"httpGet": obj{"path": "/readyz", "port": 8081, "scheme": "HTTP"}}
		add("/metadata/annotations/tongmun.com~1domain", domain)
	} else if ann[domainKey] != nil {
		ops = append(ops, obj{"op": "remove", "path": "/metadata/annotations/tongmun.com~1domain"})
	}
	add("/metadata/annotations/tongmun.com~1mode", mode)
	for k, v := range probe {
		if k != "tcpSocket" && k != "httpGet" {
			live[k] = v
		}
	}
	add("/spec/template/spec/containers/0/livenessProbe", live)
	ops = append(ops, obj{"op": "replace", "path": fmt.Sprintf("/spec/template/spec/volumes/%d/projected/sources/0", idx), "value": projection(enabled)})
	return json.Marshal(ops)
}

func (s *initSession) checkRemoteAuth(ctx context.Context, domain string) error {
	dep, err := s.get(ctx, gatewayResource)
	if err != nil || !workloadReady(dep) || word(child(dep, "metadata", "annotations"), modeKey) != "remote" ||
		word(child(dep, "metadata", "annotations"), domainKey) != domain {
		return errGatePlan
	}
	containers := array(child(dep, "spec", "template", "spec"), "containers")
	if len(containers) != 1 {
		return errGatePlan
	}
	c := object(containers[0])
	from := array(c, "envFrom")
	if word(c, "name") != "tongmun" || len(from) != 1 || word(child(object(from[0]), "secretRef"), "name") != googleSecret {
		return errGatePlan
	}
	found := false
	for _, v := range array(c, "env") {
		switch word(object(v), "name") {
		case "TONGMUN_LOCAL_ADMIN", "TONGMUN_LOCAL_PORT":
			return errGatePlan
		case "TONGMUN_OIDC_ALLOWED_EMAILS":
			ref := child(object(v), "valueFrom", "secretKeyRef")
			if found || word(ref, "name") != googleSecret || word(ref, "key") != "TONGMUN_OIDC_ALLOWED_EMAILS" {
				return errGatePlan
			}
			found = true
		}
	}
	if !found {
		return errGatePlan
	}
	return nil
}

func (s *initSession) setRemoteGate(ctx context.Context, domain string, enabled bool) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if id, e := s.cluster(ctx); e != nil || id != s.uid {
		return errGatePlan
	}
	dep, err := s.get(ctx, gateDeployment)
	if err != nil {
		return err
	}
	patch, err := gatePatch(dep, domain, enabled)
	if err != nil {
		return err
	}
	uid := word(child(dep, "metadata"), "uid")
	if enabled {
		if err = s.checkRemoteAuth(ctx, domain); err != nil {
			return err
		}
		if err = s.prepareGate(ctx, domain); err != nil {
			return err
		}
	}
	if len(patch) != 0 {
		if id, e := s.cluster(ctx); e != nil || id != s.uid {
			return errGatePlan
		}
		if _, err = s.call(ctx, nil, "patch", "deployment", gatePrivate, "--namespace", "gateman", "--type=json", "-p", string(patch), "-o", "name"); err != nil {
			return errors.New("GateMan 릴레이 설정 적용 실패. 배포 상태와 권한을 확인하세요")
		}
	}
	for {
		got, e := s.get(ctx, gateDeployment)
		if e != nil || word(child(got, "metadata"), "uid") != uid {
			return errGatePlan
		}
		pending, e := gatePatch(got, domain, enabled)
		if e != nil || len(pending) != 0 {
			return errGatePlan
		}
		if workloadReady(got) {
			if enabled {
				return s.checkRemoteAuth(ctx, domain)
			}
			return nil
		}
		if sleep(ctx, time.Second) != nil {
			return errors.New("GateMan 전환 준비를 확인하지 못했습니다")
		}
	}
}
