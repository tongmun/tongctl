package desk

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestCloudEC2(t *testing.T) {
	s, _ := wizardSession("2\n1\nadmin@example.org\ntm.example.org\n", "", 0)
	c, err := s.chooseMode(t.Context(), "")
	if err != nil || c.cloud != "ec2" || c.mode != "remote" {
		t.Fatal(c, err)
	}
	a := remoteSite{cloud: c.cloud}
	if a.template(edgeRegion) != globalStack {
		t.Fatal("CloudFront WAF")
	}
	var d stackDoc
	if err = json.Unmarshal([]byte(a.template(hostRegion)), &d); err != nil {
		t.Fatal(err)
	}
	d.want(t, "Resources.Bastion.Properties.InstanceType", "t3.large")
	d.want(t, "Resources.Bastion.Properties.BlockDeviceMappings.0.Ebs.VolumeSize", float64(48))
	d.want(t, "Resources.Bastion.Properties.BlockDeviceMappings.0.Ebs.Encrypted", true)
	d.want(t, "Resources.BastionGroup.Properties.SecurityGroupIngress.0.CidrIp.Ref", "HomeCidr")
	d.want(t, "Resources.OriginIngress.Properties.SourceSecurityGroupId.Ref", "CloudFrontSecurityGroupId")
	boot, err := cloudUserData(relayTestPublic(2), "1.2.3.4", c.domain, "Z123456")
	if err != nil || !strings.Contains(boot, "restrict ssh-ed25519") || !strings.Contains(boot, "TONGMUN_HOST_ED25519=") {
		t.Fatal(err)
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write([]byte(boot))
	z.Close()
	if base64.StdEncoding.EncodedLen(b.Len()) > 4096 {
		t.Fatal("CloudFormation parameter too large")
	}
	for _, script := range []string{boot, cloudUnit} {
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEKSWorkerRequirement(t *testing.T) {
	node := func(id, status, group string) obj {
		return obj{
			"metadata": obj{"labels": obj{"eks.amazonaws.com/nodegroup": group}},
			"spec":     obj{"providerID": "aws:///ap-northeast-2a/" + id},
			"status":   obj{"conditions": []obj{{"type": "Ready", "status": status}}},
		}
	}
	first := node("i-00000001", "True", "ours")
	second := node("i-00000002", "True", "ours")
	for i, items := range [][]obj{{first, second}, {first}, {first, first}, {first, second, node("i-00000003", "True", "ours")}, {first, node("i-00000002", "False", "ours")}, {first, node("i-00000002", "True", "foreign")}} {
		raw, _ := json.Marshal(obj{"items": items})
		ids, err := eksWorkers(raw, "ours")
		if (err == nil) != (i == 0) || err == nil && len(ids) != 2 {
			t.Fatalf("case %d: %v", i, err)
		}
	}
}

func TestEKSStack(t *testing.T) {
	a := remoteSite{cloud: "eks"}
	var d stackDoc
	template := a.template(hostRegion)
	if json.Unmarshal([]byte(template), &d) != nil || len(template) > 51200 || a.template(edgeRegion) != globalStack {
		t.Fatal("EKS template")
	}
	d.want(t, "Resources.Cluster.Properties.ResourcesVpcConfig.PublicAccessCidrs.0.Ref", "HomeCidr")
	d.want(t, "Resources.Cluster.Properties.ResourcesVpcConfig.EndpointPrivateAccess", true)
	d.want(t, "Resources.WorkerSSH.Properties.SecurityGroupIngress.0.CidrIp.Ref", "HomeCidr")
	for _, key := range []string{"MinSize", "DesiredSize", "MaxSize"} {
		d.want(t, "Resources.Workers.Properties.ScalingConfig."+key, float64(2))
	}
	d.want(t, "Resources.Workers.Properties.Subnets.1.Ref", "SecondSubnet")
	d.want(t, "Resources.WorkerLaunch.Properties.LaunchTemplateData.MetadataOptions.HttpTokens", "required")
	d.want(t, "Resources.NetworkPolicy.Properties.ConfigurationValues", `{"enableNetworkPolicy":"true"}`)
	d.want(t, "Resources.Volumes.Properties.AddonName", "aws-ebs-csi-driver")
	d.want(t, "Resources.OriginIdentity.Properties.KubernetesGroups.0", "tongmun-origin")
	d.want(t, "Resources.Bastion.Properties.InstanceType", "t3.small")
	boot := workerBoot(relayTestPublic(3))
	raw, err := base64.StdEncoding.DecodeString(boot)
	if err != nil || len(boot) > 4096 || !bytes.Contains(raw, []byte("restrict,command=")) || workerBoot("invalid") != "" {
		t.Fatal("worker boot")
	}
}

func TestEKSObjectsRetryAndConflict(t *testing.T) {
	created := map[string]obj{}
	creates := 0
	s := initSession{run: func(_ context.Context, body []byte, args ...string) ([]byte, error) {
		switch args[0] {
		case "get":
			if args[1] == "storageclasses" {
				return []byte(`{"items":[]}`), nil
			}
			if got := created[args[1]]; got != nil {
				return json.Marshal(got)
			}
			return nil, nil
		case "create":
			var item obj
			if err := json.Unmarshal(body, &item); err != nil {
				t.Fatal(err)
			}
			created[word(item, "kind")] = item
			creates++
			return nil, nil
		}
		t.Fatal("unexpected mutation", args)
		return nil, nil
	}}
	for range 2 {
		if err := s.ensureStorage(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.eksOriginRole(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if creates != 5 {
		t.Fatal(creates)
	}
	stackDoc(created["StorageClass"]).want(t, "reclaimPolicy", "Retain")
	stackDoc(created["StorageClass"]).want(t, "parameters.encrypted", "true")
	stackDoc(created["Role"]).want(t, "metadata.namespace", "gateman")
	stackDoc(created["Role"]).want(t, "rules.0.resourceNames.0", gateClient)
	stackDoc(created["ClusterRole"]).want(t, "rules.0.resourceNames.0", "kube-system")
	created["Role"]["rules"] = []any{}
	if s.eksOriginRole(t.Context()) == nil || creates != 5 {
		t.Fatal("role was adopted")
	}
	s.run = func(_ context.Context, body []byte, args ...string) ([]byte, error) {
		if args[0] != "get" || args[1] != "storageclasses" {
			t.Fatal("conflict", args)
		}
		return []byte(`{"items":[{"metadata":{"name":"existing","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}]}`), nil
	}
	if s.ensureStorage(t.Context()) == nil {
		t.Fatal("default overwritten")
	}
}
