package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type cloudHost struct {
	ssh     []string
	kubectl string
	workers []*cloudHost
	worker  bool
}
type cloudRelease struct {
	bundle   *initBundle
	archives []imageAsset
}

func (r cloudRelease) resolve(context.Context) (*initBundle, []imageAsset, error) {
	return r.bundle, r.archives, nil
}

func (s *initSession) installCloud(ctx context.Context, o options) (err error) {
	a := s.remote
	if a == nil || (a.cloud != "ec2" && a.cloud != "eks") || runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("고급 AWS 설치는 Linux amd64에서 실행하세요")
	}
	// 신규 클러스터의 UID가 나오기 전부터 계정·구성·도메인과 관리자에 소유권을 묶는다.
	if err = a.inventory(ctx, bootstrapID(a.cloud, s.admin, a.accountID)); err != nil {
		return err
	}
	fmt.Fprintln(s.out, "AWS 변경 전 공식 설치 묶음과 이미지 서명을 검증합니다.")
	bundle, archives, err := newCatalog().resolve(ctx)
	if err != nil {
		return err
	}
	if len(archives) == 0 {
		return errImageLayout
	}
	if _, err = fetchImages(ctx, archives); err != nil {
		return err
	}
	var installer []byte
	var client string
	if a.cloud == "eks" {
		client, err = eksClient()
		if err != nil {
			return err
		}
	} else if a.host.StackId == "" {
		installer, err = fetchInstaller(ctx, http.DefaultTransport, installerSHA256)
		if err != nil {
			return err
		}
	}
	if err = a.approve(ctx, s); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			fmt.Fprintln(s.out, "같은 구성·관리자·도메인·AWS 계정으로 tongctl init을 재실행하세요. 스택은 보존되며 중단 중에도 AWS 비용이 발생합니다.")
		}
	}()
	if err = a.provision(ctx, a.owner); err != nil {
		return err
	}
	if err = a.connect(ctx, s); err != nil {
		return err
	}
	if a.cloud == "eks" {
		cleanup, e := s.setupEKS(ctx, client)
		if e != nil {
			return e
		}
		defer cleanup()
	} else {
		if err = s.cloudHost.setup(ctx, installer); err != nil {
			return err
		}
		s.run = s.cloudHost.run
	}
	if err = s.prepareInstall(ctx, o, cloudRelease{bundle, archives}); err != nil {
		return err
	}
	return s.activate(ctx, s.choice, true)
}

func (a *remoteSite) explainCloud(out io.Writer, action string) {
	if a.cloud == "eks" {
		fmt.Fprintf(out, "%s    %s · 서울 EKS 제어부·관리형 t3.large 워커 2대, 원본 t3.small 1대, 2개 AZ·VPC·공인 IPv4 3개, 암호화 gp3 48 GiB씩 및 PVC, VPC CNI·EBS CSI·Pod Identity, IAM 역할·CloudWatch 로그. 클러스터 생성자가 설치 관리자이며 원본 역할은 GateMan 중계와 kube-system 식별용입니다. EKS API는 외부에서 관리자 IP만 허용합니다.\n", action, a.stackName(hostRegion))
	} else {
		fmt.Fprintf(out, "%s    %s · 서울 VPC·라우팅·보안 그룹, EC2 t3.large 1대(k3s·HTTPS 원본), 암호화 EBS gp3 48 GiB, 공인 IPv4, VPC Flow Logs·CloudWatch, DNS 검증과 로그용 IAM 역할\n", action, a.stackName(hostRegion))
	}
	fmt.Fprintln(out, "이 PC에 저장하는 전용 SSH 키로 인스턴스 관리자 권한을 사용합니다. 인스턴스에서 GateMan 중계가 부팅 시 자동 실행됩니다. EC2·EBS·IPv4·로그·WAF·전송량 요금 https://calculator.aws/")
}

func (a *remoteSite) template(region string) string {
	if region == edgeRegion {
		return a.web.template()
	}
	if a.cloud == "" && !a.certMan {
		return remoteStackTemplate(region == edgeRegion)
	}
	var doc obj
	if json.Unmarshal([]byte(regionalStack), &doc) != nil {
		return ""
	}
	if a.certMan {
		child(doc, "Parameters")["OriginData"] = obj{"Type": "String", "MaxLength": 4096, "AllowedPattern": "[A-Za-z0-9+/]*={0,2}"}
		child(doc, "Resources", "Bastion", "Properties")["UserData"] = obj{"Fn::Join": []any{"", []obj{{"Ref": "UserData"}, {"Ref": "OriginData"}}}}
		data, _ := json.Marshal(doc)
		return string(data)
	}
	child(doc, "Parameters", "ImageId")["Description"] = "Amazon Linux 2023 x86_64 AMI"
	host := child(doc, "Resources", "Bastion", "Properties")
	host["InstanceType"] = "t3.large"
	child(object(array(host, "BlockDeviceMappings")[0]), "Ebs")["VolumeSize"] = 48
	if a.cloud == "eks" && !eksTemplate(doc) {
		return ""
	}
	data, _ := json.Marshal(doc)
	return string(data)
}

func cloudUserData(key, ip, domain, zone string) (string, error) {
	if !relayKeyOK(key) || !relayPublicIP(ip) {
		return "", errors.New("원격 관리 키 또는 관리자 IPv4 오류")
	}
	proxy, err := relayProxySetup(domain, zone)
	if err != nil {
		return "", err
	}
	return `#!/bin/bash
set -euo pipefail
umask 077
install -d -m700 -o ec2-user -g ec2-user /home/ec2-user/.ssh
printf '%s\n' 'restrict ` + key + `' >>/home/ec2-user/.ssh/authorized_keys
chown ec2-user:ec2-user /home/ec2-user/.ssh/authorized_keys
restorecon -RF /home/ec2-user/.ssh
` + proxy + `
read -r kind pub _ </etc/ssh/ssh_host_ed25519_key.pub
test "$kind" = ssh-ed25519
printf '\nTONGMUN_HOST_ED25519=%s %s\n' "$kind" "$pub" >/dev/console
`, nil
}

func (s *initSession) bindHost(a *remoteSite, id, ip, console string) error {
	dir, err := relayDir(a.owner, a.domain)
	if err != nil {
		return err
	}
	known, err := relayHostPin(dir, id, console)
	if err != nil {
		return err
	}
	key := filepath.Join(dir, "identity")
	if info, e := os.Lstat(key); e != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("기존 인스턴스의 전용 SSH 키를 확인하세요")
	}
	s.cloudHost = &cloudHost{kubectl: "/usr/local/bin/k3s kubectl", ssh: []string{"-4", "-T", "-F", "/dev/null", "-i", key, "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "StrictHostKeyChecking=yes", "-o", "GlobalKnownHostsFile=/dev/null", "-o", "UpdateHostKeys=no", "-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "HostKeyAlias=" + id, "-o", "UserKnownHostsFile=" + known, "-o", "ConnectTimeout=10", "ec2-user@" + ip}}
	return nil
}

func (h *cloudHost) command(ctx context.Context, in io.Reader, cmd string) ([]byte, error) {
	command := exec.CommandContext(ctx, "ssh", append(h.ssh, cmd)...)
	command.Stdin = in
	return command.Output()
}

func (h *cloudHost) run(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	cmd := "sudo -n " + h.kubectl
	for _, arg := range args {
		cmd += " '" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
	}
	return h.command(ctx, bytes.NewReader(input), cmd)
}

func (h *cloudHost) setup(ctx context.Context, installer []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	status, err := h.command(ctx, nil, "if sudo -n test -f /etc/rancher/k3s/k3s.yaml; then echo installed; elif sudo -n test ! -e /usr/local/bin/k3s && sudo -n test ! -e /var/lib/rancher/k3s; then echo empty; fi")
	if err != nil {
		return errors.New("EC2 전용 SSH와 인스턴스 접근 IP를 확인하세요")
	}
	switch strings.TrimSpace(string(status)) {
	case "empty":
		if len(installer) == 0 {
			installer, err = fetchInstaller(ctx, http.DefaultTransport, installerSHA256)
			if err != nil {
				return err
			}
		}
		if _, err = h.command(ctx, bytes.NewReader(installer), "sudo -n env INSTALL_K3S_SKIP_SELINUX_RPM=true /bin/sh -s - server --disable=traefik --disable=servicelb --node-name=tongmun"); err != nil {
			return errors.New("EC2 k3s 설치 중단. 기존 파일과 서비스 상태를 확인하세요")
		}
	case "installed":
	default:
		return errors.New("EC2의 불완전한 k3s 설치를 자동 교체하지 않습니다")
	}
	if _, err = h.command(ctx, nil, "sudo -n "+h.kubectl+" wait --for=condition=Ready node/tongmun --timeout=180s"); err != nil {
		return errors.New("EC2 k3s 노드 준비 실패")
	}
	return nil
}

func (h *cloudHost) importImages(ctx context.Context, files []string) error {
	if len(h.workers) > 0 {
		for _, worker := range h.workers {
			if err := worker.importImages(ctx, files); err != nil {
				return err
			}
		}
		return nil
	}
	for i, path := range files {
		f, err := openImage(ctx, path, 0)
		if err != nil {
			return err
		}
		child, cancel := context.WithTimeout(ctx, 10*time.Minute)
		cmd := "sudo -n /usr/local/bin/k3s ctr -n k8s.io images import --local -"
		if h.worker {
			cmd = "sudo -n /usr/bin/ctr -n k8s.io images import --local -"
		}
		_, err = h.command(child, f, cmd)
		cancel()
		f.Close()
		if err != nil {
			return fmt.Errorf("EC2에 설치 이미지 %d 가져오기 실패", i+1)
		}
	}
	return nil
}
