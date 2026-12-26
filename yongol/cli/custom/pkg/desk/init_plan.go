package desk

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// init에는 폐쇄된 목록만 둔다. 별도 토문은 TRMan이 관리한다.
var initComponents = []string{"postgres", "cert-manager", "trust", "msgman", "roleman", "tongmun", "trman", "frontman", "gateman", "auditman"}

type obj = map[string]any

func child(m obj, path ...string) obj {
	for _, k := range path {
		m, _ = m[k].(obj)
	}
	return m
}
func word(m obj, k string) string { s, _ := m[k].(string); return s }
func array(m obj, k string) []any { v, _ := m[k].([]any); return v }
func object(v any) obj            { m, _ := v.(obj); return m }

type installResource struct {
	part, kind, ns, name string
	data                 obj
	phase                int
}

func (r installResource) label() string { return strings.TrimPrefix(r.ns+"/"+r.kind+"/"+r.name, "/") }

var initNames = regexp.MustCompile("^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$")
var resourceKinds = map[string]string{
	"Namespace": "v1", "ServiceAccount": "v1", "ConfigMap": "v1", "PersistentVolumeClaim": "v1", "Service": "v1",
	"NetworkPolicy": "networking.k8s.io/v1", "Deployment": "apps/v1", "StatefulSet": "apps/v1", "Job": "batch/v1",
	"Certificate": "cert-manager.io/v1", "Issuer": "cert-manager.io/v1",
	"Role": "rbac.authorization.k8s.io/v1", "RoleBinding": "rbac.authorization.k8s.io/v1",
	"ClusterRole": "rbac.authorization.k8s.io/v1", "ClusterRoleBinding": "rbac.authorization.k8s.io/v1",
	"CustomResourceDefinition":  "apiextensions.k8s.io/v1",
	"ValidatingAdmissionPolicy": "admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicyBinding": "admissionregistration.k8s.io/v1",
	"ValidatingWebhookConfiguration": "admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration": "admissionregistration.k8s.io/v1",
}

// cert-manager v1.22.0의 공식 RBAC 이름만 콜론 예외로 다룬다.
// 일반 자원 이름이나 Secret 참조의 검사는 완화하지 않는다.
func (r installResource) officialCertRBAC() bool {
	if r.part != "cert-manager" {
		return false
	}
	switch r.kind {
	case "ClusterRole", "ClusterRoleBinding":
		return r.ns == "" && (r.name == "cert-manager-controller-approve:cert-manager-io" || r.name == "cert-manager-webhook:subjectaccessreviews")
	case "Role", "RoleBinding":
		return r.ns == "cert-manager" && r.name == "cert-manager-webhook:dynamic-serving" ||
			r.ns == "kube-system" && (r.name == "cert-manager-cainjector:leaderelection" || r.name == "cert-manager:leaderelection")
	}
	return false
}
func (r installResource) scoped() bool {
	if (!initNames.MatchString(r.name) && !r.officialCertRBAC()) || len(r.name) > 253 || resourceKinds[r.kind] == "" || resourceKinds[r.kind] != word(r.data, "apiVersion") {
		return false
	}
	cert := r.part == "cert-manager"
	trust := r.part == "trust"
	switch r.kind {
	case "Namespace":
		return r.ns == "" && r.name == r.part && !trust
	case "ClusterRole", "ClusterRoleBinding", "ValidatingWebhookConfiguration", "MutatingWebhookConfiguration":
		return cert && r.ns == "" && strings.HasPrefix(r.name, "cert-manager")
	case "CustomResourceDefinition":
		return cert && r.ns == "" && strings.HasSuffix(r.name, ".cert-manager.io")
	case "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding":
		return (trust || r.part == "trman") && r.ns == "" && (strings.HasPrefix(r.name, "trust-bootstrap") || strings.HasPrefix(r.name, "trman"))
	case "Role", "RoleBinding":
		return cert && (r.ns == "cert-manager" || r.ns == "kube-system") || trust && (r.ns == "tongmun" || r.ns == "trman") || r.part == "trman" && r.ns == "trman"
	}
	if trust {
		return r.ns == "tongmun" || r.ns == "trman"
	}
	return r.ns == r.part
}
func (r installResource) private() error {
	spec := child(r.data, "spec")
	if child(r.data, "metadata")["ownerReferences"] != nil {
		return errors.New("상태나 소유자 참조가 포함된 입력")
	}
	switch r.kind {
	case "Service":
		if !slices.Contains([]string{"", "ClusterIP"}, word(spec, "type")) || spec["externalIPs"] != nil || spec["loadBalancerIP"] != nil {
			return errors.New("ClusterIP만 허용")
		}
		for _, v := range array(spec, "ports") {
			if object(v)["nodePort"] != nil {
				return errors.New("nodePort 금지")
			}
		}
	case "PersistentVolumeClaim":
		if spec["storageClassName"] != nil || spec["volumeName"] != nil {
			return errors.New("고정 스토리지 클래스나 볼륨 금지")
		}
	case "Issuer":
		if len(spec) != 1 || !initNames.MatchString(word(child(spec, "ca"), "secretName")) {
			return errors.New("기존 CA 참조가 필요함")
		}
	case "Certificate":
		if !initNames.MatchString(word(spec, "secretName")) || spec["isCA"] == true || word(child(spec, "issuerRef"), "name") == "" || !slices.Contains([]string{"", "Issuer"}, word(child(spec, "issuerRef"), "kind")) {
			return errors.New("네임스페이스 Issuer와 대상 Secret 필요")
		}
	case "Deployment", "StatefulSet", "Job":
		return r.workload()
	}
	return nil
}
func (r installResource) workload() error {
	spec := child(r.data, "spec")
	pod := child(spec, "template", "spec")
	containers := array(pod, "containers")
	if len(containers) != 1 || len(array(pod, "initContainers")) > 0 || len(array(pod, "ephemeralContainers")) > 0 {
		return errors.New("승인된 단일 컨테이너 필요")
	}
	if pod["hostNetwork"] == true || pod["hostPID"] == true || pod["hostIPC"] == true || pod["nodeName"] != nil {
		return errors.New("호스트 공유 금지")
	}
	for _, v := range array(pod, "volumes") {
		if object(v)["hostPath"] != nil {
			return errors.New("hostPath 금지")
		}
	}
	c := object(containers[0])
	for _, v := range array(c, "ports") {
		if object(v)["hostPort"] != nil {
			return errors.New("hostPort 금지")
		}
	}
	sc := child(c, "securityContext")
	if sc["runAsNonRoot"] == false || sc["runAsNonRoot"] != true && child(pod, "securityContext")["runAsNonRoot"] != true {
		return errors.New("runAsNonRoot 필요")
	}
	for _, field := range []string{"requests", "limits"} {
		values := child(c, "resources", field)
		if word(values, "cpu") == "" || word(values, "memory") == "" {
			return fmt.Errorf("resources.%s CPU·메모리 필요", field)
		}
	}
	if sc["privileged"] == true || sc["allowPrivilegeEscalation"] == true || sc["runAsUser"] == json.Number("0") || child(pod, "securityContext")["runAsUser"] == json.Number("0") {
		return errors.New("특권 또는 루트 실행 금지")
	}
	if r.kind == "Job" {
		if r.part == "trust" && r.ns == "tongmun" && (r.name == "trust-bootstrap" || r.name == "verify-bootstrap") || r.part == "msgman" && r.name == "sql-bootstrap" {
			return nil
		}
		return errors.New("승인된 설치 작업이 아님")
	}
	if spec["replicas"] != json.Number("1") || len(child(c, "readinessProbe")) == 0 {
		return errors.New("복제본 1개와 readinessProbe 필요")
	}
	if r.kind == "StatefulSet" && r.part == "postgres" && r.name == "postgres" {
		return nil
	}
	if r.kind != "Deployment" {
		return errors.New("PostgreSQL 이외의 StatefulSet 금지")
	}
	if r.part == "cert-manager" && slices.Contains([]string{"cert-manager", "cert-manager-cainjector", "cert-manager-webhook"}, r.name) {
		return nil
	}
	if (slices.Contains(initComponents[3:], r.part) || r.part == "certman") && r.name == appName(r.part) {
		return nil
	}
	return errors.New("필수 서비스 이름 불일치")
}
func appName(part string) string {
	if part == "gateman" {
		return "gateman-tongmun"
	}
	return part
}
func (r installResource) order() int {
	switch r.kind {
	case "Namespace":
		return 0
	case "CustomResourceDefinition":
		return 1
	case "ValidatingAdmissionPolicy":
		return 2
	case "ValidatingAdmissionPolicyBinding":
		return 3
	case "RoleBinding", "ClusterRoleBinding":
		return 6
	case "Issuer":
		return 8
	case "Certificate":
		return 9
	case "StatefulSet":
		return 7
	case "Deployment":
		if r.part == "cert-manager" {
			return 7
		}
		return 12
	case "Job":
		return map[string]int{"trust-bootstrap": 10, "sql-bootstrap": 11, "verify-bootstrap": 13}[r.name]
	case "Service", "NetworkPolicy", "Role", "ClusterRole", "ServiceAccount", "ConfigMap", "PersistentVolumeClaim":
		return 5
	}
	return 6
}
func initPlan(b *initBundle, admin string) ([]installResource, error) {
	var resources []installResource
	included := map[string]bool{}
	targets := map[string]bool{}
	for _, part := range b.Parts {
		for i, o := range part.Items {
			meta := child(o, "metadata")
			r := installResource{part: part.Name, kind: word(o, "kind"), name: word(meta, "name"), ns: word(meta, "namespace"), data: o}
			if o["status"] != nil || !r.scoped() {
				return nil, fmt.Errorf("%s/k8s/init.json items[%d] 자원 종류·이름·네임스페이스 확인 필요", part.Name, i)
			}
			if err := r.private(); err != nil {
				return nil, fmt.Errorf("%s: %w", r.label(), err)
			}
			if r.kind == "Deployment" && (part.Name == "tongmun" || part.Name == "roleman") {
				if err := validateRoleDeployment(r); err != nil {
					return nil, fmt.Errorf("%s: %w", r.label(), err)
				}
			}
			if part.Name == "roleman" && r.kind == "Service" {
				port := map[string]string{"roleman": "8443", "roleman-web": "8080"}[r.name]
				ports := array(child(o, "spec"), "ports")
				if port == "" || len(ports) != 1 || fmt.Sprint(object(ports[0])["port"]) != port {
					return nil, fmt.Errorf("%s: 인가 8443·관리 8080 서비스 확인 필요", r.label())
				}
			}
			if r.kind == "Certificate" {
				target := r.ns + "/" + word(child(o, "spec"), "secretName")
				if targets[target] {
					return nil, fmt.Errorf("%s: 인증서 대상 중복", r.label())
				}
				targets[target] = true
			}
			included[r.label()] = true
			r.phase = r.order()
			if r.kind == "Job" && r.name == "trust-bootstrap" {
				c := object(array(child(o, "spec", "template", "spec"), "containers")[0])
				env := array(c, "env")
				for _, entry := range env {
					if word(object(entry), "name") == "TONGMUN_INIT_ADMIN" {
						return nil, errors.New("trust-bootstrap 관리자 주입값 중복")
					}
				}
				c["env"] = append(env, obj{"name": "TONGMUN_INIT_ADMIN", "value": admin})
			}
			if r.kind == "Job" && r.name == "verify-bootstrap" {
				var nonce [8]byte
				rand.Read(nonce[:])
				r.name += "-" + hex.EncodeToString(nonce[:])
				meta["name"] = r.name
			}
			resources = append(resources, r)
		}
	}
	need := []string{"roleman/Service/roleman", "roleman/Service/roleman-web", "postgres/StatefulSet/postgres", "cert-manager/Deployment/cert-manager", "cert-manager/Deployment/cert-manager-cainjector", "cert-manager/Deployment/cert-manager-webhook", "tongmun/Job/trust-bootstrap", "msgman/Job/sql-bootstrap", "tongmun/Job/verify-bootstrap"}
	names := withCertMan(initComponents, b.hasCertMan())
	for _, name := range names {
		if name != "trust" {
			need = append(need, "Namespace/"+name)
		}
	}
	for _, name := range names[3:] {
		need = append(need, name+"/Deployment/"+appName(name))
	}
	var absent []string
	for _, key := range need {
		if !included[key] {
			absent = append(absent, key)
		}
	}
	if len(absent) > 0 {
		return nil, fmt.Errorf("설치 필수 자원 누락: %s", strings.Join(absent, ", "))
	}
	slices.SortStableFunc(resources, func(a, b installResource) int { return a.phase - b.phase })
	return resources, nil
}
