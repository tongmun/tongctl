package desk

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 실제 계정 및 클러스터 없이 최초 설치·재개·새 도메인 점검 순서를 검증한다.
func TestRemoteZoneBeforeSetup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux CLI")
	}
	dir := t.TempDir()
	const fake = `#!/bin/sh
case "$2" in
 get-caller-identity) echo '{"Account":"123456789012"}' ;;
 list-hosted-zones)
  if [ "$DENIED" = "yes" ]; then echo AccessDenied >&2; exit 1; fi
  echo '[]' ;;
 *) exit 123 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, option := range []string{"1", "2", "3"} {
		for _, access := range []string{"yes", "no"} {
			t.Setenv("DENIED", access)
			var out bytes.Buffer
			d := desk{out: &out, in: strings.NewReader("2\n" + option + "\nadmin@example.com\njw.tongmun.com\n\n")}
			err := initialize(t.Context(), d, options{})
			if err == nil || strings.Contains(strings.ReplaceAll(out.String(), "인스턴스에 k3s 설치", ""), "k3s") || strings.Contains(out.String(), "유료 자원") {
				t.Fatal(err, out.String())
			}
			if access == "yes" {
				if !errors.Is(err, awsDenied) || !strings.Contains(out.String(), "route53:ListHostedZones") {
					t.Fatal(err, out.String())
				}
			} else if !strings.Contains(err.Error(), "공개 호스팅 영역이 없습니다") {
				t.Fatal(err)
			}
		}
	}

}
func TestRemoteApprovalAndDisclosure(t *testing.T) {
	for _, reply := range []string{"", "\n", "n\n", "yes\n"} {
		var out bytes.Buffer
		s := &initSession{desk: desk{out: &out}, uid: "cluster-1", reader: bufio.NewScanner(strings.NewReader("1.2.3.4\n" + reply)), run: func(_ context.Context, _ []byte, args ...string) ([]byte, error) { return []byte("cluster-1"), nil }}
		a := &remoteSite{domain: "jw.tongmun.com", accountID: "123456789012", zone: "Z1", remoteInspection: remoteInspection{out: &out,
			ns: func(_ context.Context, host string) ([]*net.NS, error) {
				if host != "tongmun.com." {
					t.Fatal(host)
				}
				return []*net.NS{{Host: "ns.example.org."}}, nil
			},
			run: func(_ context.Context, args ...string) ([]byte, error) {
				if reply != "yes\n" {
					t.Fatal("unexpected action before approval", args)
				}
				switch args[1] {
				case "get-caller-identity":
					return []byte(`{"Account":"123456789012"}`), nil
				case "list-hosted-zones":
					return []byte(`[{"Id":"/hostedzone/Z1","Name":"tongmun.com."}]`), nil
				case "get-hosted-zone":
					return []byte(`["ns.example.org"]`), nil
				case "list-resource-record-sets":
					return []byte("[]"), nil
				}
				t.Fatal(args)
				return nil, nil
			}}}
		err := a.approve(t.Context(), s)
		if a.approved != (reply == "yes\n") || (err == nil) != a.approved {
			t.Fatal(reply, err)
		}
		for _, v := range []string{"신규 생성", "공인 IPv4", "월 유지비", "EBS", "VPC Flow Logs", "WAF", "약관", "도메인 구매와 호스팅 영역 생성 없음"} {
			if !strings.Contains(out.String(), v) {
				t.Fatal(out.String())
			}
		}
		if strings.Contains(out.String(), "$") {
			t.Fatal("unexpected numeric estimate")
		}
	}
}

func TestRemoteManagedStackTransitions(t *testing.T) {
	var out bytes.Buffer
	ctx := t.Context()
	site := &remoteSite{domain: "tm.example.org", accountID: "123456789012", profile: "default", zone: "Z1", homeIP: "1.2.3.4", owner: "test"}
	name := site.stackName(edgeRegion)
	arn := "arn:aws:cloudformation:us-east-1:" + site.accountID + ":stack/" + name + "/1"
	state := obj{"StackName": name, "StackId": arn, "StackStatus": "CREATE_COMPLETE", "Tags": []obj{{"Key": "TongmunOwner", "Value": site.owner}}}
	var op []string
	params := map[string]string{}
	site.out = &out
	site.run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[1] {
		case "get-caller-identity":
			return []byte(`{"Account":"123456789012"}`), nil
		case "describe-stacks":
			if len(op) == 0 {
				return nil, awsMissingStack
			}
			return json.Marshal(state)
		case "get-template":
			return []byte(remoteStackTemplate(true)), nil
		default:
			t.Fatal("unexpected", args)
		}
		return nil, nil
	}
	site.write = func(_ context.Context, body []byte, args ...string) ([]byte, error) {
		var input obj
		if json.Unmarshal(body, &input) != nil || args[0] != "cloudformation" || args[len(args)-1] != "file:///dev/stdin" {
			t.Fatal(args)
		}
		if len(op) == 0 {
			if args[1] != "create-stack" || word(input, "TemplateBody") != remoteStackTemplate(true) {
				t.Fatal("create")
			}
		} else if args[1] != "update-stack" || input["UsePreviousTemplate"] != true || input["TemplateBody"] != nil || input["StackName"] != arn {
			t.Fatal("update")
		}
		var fields []obj
		for _, elem := range array(input, "Parameters") {
			p := object(elem)
			key := word(p, "ParameterKey")
			if p["UsePreviousValue"] != true {
				params[key] = word(p, "ParameterValue")
			}
			fields = append(fields, obj{"ParameterKey": key, "ParameterValue": params[key]})
		}
		state["Parameters"] = fields
		op = append(op, params["AllowExternal"])
		return json.Marshal(obj{"StackId": arn})
	}
	initial := map[string]string{"Domain": site.domain, "HostedZoneId": site.zone, "AllowExternal": "Closed"}
	if _, e := site.apply(ctx, edgeRegion, siteStack{}, initial); e == nil || len(op) > 0 {
		t.Fatal("unapproved write")
	}
	site.approved = true
	st, err := site.apply(ctx, edgeRegion, siteStack{}, initial)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := site.apply(ctx, edgeRegion, st, map[string]string{"Domain": "other.example.org"}); e == nil {
		t.Fatal("unsafe replacement")
	}
	for _, level := range []string{"Closed", "Verify", "Open", "Closed"} {
		if level == "Open" {
			if _, e := site.apply(ctx, edgeRegion, st, map[string]string{"AllowExternal": "Open"}); e == nil {
				t.Fatal("no proof")
			}
			site.verified = true
			if _, e := site.apply(ctx, edgeRegion, st, map[string]string{"AllowExternal": "Open"}); e == nil {
				t.Fatal("missing approval")
			}
			site.publicApproved = true
		}
		st, err = site.apply(ctx, edgeRegion, st, map[string]string{"AllowExternal": level})
		if err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(op) != "[Closed Verify Open Closed]" {
		t.Fatal(op)
	}
	site.owner = "different-cluster"
	if _, e := site.stack(ctx, edgeRegion); e == nil {
		t.Fatal("foreign stack accepted")
	}
}

func TestRemoteWAFState(t *testing.T) {
	a := &remoteSite{domain: "tm.example.org"}
	data := []byte(`{"Outputs":[{"OutputKey":"WebACLArn","OutputValue":"acl"},{"OutputKey":"HomeSetArn","OutputValue":"home"},{"OutputKey":"BlocklistArn","OutputValue":"block"}]}`)
	if json.Unmarshal(data, &a.edge) != nil {
		t.Fatal("fixture")
	}
	rule := obj{"Name": "Blocklist", "Action": obj{"Block": obj{}}, "Statement": obj{"IPSetReferenceStatement": obj{"ARN": "block"}}}
	acl := obj{"ARN": "acl", "DefaultAction": obj{"Block": obj{}}, "Rules": []any{rule}}
	if !a.aclMatches(acl, "Closed") || a.aclMatches(acl, "Verify") {
		t.Fatal("closed")
	}
	geo := obj{"CountryCodes": []any{"KR"}}
	parts := []any{obj{"GeoMatchStatement": geo}, obj{"ByteMatchStatement": obj{"FieldToMatch": obj{"SingleHeader": obj{"Name": "host"}}, "SearchString": a.domain, "PositionalConstraint": "EXACTLY"}}}
	conditions := obj{"Statements": parts}
	allow := obj{"Name": "Open", "Action": obj{"Allow": obj{}}, "Statement": obj{"AndStatement": conditions}}
	acl["Rules"] = []any{rule, allow}
	if !a.aclMatches(acl, "Open") || a.aclMatches(acl, "Verify") || a.aclMatches(acl, "Closed") {
		t.Fatal("open")
	}
	allow["Name"] = "Verify"
	if a.aclMatches(acl, "Verify") {
		t.Fatal("missing ip")
	}
	conditions["Statements"] = append(parts, obj{"IPSetReferenceStatement": obj{"ARN": "home"}})
	if !a.aclMatches(acl, "Verify") {
		t.Fatal("verify")
	}
	geo["CountryCodes"] = []any{"KR", "US"}
	if a.aclMatches(acl, "Verify") {
		t.Fatal("unapproved geo")
	}
}

// 실제 AWS 호출 없이 동일 스택에서 관리자 한정→일반 공개→차단의
// CloudFormation, CloudFront, WAF, Route 53 응답을 함께 대조한다.
func TestRemoteVerifiedCloudPath(t *testing.T) {
	a := remoteSite{remoteInspection: remoteInspection{out: &bytes.Buffer{}}, domain: "tm.example.org", owner: "owner", accountID: "123456789012", homeIP: "1.2.3.4", zone: "Z1", approved: true}
	var written []string
	level := "Closed"
	name := a.stackName(edgeRegion)
	id := "arn:aws:cloudformation:us-east-1:" + a.accountID + ":stack/" + name + "/1"
	acl := "arn:aws:wafv2:us-east-1:123456789012:global/webacl/a/b"
	cert := "arn:aws:acm:us-east-1:123456789012:certificate/test"
	home := "arn:aws:wafv2:us-east-1:123456789012:global/ipset/home/1"
	outputs := []obj{}
	for key, value := range map[string]string{"DistributionDomain": "d1.cloudfront.net", "DistributionId": "D1", "WebACLArn": acl, "WebACLName": "a", "WebACLId": "b", "HomeSetArn": home, "CertificateArn": cert, "BlocklistArn": "block"} {
		outputs = append(outputs, obj{"OutputKey": key, "OutputValue": value})
	}
	a.run = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[1] {
		case "get-caller-identity":
			return json.Marshal(obj{"Account": a.accountID})
		case "describe-stacks":
			var p []obj
			for _, k := range []string{"Domain", "HostedZoneId", "HomeCidr", "AllowExternal"} {
				v := map[string]string{"Domain": a.domain, "HostedZoneId": a.zone, "HomeCidr": a.homeIP + "/32", "AllowExternal": level}[k]
				p = append(p, obj{"ParameterKey": k, "ParameterValue": v})
			}
			return json.Marshal(obj{"StackName": name, "StackId": id, "StackStatus": "UPDATE_COMPLETE", "Tags": []obj{{"Key": "TongmunOwner", "Value": a.owner}}, "Parameters": p, "Outputs": outputs})
		case "get-template":
			return []byte(remoteStackTemplate(true)), nil
		case "get-distribution":
			return json.Marshal(obj{"Status": "Deployed", "DistributionConfig": obj{"Enabled": level != "Closed", "WebACLId": acl, "ViewerCertificate": obj{"ACMCertificateArn": cert}}})
		case "get-web-acl":
			rules := []obj{{"Action": obj{"Block": obj{}}, "Statement": obj{"IPSetReferenceStatement": obj{"ARN": "block"}}}}
			if level != "Closed" {
				p := []obj{{"GeoMatchStatement": obj{"CountryCodes": []string{"KR"}}}, {"ByteMatchStatement": obj{"FieldToMatch": obj{"SingleHeader": obj{"Name": "host"}}, "SearchString": a.domain, "PositionalConstraint": "EXACTLY"}}}
				if level == "Verify" {
					p = append(p, obj{"IPSetReferenceStatement": obj{"ARN": home}})
				}
				rules = append(rules, obj{"Name": level, "Action": obj{"Allow": obj{}}, "Statement": obj{"AndStatement": obj{"Statements": p}}})
			}
			return json.Marshal(obj{"ARN": acl, "DefaultAction": obj{"Block": obj{}}, "Rules": rules})
		case "get-ip-set":
			return json.Marshal([]string{a.homeIP + "/32"})
		case "list-distributions":
			return []byte(awsDistributionExample), nil
		case "get-vpc-origin":
			return []byte(`{"Status":"Deployed","VpcOriginEndpointConfig":{"OriginProtocolPolicy":"https-only"}}`), nil
		case "list-resource-record-sets":
			return []byte(`[{"Type":"A","AliasTarget":{"DNSName":"d1.cloudfront.net."}}]`), nil
		}
		return nil, fmt.Errorf("unexpected %v", args)
	}
	a.write = func(_ context.Context, data []byte, args ...string) ([]byte, error) {
		var in obj
		if args[1] != "update-stack" || json.Unmarshal(data, &in) != nil || word(in, "StackName") != id || in["UsePreviousTemplate"] != true {
			t.Fatalf("unexpected change %v", args)
		}
		for _, v := range array(in, "Parameters") {
			p := object(v)
			if word(p, "ParameterKey") == "AllowExternal" {
				level = word(p, "ParameterValue")
			}
		}
		written = append(written, level)
		return json.Marshal(obj{"StackId": id})
	}
	ctx := t.Context()
	var err error
	a.edge, err = a.readyExternalStack(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.access(ctx, "Verify"); err != nil {
		t.Fatal(err)
	}
	if err = a.access(ctx, "Open"); err == nil {
		t.Fatal("Opened without confirmed GUI")
	}
	a.verified = true
	if err = a.access(ctx, "Open"); err == nil {
		t.Fatal("Opened without explicit approval")
	}
	a.publicApproved = true
	if err = a.access(ctx, "Open"); err != nil {
		t.Fatal(err)
	}
	if err = a.access(ctx, "Closed"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(written) != "[Verify Open Closed]" {
		t.Fatal(written)
	}
}

func TestAWSInputCanBeReopened(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux CLI")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
set -eu
test "$4" = file:///dev/stdin
a=$(/bin/cat /dev/stdin)
b=$(/bin/cat /dev/stdin)
test -n "$a"
test "$a" = "$b"
printf %s "$b"
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	s := &initSession{desk: desk{out: &bytes.Buffer{}}, reader: bufio.NewScanner(strings.NewReader("default\n"))}
	a, _, err := s.awsProfile(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"StackName":"trial"}`)
	got, err := a.write(t.Context(), body, "cloudformation", "create-stack", "--cli-input-json", "file:///dev/stdin")
	if err != nil || !bytes.Equal(got, body) {
		t.Fatal("CloudFormation 입력 재열기 실패", err)
	}
}

func TestRemoteRetryIdentity(t *testing.T) {
	for _, missing := range []string{"", "domain", "owner", "login", "new"} {
		s, out := wizardSession("", "admin@example.org", 0)
		s.uid = "test"
		s.choice = modeChoice{mode: "remote", domain: "tm.example.org", admin: s.admin}
		s.run = func(_ context.Context, data []byte, args ...string) ([]byte, error) {
			if len(data) != 0 || args[3] != "get" {
				t.Fatal("unexpected mutation", args)
			}
			switch args[4] {
			case "deployment":
				if missing == "new" {
					return nil, nil
				}
				domain := s.choice.domain
				if missing == "domain" {
					domain = "other.example.org"
				}
				return json.Marshal(obj{"metadata": obj{"annotations": obj{modeKey: "remote", domainKey: domain}}})
			case "configmap":
				if missing == "owner" {
					return nil, nil
				}
				return []byte(bootstrapID(s.uid, s.admin, "bundle") + ":true:live"), nil
			case "secret":
				if missing == "login" {
					return nil, nil
				}
				return []byte(bootstrapID(s.uid, s.admin, s.choice.domain) + ":true:live"), nil
			}
			t.Fatal(args)
			return nil, nil
		}
		resumed, err := s.resumeRemote(t.Context(), "bundle")
		if resumed != (missing == "") || (err == nil) != (missing == "" || missing == "new") {
			t.Fatal(missing, resumed, err, out)
		}
	}
}
