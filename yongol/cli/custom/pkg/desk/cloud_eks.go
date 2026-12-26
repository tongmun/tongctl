package desk

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

//go:embed cloud_eks.json
var eksResources []byte

func eksTemplate(doc obj) bool {
	var resources obj
	if json.Unmarshal(eksResources, &resources) != nil {
		return false
	}
	maps.Copy(child(doc, "Resources"), resources)
	child(doc, "Parameters")["WorkerBoot"] = obj{"Type": "String", "MinLength": 4, "MaxLength": 4096, "AllowedPattern": "[A-Za-z0-9+/]+={0,2}"}
	child(doc, "Resources", "Network", "Properties")["CidrBlock"] = "10.0.0.0/16"
	subnet := child(doc, "Resources", "Subnet", "Properties")
	subnet["CidrBlock"] = "10.0.0.0/24"
	subnet["AvailabilityZone"] = obj{"Fn::Select": []any{0, obj{"Fn::GetAZs": ""}}}
	subnet["MapPublicIpOnLaunch"] = true
	child(doc, "Resources", "Bastion", "Properties")["InstanceType"] = "t3.small"
	child(doc, "Outputs")["ClusterName"] = obj{"Value": obj{"Ref": "Cluster"}}
	child(doc, "Outputs")["NodegroupName"] = obj{"Value": obj{"Fn::GetAtt": []string{"Workers", "NodegroupName"}}}
	return true
}

func workerBoot(key string) string {
	if !relayKeyOK(key) {
		return ""
	}
	// 워커 키는 검증된 OCI 이미지를 containerd로 가져오는 명령만 실행한다.
	mime := `MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="TM"

--TM
Content-Type: text/x-shellscript; charset="us-ascii"

#!/bin/bash
set -euo pipefail
umask 077
install -d -m700 -o ec2-user -g ec2-user /home/ec2-user/.ssh
printf '%s\n' 'restrict,command="sudo -n /usr/bin/ctr -n k8s.io images import --local -" ` + key + `' >>/home/ec2-user/.ssh/authorized_keys
chown ec2-user:ec2-user /home/ec2-user/.ssh/authorized_keys
restorecon -RF /home/ec2-user/.ssh
read -r kind pub _ </etc/ssh/ssh_host_ed25519_key.pub
printf '\nTONGMUN_HOST_ED25519=%s %s\n' "$kind" "$pub" >/dev/console
--TM--
`
	return base64.StdEncoding.EncodeToString([]byte(mime))
}

type eksNodeList struct {
	Items []struct {
		Metadata struct {
			Labels            map[string]string
			DeletionTimestamp *string
		}
		Spec struct {
			ProviderID    string
			Unschedulable bool
		}
		Status struct {
			Conditions []struct{ Type, Status string }
		}
	}
}

func eksWorkers(raw []byte, group string) ([]string, error) {
	var nodes eksNodeList
	if group == "" || json.Unmarshal(raw, &nodes) != nil {
		return nil, errors.New("EKS 워커 조회 실패")
	}
	ids := map[string]bool{}
	var result []string
	for _, node := range nodes.Items {
		id := node.Spec.ProviderID[strings.LastIndex(node.Spec.ProviderID, "/")+1:]
		if !eksProvider.MatchString(node.Spec.ProviderID) || !relayInstanceID.MatchString(id) || ids[id] || node.Metadata.Labels["eks.amazonaws.com/nodegroup"] != group {
			return nil, errors.New("전용 EKS 노드 그룹 외의 워커가 있습니다")
		}
		ids[id] = true
		if node.Spec.Unschedulable || node.Metadata.DeletionTimestamp != nil {
			continue
		}
		for _, c := range node.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				result = append(result, id)
				break
			}
		}
	}
	facts := tm.NewContext()
	facts.Set("workers", obj{"size": len(nodes.Items), "ready": len(result)})
	score, _ := policy.CheckingTwoWorkers(facts, nil)
	if score <= 0 {
		return nil, errors.New("지정한 EKS 그룹의 워커 2대가 모두 Ready여야 합니다")
	}
	return result, nil
}

var eksProvider = regexp.MustCompile(`^aws:///ap-northeast-2[a-z]/i-[0-9a-f]+$`)
var eksName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$")

type eksCluster struct {
	Name, Arn, Endpoint, Status string
	CertificateAuthority        struct{ Data string }
	ResourcesVpcConfig          struct {
		VpcId                                       string
		EndpointPrivateAccess, EndpointPublicAccess bool
		PublicAccessCidrs                           []string
	}
}

func (s *initSession) setupEKS(ctx context.Context, binary string) (func(), error) {
	a := s.remote
	name := a.host.output("ClusterName")
	if !eksName.MatchString(name) {
		return nil, errors.New("EKS 스택의 클러스터 이름 누락")
	}
	var cluster eksCluster
	arn := "arn:aws:eks:" + hostRegion + ":" + a.accountID + ":cluster/" + name
	if err := a.read(ctx, &cluster, "eks:DescribeCluster", arn, "eks", "describe-cluster", "--region", hostRegion, "--name", name, "--query", "cluster"); err != nil {
		return nil, err
	}
	vpc := cluster.ResourcesVpcConfig
	if cluster.Arn != arn || cluster.Name != name || cluster.Status != "ACTIVE" || vpc.VpcId != a.host.output("VpcId") || !vpc.EndpointPublicAccess || !vpc.EndpointPrivateAccess || len(vpc.PublicAccessCidrs) != 1 || vpc.PublicAccessCidrs[0] != a.homeIP+"/32" || !strings.HasPrefix(cluster.Endpoint, "https://") || cluster.CertificateAuthority.Data == "" {
		return nil, errors.New("EKS 소유·제어부·관리자 IP 확인 실패")
	}
	// 클러스터 인증 토큰은 AWS CLI가 매번 발급한다. PC의 기본 kubeconfig를 읽거나 덮어쓰지 않는다.
	config := func(profile string) []byte {
		args := []string{"eks", "get-token", "--region", hostRegion, "--cluster-name", name}
		if profile != "" {
			args = append(args, "--profile", profile)
		}
		b, _ := json.Marshal(obj{"kind": "Config", "apiVersion": "v1", "current-context": "tongmun", "contexts": []obj{{"name": "tongmun", "context": obj{"cluster": "tongmun", "user": "tongmun"}}}, "clusters": []obj{{"name": "tongmun", "cluster": obj{"server": cluster.Endpoint, "certificate-authority-data": cluster.CertificateAuthority.Data}}}, "users": []obj{{"name": "tongmun", "user": obj{"exec": obj{"apiVersion": "client.authentication.k8s.io/v1beta1", "command": "aws", "args": args, "interactiveMode": "Never"}}}}})
		return b
	}
	f, err := os.CreateTemp("", "tongctl-eks-*.json")
	if err != nil {
		return nil, err
	}
	cleanup := func() { os.Remove(f.Name()) }
	_, err = f.Write(config(a.profile))
	if e := f.Close(); e != nil || err != nil {
		cleanup()
		return nil, errors.New("EKS 전용 설정 생성 실패")
	}
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()
	s.run = kubeCommand(binary, []string{"--kubeconfig=" + f.Name()}, nil)
	raw, err := s.run(ctx, nil, "get", "nodes", "-o", "json")
	if err != nil {
		return nil, errors.New("EKS 설치 관리자 접속 실패. 클러스터 생성 주체와 kubectl을 확인하세요")
	}
	ids, err := eksWorkers(raw, a.host.output("NodegroupName"))
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		worker, err := a.workerTarget(ctx, id)
		if err != nil {
			return nil, err
		}
		s.cloudHost.workers = append(s.cloudHost.workers, worker)
	}
	if err = s.ensureStorage(ctx); err != nil {
		return nil, err
	}
	h := s.cloudHost
	k, err := os.Open(binary)
	if err != nil {
		return nil, err
	}
	defer k.Close()
	if _, err = h.command(ctx, k, "sudo -n install -m 0700 /dev/stdin /usr/local/bin/kubectl-next && sudo -n mv /usr/local/bin/kubectl-next /usr/local/bin/kubectl"); err != nil {
		return nil, errors.New("EKS 원본 kubectl 배치 실패")
	}
	if _, err = h.command(ctx, bytes.NewReader(config("")), "sudo -n install -m 0600 /dev/stdin /etc/tongmun-eks.json"); err != nil {
		return nil, errors.New("EKS 원본 전용 설정 배치 실패")
	}
	h.kubectl = "/usr/local/bin/kubectl"
	ok = true
	return cleanup, nil
}

func (a *remoteSite) workerTarget(ctx context.Context, id string) (*cloudHost, error) {
	var instance struct{ VpcId, PublicIpAddress, State, Cluster, Group string }
	q := "Reservations[0].Instances[0].{VpcId:VpcId,PublicIpAddress:PublicIpAddress,State:State.Name,Cluster:Tags[?Key=='eks:cluster-name'].Value|[0],Group:Tags[?Key=='eks:nodegroup-name'].Value|[0]}"
	if err := a.read(ctx, &instance, "ec2:DescribeInstances", "*", "ec2", "describe-instances", "--region", hostRegion, "--instance-ids", id, "--query", q); err != nil {
		return nil, err
	}
	if instance.VpcId != a.host.output("VpcId") || instance.State != "running" || instance.Cluster != a.host.output("ClusterName") || instance.Group != a.host.output("NodegroupName") || !relayPublicIP(instance.PublicIpAddress) {
		return nil, errors.New("EKS 워커의 소유와 IP를 확인할 수 없습니다")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	var worker initSession
	for {
		var console string
		if !relayHostKnown(a.owner, a.domain, id) {
			if err := a.read(ctx, &console, "ec2:GetConsoleOutput", "arn:aws:ec2:"+hostRegion+":"+a.accountID+":instance/"+id, "ec2", "get-console-output", "--region", hostRegion, "--instance-id", id, "--latest", "--query", "Output"); err != nil {
				return nil, err
			}
		}
		if err := worker.bindHost(a, id, instance.PublicIpAddress, console); err == nil {
			worker.cloudHost.worker = true
			return worker.cloudHost, nil
		}
		if sleep(ctx, 8*time.Second) != nil {
			return nil, errors.New("EKS 워커 호스트 키 확인 실패")
		}
	}
}

// 별도 설치에서 생성한 자원만 재사용한다. 기본 StorageClass는 교체하지 않는다.
func (s *initSession) ensureEKSObject(ctx context.Context, want obj) error {
	m := child(want, "metadata")
	args := []string{"get", word(want, "kind"), word(m, "name"), "--ignore-not-found", "-o", "json"}
	if ns := word(m, "namespace"); ns != "" {
		args = append(args, "-n", ns)
	}
	raw, err := s.run(ctx, nil, args...)
	if err != nil {
		return errors.New("EKS 설치 자원 확인 실패")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		b, _ := json.Marshal(want)
		if _, err = s.run(ctx, b, "create", "-f", "-", "--validate=strict", "-o", "name"); err != nil {
			return fmt.Errorf("EKS %s 생성 실패", word(want, "kind"))
		}
		return nil
	}
	var got obj
	if json.Unmarshal(raw, &got) != nil || !includes(got, want) || child(got, "metadata")["deletionTimestamp"] != nil || got["aggregationRule"] != nil {
		return errors.New("EKS 기존 자원이 다릅니다. 교체하지 않았습니다")
	}
	return nil
}

func (s *initSession) ensureStorage(ctx context.Context) error {
	raw, err := s.run(ctx, nil, "get", "storageclasses", "-o", "json")
	var list obj
	if err != nil || json.Unmarshal(raw, &list) != nil {
		return errors.New("기본 스토리지 클래스 확인 실패")
	}
	for _, item := range array(list, "items") {
		m := child(object(item), "metadata")
		ann := child(m, "annotations")
		if word(m, "name") != "tongmun-gp3" && (word(ann, "storageclass.kubernetes.io/is-default-class") == "true" || word(ann, "storageclass.beta.kubernetes.io/is-default-class") == "true") {
			return errors.New("기존 기본 스토리지 클래스가 있습니다. EKS gp3 자동 지정 중단")
		}
	}
	return s.ensureEKSObject(ctx, obj{"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": obj{"name": "tongmun-gp3", "annotations": obj{"storageclass.kubernetes.io/is-default-class": "true"}}, "provisioner": "ebs.csi.aws.com", "parameters": obj{"type": "gp3", "encrypted": "true"}, "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Retain"})
}

func (s *initSession) eksOriginRole(ctx context.Context) error {
	for _, cluster := range []bool{false, true} {
		kind := "Role"
		m := obj{"name": "tongmun-origin", "namespace": "gateman"}
		rules := []any{
			obj{"apiGroups": []any{""}, "resources": []any{"secrets"}, "resourceNames": []any{gateClient}, "verbs": []any{"get"}},
			obj{"apiGroups": []any{"apps"}, "resources": []any{"deployments"}, "resourceNames": []any{gatePrivate}, "verbs": []any{"get"}},
			obj{"apiGroups": []any{""}, "resources": []any{"pods"}, "verbs": []any{"get", "list", "watch"}},
			obj{"apiGroups": []any{""}, "resources": []any{"pods/portforward"}, "verbs": []any{"create", "get"}},
		}
		if cluster {
			kind = "ClusterRole"
			delete(m, "namespace")
			rules = []any{obj{"apiGroups": []any{""}, "resources": []any{"namespaces"}, "resourceNames": []any{"kube-system"}, "verbs": []any{"get"}}}
		}
		const group = "rbac.authorization.k8s.io"
		if err := s.ensureEKSObject(ctx, obj{"apiVersion": group + "/v1", "kind": kind, "metadata": m, "rules": rules}); err != nil {
			return err
		}
		if err := s.ensureEKSObject(ctx, obj{"apiVersion": group + "/v1", "kind": kind + "Binding", "metadata": m, "roleRef": obj{"apiGroup": group, "kind": kind, "name": "tongmun-origin"}, "subjects": []any{obj{"kind": "Group", "apiGroup": group, "name": "tongmun-origin"}}}); err != nil {
			return err
		}
	}
	return nil
}

func eksClient() (string, error) {
	path, err := exec.LookPath("kubectl")
	if err != nil {
		return "", errors.New("고급 2에는 Linux amd64 kubectl이 필요합니다. 로컬 클러스터 설정은 사용하지 않습니다")
	}
	return path, nil
}
