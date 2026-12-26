package desk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// CloudFormation 완료 외에 실제 배포와 연결된 WAF의 기본 차단과 허용 범위를 재확인한다.
func (a *remoteSite) access(ctx context.Context, level string) error {
	if !slices.Contains([]string{"Closed", "Verify", "Open"}, level) || a.edge.StackId == "" {
		return errors.New("관리하는 CloudFront 스택이 없습니다")
	}
	params := map[string]string{"AllowExternal": level}
	if level != "Closed" {
		if !relayPublicIP(a.homeIP) {
			return errors.New("관리자 공인 IPv4를 확인하세요")
		}
		params["HomeCidr"] = a.webCIDR()
	}
	st, err := a.apply(ctx, edgeRegion, a.edge, params)
	if err != nil {
		return err
	}
	a.edge = st
	if err = a.verifyAccess(ctx, level); err != nil {
		return err
	}
	if level == "Closed" {
		return nil
	}
	host, err := a.distribution(ctx, a.domain, a.accountID)
	if err != nil {
		return err
	}
	if host != awsDNS(st.output("DistributionDomain")) {
		return errors.New("CloudFront 도메인과 스택이 일치하지 않습니다")
	}
	return a.records(ctx, a.domain, a.zone, host)
}

func (a *remoteSite) verifyAccess(ctx context.Context, level string) error {
	st := a.edge
	var dist struct {
		Status             string
		DistributionConfig struct {
			Enabled           *bool
			WebACLId          string
			ViewerCertificate struct{ ACMCertificateArn string }
		}
	}
	distro := st.output("DistributionId")
	if !awsResourceID.MatchString(distro) || st.output("WebACLArn") == "" || st.output("CertificateArn") == "" {
		return errors.New("스택에 배포 또는 WAF·인증서 정보가 없습니다")
	}
	if err := a.read(ctx, &dist, "cloudfront:GetDistribution", "arn:aws:cloudfront::"+a.accountID+":distribution/"+distro, "cloudfront", "get-distribution", "--id", distro, "--query", "Distribution.{Status:Status,DistributionConfig:{Enabled:DistributionConfig.Enabled,WebACLId:DistributionConfig.WebACLId,ViewerCertificate:DistributionConfig.ViewerCertificate}}"); err != nil {
		return err
	}
	d := dist.DistributionConfig
	if dist.Status != "Deployed" || d.Enabled == nil || *d.Enabled != (level != "Closed") || d.WebACLId != st.output("WebACLArn") || d.ViewerCertificate.ACMCertificateArn != st.output("CertificateArn") {
		return errors.New("CloudFront 배포 상태와 연결된 인증서·WAF를 확인하세요")
	}
	var acl obj
	if err := a.read(ctx, &acl, "wafv2:GetWebACL", st.output("WebACLArn"), "wafv2", "get-web-acl", "--name", st.output("WebACLName"), "--id", st.output("WebACLId"), "--scope", "CLOUDFRONT", "--query", "WebACL"); err != nil {
		return err
	}
	if !a.aclMatches(acl, level) {
		return errors.New("실제 WAF의 기본 차단 또는 허용 범위가 일치하지 않습니다")
	}
	if level != "Verify" {
		return nil
	}
	arn := st.output("HomeSetArn")
	refs := strings.Split(arn, "/")
	if len(refs) != 4 || !strings.HasPrefix(arn, "arn:aws:wafv2:us-east-1:"+a.accountID+":global/ipset/") {
		return errors.New("관리자 IP 집합 확인 실패")
	}
	var addresses []string
	if err := a.read(ctx, &addresses, "wafv2:GetIPSet", arn, "wafv2", "get-ip-set", "--name", refs[2], "--id", refs[3], "--scope", "CLOUDFRONT", "--query", "IPSet.Addresses"); err != nil {
		return err
	}
	if !slices.Equal(addresses, []string{a.webCIDR()}) {
		return errors.New("관리자 허용 IP가 일치하지 않습니다")
	}
	return nil
}

func (a *remoteSite) aclMatches(acl obj, level string) bool {
	if !slices.Contains([]string{"Closed", "Verify", "Open"}, level) || word(acl, "ARN") != a.edge.output("WebACLArn") || child(acl, "DefaultAction", "Block") == nil {
		return false
	}
	rules := array(acl, "Rules")
	if len(rules) == 0 {
		return false
	}
	first := object(rules[0])
	if child(first, "Action", "Block") == nil || word(child(first, "Statement", "IPSetReferenceStatement"), "ARN") != a.edge.output("BlocklistArn") {
		return false
	}
	if level == "Closed" {
		return len(rules) == 1
	}
	if len(rules) != 2 {
		return false
	}
	rule := object(rules[1])
	if word(rule, "Name") != level || child(rule, "Action", "Allow") == nil {
		return false
	}
	parts := array(child(rule, "Statement", "AndStatement"), "Statements")
	switch a.web.scope {
	case webAll:
		if level == "Open" {
			parts = []any{child(rule, "Statement")}
		}
	case webSelf:
		if level != "Verify" {
			return false
		}
	default:
		code := a.web.scope
		if code == "" {
			code = "KR"
		}
		if !webCountry(code) || len(parts) < 2 {
			return false
		}
		geo := child(object(parts[0]), "GeoMatchStatement")
		countries := array(geo, "CountryCodes")
		if len(countries) != 1 || countries[0] != code || geo["ForwardedIPConfig"] != nil {
			return false
		}
		parts = parts[1:]
	}
	if len(parts) < 1 {
		return false
	}
	head := child(object(parts[0]), "ByteMatchStatement")
	value := word(head, "SearchString")
	if word(head, "PositionalConstraint") != "EXACTLY" || word(child(head, "FieldToMatch", "SingleHeader"), "Name") != "host" || value != a.domain && value != base64.StdEncoding.EncodeToString([]byte(a.domain)) {
		return false
	}
	if level == "Open" {
		return len(parts) == 1
	}
	if len(parts) != 2 {
		return false
	}
	ip := child(object(parts[1]), "IPSetReferenceStatement")
	return ip["IPSetForwardedIPConfig"] == nil && word(ip, "ARN") == a.edge.output("HomeSetArn") && a.edge.output("HomeSetArn") != ""
}

func (a *remoteSite) connect(ctx context.Context, s *initSession) error {
	id := a.host.output("InstanceId")
	if !relayInstanceID.MatchString(id) {
		return errors.New("배포할 EC2 인스턴스 확인 실패")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var ip string
	if err := a.read(ctx, &ip, "ec2:DescribeInstances", "*", "ec2", "describe-instances", "--region", hostRegion, "--instance-ids", id, "--query", "Reservations[0].Instances[0].PublicIpAddress"); err != nil {
		return err
	}
	if !relayPublicIP(ip) {
		return errors.New("바스티온의 현재 공인 IPv4를 확인하세요")
	}
	uid := s.uid
	start := func(console string) error {
		if err := s.startRelay(ctx, a.domain, id, ip, console); err != nil {
			return err
		}
		if a.certMan {
			return s.startCertMan(ctx, a, id, ip)
		}
		return nil
	}
	if a.cloud != "" {
		uid = a.owner
		start = func(console string) error { return s.bindHost(a, id, ip, console) }
	}
	if relayHostKnown(uid, a.domain, id) {
		return start("")
	}
	fmt.Fprintln(a.out, "바스티온 초기 설정과 EC2 콘솔의 호스트 키 확인을 기다립니다.")
	for {
		var console string
		if err := a.read(ctx, &console, "ec2:GetConsoleOutput", a.host.output("InstanceArn"), "ec2", "get-console-output", "--region", hostRegion, "--instance-id", id, "--latest", "--query", "Output"); err != nil {
			return err
		}
		if data, e := base64.StdEncoding.DecodeString(console); e == nil {
			console = string(data)
		}
		if strings.Contains(console, "TONGMUN_HOST_ED25519=") {
			return start(console)
		}
		if sleep(ctx, 8*time.Second) != nil {
			return errors.New("바스티온의 호스트 키가 아직 확인되지 않았습니다. 공개 경로는 닫아 둡니다")
		}
	}
}
