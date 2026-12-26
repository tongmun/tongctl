package desk

import (
	"bytes"
	"compress/gzip"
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
