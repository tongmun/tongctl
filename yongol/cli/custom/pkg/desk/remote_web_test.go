package desk

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestWebAccessWizard(t *testing.T) {
	for _, v := range []struct{ answer, scope, ip string }{
		{"\n", webAll, ""}, {"ZZ\nusa\nK!\nkR\n", "KR", ""}, {"DE\n", "DE", ""}, {"uS\n", "US", ""}, {"country:me\n", "ME", ""}, {"me\nme\nME\n", webSelf, "1.2.3.4"},
	} {
		s, _ := wizardSession(v.answer, "", 0)
		calls := 0
		got, e := s.chooseWebAccess(t.Context(), func(context.Context) (string, error) {
			calls++
			switch calls {
			case 1:
				return "", errors.New("lookup")
			case 2:
				return "10.0.0.1", nil
			}
			return "1.2.3.4", nil
		})
		if e != nil || got.scope != v.scope || got.ip != v.ip {
			t.Fatalf("범위 %v %v", got, e)
		}
	}
	for _, input := range []string{"ZZ\n", "me\n", "q\n"} {
		s, _ := wizardSession(input, "", 0)
		if _, e := s.chooseWebAccess(t.Context(), func(context.Context) (string, error) { return "", errors.New("offline") }); e == nil {
			t.Fatal("입력 실패 시 허용")
		}
	}
}
func TestWebAccessPlans(t *testing.T) {
	for _, cloud := range []string{"", "ec2", "eks"} {
		for _, scope := range []string{webAll, webSelf, "KR", "US"} {
			a := &remoteSite{cloud: cloud, domain: "example.org", homeIP: "1.2.3.4", web: webAccess{scope: scope}}
			if scope == webSelf {
				a.web.ip = "5.6.7.8"
			}
			a.approved = true
			if a.permitSelectedWeb() {
				t.Fatal("검사 없이 웹 개방")
			}
			a.anonymousChecked = true
			if a.permitSelectedWeb() != (scope != webSelf) {
				t.Fatal("범위 판정 실패", scope)
			}
			var doc obj
			if json.Unmarshal([]byte(a.template(edgeRegion)), &doc) != nil {
				t.Fatal("template")
			}
			if v := array(child(doc, "Parameters", "WebScope"), "AllowedValues"); len(v) != 1 || v[0] != scope {
				t.Fatal("scope")
			}
			if a.homeIP != "1.2.3.4" || scope == webSelf && a.webCIDR() != "5.6.7.8/32" {
				t.Fatal("SSH IP 혼용")
			}
			restored := siteStack{}
			raw, _ := json.Marshal(obj{"Parameters": []obj{{"ParameterKey": "WebScope", "ParameterValue": scope}, {"ParameterKey": "HomeCidr", "ParameterValue": a.webCIDR()}}})
			if json.Unmarshal(raw, &restored) != nil {
				t.Fatal("fixture")
			}
			if saved, e := savedWeb(restored); e != nil || saved != a.web {
				t.Fatal("재개", e)
			}
			if !strings.Contains(accessText(a.selectedLevel()), "2FA") {
				t.Fatal("인증 누락")
			}
		}
	}
	if (webAccess{}).template() != globalStack {
		t.Fatal("기존 경로 변경")
	}
}
func TestWebAccessWAF(t *testing.T) {
	a := remoteSite{domain: "portal.example.org"}
	if json.Unmarshal([]byte(`{"Outputs":[{"OutputKey":"WebACLArn","OutputValue":"acl"},{"OutputKey":"HomeSetArn","OutputValue":"home"},{"OutputKey":"BlocklistArn","OutputValue":"block"}]}`), &a.edge) != nil {
		t.Fatal("fixture")
	}
	block := obj{"Action": obj{"Block": obj{}}, "Statement": obj{"IPSetReferenceStatement": obj{"ARN": "block"}}}
	host := obj{"ByteMatchStatement": obj{"FieldToMatch": obj{"SingleHeader": obj{"Name": "host"}}, "SearchString": a.domain, "PositionalConstraint": "EXACTLY"}}
	ip := obj{"IPSetReferenceStatement": obj{"ARN": "home"}}
	geo := obj{"GeoMatchStatement": obj{"CountryCodes": []any{"US"}}}
	pair := func(parts ...any) obj { return obj{"AndStatement": obj{"Statements": parts}} }
	for _, v := range []struct {
		scope, level string
		statement    obj
		ok           bool
	}{
		{webAll, "Verify", pair(host, ip), true}, {webAll, "Open", host, true}, {webSelf, "Open", host, false}, {webSelf, "Verify", pair(host, ip), true}, {webSelf, "Verify", host, false},
		{"US", "Open", pair(geo, host), true}, {"US", "Verify", pair(geo, host, ip), true}, {"KR", "Open", pair(geo, host), false}, {"US", "Open", host, false},
	} {
		a.web = webAccess{scope: v.scope}
		allow := obj{"Action": obj{"Allow": obj{}}, "Name": v.level, "Statement": v.statement}
		acl := obj{"ARN": "acl", "DefaultAction": obj{"Block": obj{}}, "Rules": []any{block, allow}}
		if a.aclMatches(acl, v.level) != v.ok {
			t.Fatal("WAF", v.scope, v.level)
		}
	}
}

func TestPlanWebExistingSettings(t *testing.T) {
	for _, cloud := range []string{"", "ec2", "eks"} {
		for _, v := range []struct {
			scope, cidr string
			bad         bool
		}{
			{webSelf, "5.6.7.8/32", false}, {webSelf, "10.0.0.1/32", true}, {webSelf, "5.6.7.8/24", true}, {"ZZ", "", true}, {"KR", "", false}, {webAll, "", false}, {"", "", false},
		} {
			s, out := wizardSession("", "", 0)
			a := &remoteSite{domain: "demo.example.org", zone: "Z1", cloud: cloud, homeIP: "1.2.3.4"}
			s.remote = a
			a.run = func(_ context.Context, args ...string) ([]byte, error) {
				if args[1] != "describe-stacks" {
					t.Fatal("scope must be read only")
				}
				return json.Marshal(obj{"StackId": "edge", "Parameters": []obj{
					{"ParameterKey": "Domain", "ParameterValue": a.domain}, {"ParameterKey": "HostedZoneId", "ParameterValue": a.zone},
					{"ParameterKey": "WebScope", "ParameterValue": v.scope}, {"ParameterKey": "HomeCidr", "ParameterValue": v.cidr},
				}})
			}
			e := s.planWeb(t.Context())
			if (e != nil) != v.bad || !v.bad && (a.web.scope != v.scope || !strings.Contains(out.String(), a.web.description())) {
				t.Fatal(cloud, v.scope, e)
			}
		}
		s, _ := wizardSession("JP\n", "", 0)
		s.remote = &remoteSite{cloud: cloud}
		s.remote.run = func(context.Context, ...string) ([]byte, error) { return nil, awsMissingStack }
		if e := s.planWeb(t.Context()); e != nil || s.remote.web.scope != "JP" {
			t.Fatal("신규 웹 범위 누락")
		}
	}
}
