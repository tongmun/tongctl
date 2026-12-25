package desk

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

const awsDistributionExample = `[{"DomainName":"d1.cloudfront.net","Status":"Deployed","Enabled":true,
"WebACLId":"arn:aws:wafv2:us-east-1:123456789012:global/webacl/a/b",
"ViewerCertificate":{"ACMCertificateArn":"arn:aws:acm:us-east-1:123456789012:certificate/test"},
"DefaultCacheBehavior":{"ViewerProtocolPolicy":"redirect-to-https","TargetOriginId":"bastion"},
"Origins":{"Items":[{"Id":"bastion","VpcOriginConfig":{"VpcOriginId":"vo_test"}}]}}]`

func TestRemoteAWSChecks(t *testing.T) {
	for _, tc := range []struct{ name, op, value, want string }{
		{"ready", "", "", ""},
		{"auth", "get-caller-identity", "bad", "aws configure sso"},
		{"zone", "list-hosted-zones", "[]", "공개 호스팅 영역이 없습니다"},
		{"wrong-delegation", "get-hosted-zone", `["ns2.example.com"]`, "NS가 다릅니다"},
		{"delegated", "delegation", `["tm.example.org."]`, "하위 DNS 영역"},
		{"ambiguous-zone", "list-hosted-zones", `[{"Name":"example.org.","Id":"Z1"},{"Name":"example.org.","Id":"Z2"}]`, "중복"},
		{"missing-cloudfront", "list-distributions", "[]", "배포가 확인되지"},
		{"disabled", "list-distributions", strings.Replace(awsDistributionExample, "true", "false", 1), "비활성"},
		{"wrong-account", "list-distributions", strings.Replace(awsDistributionExample, "123456789012", "123456789013", 1), "WAF"},
		{"http-origin", "get-vpc-origin", `{"Status":"Deployed","VpcOriginEndpointConfig":{"OriginProtocolPolicy":"http-only"}}`, "HTTPS 전용"},
		{"no-record", "list-resource-record-sets", "[]", "별칭"},
		{"conflict", "list-resource-record-sets", `[{"Type":"CNAME","ResourceRecords":[{"Value":"example.com."}]}]`, "덮어쓰지"},
		{"no-permission", "get-hosted-zone", "denied", "route53:GetHostedZone"},
		{"limited-vpc", "get-vpc-origin", "denied", "cloudfront:GetVpcOrigin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := map[string]string{
				"get-caller-identity":       `{"Account":"123456789012"}`,
				"list-hosted-zones":         `[{"Name":"org.","Id":"Z2"},{"Name":"example.org.","Id":"/hostedzone/Z1"}]`,
				"get-hosted-zone":           `["ns1.example.com"]`,
				"list-distributions":        awsDistributionExample,
				"get-vpc-origin":            `{"Status":"Deployed","VpcOriginEndpointConfig":{"OriginProtocolPolicy":"https-only"}}`,
				"list-resource-record-sets": `[{"Type":"A","AliasTarget":{"DNSName":"d1.cloudfront.net."}}]`,
			}
			var output strings.Builder
			check := remoteInspection{out: &output, run: func(_ context.Context, args ...string) ([]byte, error) {
				if args[1] == "list-resource-record-sets" && strings.Contains(args[len(args)-1], "Type=='NS'") {
					if tc.op == "delegation" {
						return []byte(tc.value), nil
					}
					return []byte("[]"), nil
				}
				response, ok := fixture[args[1]]
				if !ok {
					t.Fatalf("unexpected AWS operation %v", args)
				}
				if args[1] == tc.op {
					response = tc.value
				}
				if response == "denied" {
					return nil, awsDenied
				}
				return []byte(response), nil
			}, ns: func(_ context.Context, host string) ([]*net.NS, error) {
				if host != "example.org." {
					t.Fatalf("zone %s", host)
				}
				return []*net.NS{{Host: "ns1.example.com."}}, nil
			}}
			site, err := check.site(t.Context(), "tm.example.org", "default")
			if err == nil {
				var host string
				host, err = site.distribution(t.Context(), site.domain, site.accountID)
				if err == nil {
					err = site.records(t.Context(), site.domain, site.zone, host)
				}
			}
			if tc.want == "" {
				if err != nil || !strings.Contains(output.String(), "서비스 레코드") || strings.Contains(output.String(), "123456789012") {
					t.Fatalf("%v %s", err, output.String())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %s, got %v", tc.want, err)
			}
			if errors.Is(err, awsDenied) {
				arn := "arn:aws:route53:::hostedzone/Z1"
				if tc.op == "get-vpc-origin" {
					arn = "arn:aws:cloudfront::123456789012:vpcorigin/vo_test"
				}
				if !strings.Contains(output.String(), arn) || !strings.Contains(output.String(), tc.want) || strings.Contains(output.String(), `"Resource":"*"`) {
					t.Fatal("expected scoped IAM guidance")
				}
			}
		})
	}
}
