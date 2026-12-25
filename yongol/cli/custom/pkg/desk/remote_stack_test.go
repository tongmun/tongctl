package desk

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type stackDoc map[string]any

func stackForTest(t *testing.T, global bool) stackDoc {
	t.Helper()
	src := remoteStackTemplate(global)
	var doc stackDoc
	if err := json.Unmarshal([]byte(src), &doc); err != nil || len(src) > 51200 {
		t.Fatalf("invalid embedded template (%d bytes): %v", len(src), err)
	}
	for _, r := range doc.at("Resources").(map[string]any) {
		if r.(map[string]any)["Type"] == "AWS::Route53::HostedZone" {
			t.Fatal("must never provision a hosted zone")
		}
	}
	doc.want(t, "Parameters.HostedZoneId.AllowedPattern", "Z[A-Z0-9]+")
	if doc.at("Parameters.HostedZoneId.Default") != nil {
		t.Fatal("zone must be explicitly selected")
	}
	return doc
}

func (d stackDoc) at(path string) any {
	var v any = map[string]any(d)
	for _, key := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}
func (d stackDoc) want(t *testing.T, path string, want any) {
	t.Helper()
	if got := d.at(path); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", path, got, want)
	}
}

func TestRemoteStackRegional(t *testing.T) {
	d := stackForTest(t, false)
	const ec2 = "Resources.Bastion.Properties."
	d.want(t, ec2+"InstanceType", "t4g.nano")
	d.want(t, ec2+"MetadataOptions.HttpTokens", "required")
	d.want(t, ec2+"MetadataOptions.HttpPutResponseHopLimit", float64(1))
	d.want(t, ec2+"BlockDeviceMappings.0.Ebs.Encrypted", true)
	d.want(t, ec2+"NetworkInterfaces.0.AssociatePublicIpAddress", true)
	d.want(t, ec2+"UserData.Ref", "UserData")
	d.want(t, "Parameters.CloudFrontSecurityGroupId.Default", "")
	d.want(t, "Conditions.HasOriginGroup.Fn::Not.0.Fn::Equals.0.Ref", "CloudFrontSecurityGroupId")
	d.want(t, "Conditions.HasOriginGroup.Fn::Not.0.Fn::Equals.1", "")
	cidr := regexp.MustCompile("^" + d.at("Parameters.HomeCidr.AllowedPattern").(string) + "$")
	if !cidr.MatchString("192.0.2.10/32") || cidr.MatchString("0.0.0.0/0") || cidr.MatchString("192.0.2.0/24") {
		t.Fatal("SSH must require one client")
	}
	const ingress = "Resources.BastionGroup.Properties.SecurityGroupIngress"
	d.want(t, ingress, []any{map[string]any{"IpProtocol": "tcp", "FromPort": float64(22), "ToPort": float64(22), "CidrIp": map[string]any{"Ref": "HomeCidr"}}})
	d.want(t, "Resources.OriginIngress.Condition", "HasOriginGroup")
	d.want(t, "Resources.OriginIngress.Properties.SourceSecurityGroupId.Ref", "CloudFrontSecurityGroupId")
	d.want(t, "Resources.OriginIngress.Properties.FromPort", float64(443))
	d.want(t, "Resources.OriginIngress.Properties.ToPort", float64(443))
	d.want(t, "Resources.OriginIngress.Properties.CidrIp", nil)
	d.want(t, "Resources.VpcFlow.Properties.TrafficType", "ALL")
	d.want(t, "Resources.VpcFlow.Properties.ResourceId.Ref", "Network")
	d.want(t, ec2+"IamInstanceProfile.Ref", "AcmeProfile")
	d.want(t, "Resources.AcmeProfile.Properties.Roles.0.Ref", "AcmeRole")
	const policy = "Resources.AcmeRole.Properties.Policies.0.PolicyDocument.Statement."
	d.want(t, policy+"0.Resource.Fn::Sub", "arn:${AWS::Partition}:route53:::hostedzone/${HostedZoneId}")
	const changes = policy + "0.Condition.ForAllValues:StringEquals.route53:ChangeResourceRecordSets"
	d.want(t, changes+"NormalizedRecordNames.0.Fn::Sub", "_acme-challenge.${Domain}")
	d.want(t, changes+"RecordTypes", []any{"TXT"})
	d.want(t, changes+"Actions", []any{"CREATE", "DELETE"})
	for _, k := range []string{"NormalizedRecordNames", "RecordTypes", "Actions"} {
		d.want(t, policy+"0.Condition.Null.route53:ChangeResourceRecordSets"+k, "false")
	}
	d.want(t, policy+"1.Action", "route53:GetChange")
	d.want(t, policy+"2", nil)
}

func TestRemoteStackEdge(t *testing.T) {
	d := stackForTest(t, true)
	d.want(t, "Parameters.AllowExternal.Default", "Closed")
	d.want(t, "Parameters.AllowExternal.AllowedValues", []any{"Closed", "Verify", "Open"})
	d.want(t, "Conditions.VerifyOnly.Fn::Equals", []any{map[string]any{"Ref": "AllowExternal"}, "Verify"})
	d.want(t, "Conditions.Serving.Fn::Or.0.Condition", "VerifyOnly")
	d.want(t, "Conditions.Serving.Fn::Or.1.Fn::Equals", []any{map[string]any{"Ref": "AllowExternal"}, "Open"})
	const acl = "Resources.Access.Properties."
	d.want(t, acl+"DefaultAction.Block", map[string]any{})
	d.want(t, acl+"Rules.0.Priority", float64(0))
	d.want(t, acl+"Rules.0.Action.Block", map[string]any{})
	d.want(t, acl+"Rules.0.Statement.IPSetReferenceStatement.Arn.Fn::GetAtt", []any{"Blocklist", "Arn"})
	d.want(t, acl+"Rules.2", nil)
	const conditional = acl + "Rules.1.Fn::If."
	d.want(t, conditional+"0", "Serving")
	d.want(t, conditional+"2.Ref", "AWS::NoValue")
	d.want(t, conditional+"1.Action.Allow", map[string]any{})
	const clauses = conditional + "1.Statement.AndStatement.Statements."
	d.want(t, clauses+"0.GeoMatchStatement.CountryCodes", []any{"KR"})
	d.want(t, clauses+"1.ByteMatchStatement.FieldToMatch.SingleHeader.Name", "host")
	d.want(t, clauses+"1.ByteMatchStatement.SearchString.Ref", "Domain")
	d.want(t, clauses+"1.ByteMatchStatement.PositionalConstraint", "EXACTLY")
	d.want(t, clauses+"2.Fn::If.0", "VerifyOnly")
	d.want(t, clauses+"2.Fn::If.1.IPSetReferenceStatement.Arn.Fn::GetAtt", []any{"HomeSet", "Arn"})
	d.want(t, clauses+"2.Fn::If.2.Ref", "AWS::NoValue")
	d.want(t, "Resources.HomeSet.Properties.Addresses.0.Ref", "HomeCidr")
	const edge = "Resources.Edge.Properties.DistributionConfig."
	d.want(t, edge+"Enabled.Fn::If", []any{"Serving", true, false})
	d.want(t, edge+"WebACLId.Fn::GetAtt", []any{"Access", "Arn"})
	d.want(t, edge+"Origins.0.VpcOriginConfig.VpcOriginId.Fn::GetAtt", []any{"VpcOrigin", "Id"})
	d.want(t, edge+"Origins.1", nil)
	d.want(t, edge+"DefaultCacheBehavior.ViewerProtocolPolicy", "https-only")
	d.want(t, edge+"DefaultCacheBehavior.CachePolicyId", "4135ea2d-6df8-44a3-9df3-4b5a84be39ad")
	d.want(t, edge+"DefaultCacheBehavior.OriginRequestPolicyId.Ref", "ViewerHeaders")
	d.want(t, "Resources.ViewerHeaders.Properties.OriginRequestPolicyConfig.HeadersConfig.Headers", []any{"CloudFront-Viewer-Address", "CloudFront-Viewer-Country"})
	d.want(t, "Resources.VpcOrigin.Properties.VpcOriginEndpointConfig.OriginProtocolPolicy", "https-only")
	d.want(t, "Resources.Certificate.Properties.DomainValidationOptions.0.HostedZoneId.Ref", "HostedZoneId")
	d.want(t, "Resources.Address.Properties.HostedZoneId.Ref", "HostedZoneId")
	d.want(t, "Resources.Address.Properties.AliasTarget.DNSName.Fn::GetAtt", []any{"Edge", "DomainName"})
}
