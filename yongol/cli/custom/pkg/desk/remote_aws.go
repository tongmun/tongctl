package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// 고급 설치의 읽기 전용 사전 점검. AWS 상태만으로 통문 로그인 성공을 판단하지 않는다.
type remoteInspection struct {
	out   io.Writer
	run   func(context.Context, ...string) ([]byte, error)
	write func(context.Context, []byte, ...string) ([]byte, error)
	ns    func(context.Context, string) ([]*net.NS, error)
}

var (
	awsProfileName   = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.@+-]{0,127}$`)
	awsAccountNumber = regexp.MustCompile(`^[0-9]{12}$`)
	awsResourceID    = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	awsDenied        = errors.New("AWS 조회 권한 부족")
)

func (s *initSession) remoteAWS(ctx context.Context, domain string) error {
	a, profile, err := s.awsProfile(ctx)
	if err != nil {
		return err
	}
	site, err := a.site(ctx, domain, profile)
	if err != nil {
		return err
	}
	tools := []string{"ssh", "ssh-keygen"}
	if s.choice.cloud == "" {
		tools = append(tools, "systemd-run", "systemctl")
	}
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("고급 설치에 필요한 %s 명령을 찾을 수 없습니다", tool)
		}
	}
	if s.choice.cloud != "" {
		site.cloud = s.choice.cloud
		s.remote = site
		return nil
	}
	if _, err := runRelayCmd(ctx, "systemctl", "--user", "show", "--property=Version", "--value"); err != nil {
		return errors.New("고급 설치에는 systemd 사용자 세션이 필요합니다")
	}
	s.remote = site
	return nil
}

func (s *initSession) awsProfile(ctx context.Context) (remoteInspection, string, error) {
	var none remoteInspection
	path, err := exec.LookPath("aws")
	if err != nil {
		return none, "", errors.New("AWS CLI v2를 설치하고 aws --version으로 확인하세요. https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html")
	}
	profile, err := s.modeAnswer(ctx, "AWS CLI 프로필 [default] · 기본값은 Enter")
	if err != nil {
		return none, "", err
	}
	if profile == "" {
		profile = "default"
	}
	if !awsProfileName.MatchString(profile) {
		return none, "", errors.New("AWS 프로필 이름을 확인하세요")
	}
	call := func(ctx context.Context, body []byte, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		if !slices.Contains(args, "--region") {
			args = append(args, "--region", edgeRegion)
		}
		args = append(args, "--profile", profile, "--output", "json", "--no-cli-pager", "--no-cli-auto-prompt")
		cmd := exec.CommandContext(ctx, path, args...)
		// AWS CLI v2는 JSON 파일을 다시 연다. 파이프 대신 이름을 즉시 제거한 파일을 넘긴다.
		if body != nil {
			f, err := os.CreateTemp("", "tongctl-stack-*.json")
			if err != nil {
				return nil, err
			}
			defer f.Close()
			if err = os.Remove(f.Name()); err != nil {
				return nil, err
			}
			if _, err = f.Write(body); err != nil {
				return nil, err
			}
			if _, err = f.Seek(0, 0); err != nil {
				return nil, err
			}
			cmd.Stdin = f
		}
		data, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			msg := string(exit.Stderr)
			switch {
			case strings.Contains(msg, "AccessDenied"), strings.Contains(msg, "UnauthorizedOperation"):
				return nil, awsDenied
			case args[1] == "describe-stacks" && strings.Contains(msg, "ValidationError") && strings.Contains(msg, "does not exist"):
				return nil, awsMissingStack
			}
		}
		return data, err
	}
	check := remoteInspection{out: s.out, ns: net.DefaultResolver.LookupNS, write: call, run: func(ctx context.Context, args ...string) ([]byte, error) { return call(ctx, nil, args...) }}
	return check, profile, nil
}

// 조회에 실패해도 CLI 원문에는 계정·ARN·기타 민감한 값이 들어가므로 노출하지 않는다.
func (a remoteInspection) read(ctx context.Context, dst any, action, resource string, args ...string) error {
	data, err := a.run(ctx, args...)
	if errors.Is(err, awsDenied) && action != "" {
		policy, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]string{"Effect": "Allow", "Action": action, "Resource": resource}}})
		fmt.Fprintf(a.out, "관리자용 조회 권한 예시 · 관리자 프로필 ADMIN_PROFILE과 대상 역할 TARGET_ROLE을 확인하세요. 같은 이름의 정책이 이미 있으면 덮어쓰지 마세요.\naws iam put-role-policy --profile \"${ADMIN_PROFILE:?}\" --role-name \"${TARGET_ROLE:?}\" --policy-name TongmunCheck-%s --policy-document '%s'\n", strings.ReplaceAll(action, ":", "-"), strings.ReplaceAll(string(policy), "'", "\\u0027"))
		return fmt.Errorf("%w · %s", awsDenied, action)
	}
	if err != nil || json.Unmarshal(data, dst) != nil {
		return fmt.Errorf("AWS %s %s 조회 실패. 프로필과 CLI v2 버전, 연결을 확인하세요", args[0], args[1])
	}
	return nil
}

func (a remoteInspection) account(ctx context.Context, profile string) (string, error) {
	var who struct{ Account string }
	if err := a.read(ctx, &who, "", "", "sts", "get-caller-identity", "--query", "{Account:Account}"); err != nil || !awsAccountNumber.MatchString(who.Account) {
		return "", fmt.Errorf("AWS 계정을 확인할 수 없습니다. SSO 프로필은 아래 명령으로 설정하고 인증하세요.\naws configure sso --profile %s\naws sso login --profile %s", profile, profile)
	}
	return who.Account, nil
}
func (a remoteInspection) site(ctx context.Context, domain, profile string) (*remoteSite, error) {
	if !wizardDomain(domain) || len(domain) > 64 {
		return nil, errors.New("ACM 주 도메인으로 사용할 64자 이하의 도메인을 입력하세요")
	}
	account, err := a.account(ctx, profile)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(a.out, "AWS 계정 ****%s · %s\n", account[8:], domain)
	zone, err := a.publicZone(ctx, domain)
	if err != nil {
		return nil, err
	}
	return &remoteSite{remoteInspection: a, profile: profile, accountID: account, zone: zone, domain: domain}, nil
}

func awsDNS(s string) string { return strings.TrimSuffix(strings.ToLower(s), ".") }

func (a remoteInspection) publicZone(ctx context.Context, domain string) (string, error) {
	var zones []struct{ Name, ID string }
	if err := a.read(ctx, &zones, "route53:ListHostedZones", "*", "route53", "list-hosted-zones", "--query", "HostedZones[?Config.PrivateZone==\x60false\x60].{Name:Name,Id:Id}"); err != nil {
		return "", err
	}
	var root, id string
	for _, z := range zones {
		name := awsDNS(z.Name)
		if domain != name && !strings.HasSuffix(domain, "."+name) {
			continue
		}
		if len(name) > len(root) {
			root, id = name, strings.TrimPrefix(z.ID, "/hostedzone/")
			continue
		}
		if name == root {
			id = ""
		}
	}
	if root == "" {
		return "", errors.New("선택한 AWS 계정의 Route 53에 이 도메인을 관리하는 공개 호스팅 영역이 없습니다. 설치를 중단했습니다. 호스팅 영역 생성과 도메인 구매는 하지 않습니다")
	}
	if !awsResourceID.MatchString(id) {
		return "", errors.New("Route 53 영역을 하나로 확정할 수 없습니다. 중복된 영역을 확인하세요")
	}
	var servers []string
	if err := a.read(ctx, &servers, "route53:GetHostedZone", "arn:aws:route53:::hostedzone/"+id, "route53", "get-hosted-zone", "--id", id, "--query", "DelegationSet.NameServers"); err != nil {
		return "", err
	}
	nsCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ns, err := a.ns(nsCtx, root+".")
	if err != nil || len(ns) == 0 || len(ns) != len(servers) {
		return "", errors.New("공개 DNS 위임을 확인하지 못했습니다. 등록기관의 NS 설정을 확인하세요")
	}
	for _, s := range ns {
		if !slices.Contains(servers, awsDNS(s.Host)) {
			return "", errors.New("실제 DNS 위임과 Route 53 영역의 NS가 다릅니다")
		}
	}
	fmt.Fprintf(a.out, "Route 53 · %s 공개 영역의 NS 위임 확인\n", root)
	if domain != root {
		// 상위 영역에 남은 예전 레코드를 위임된 하위 영역의 활성 레코드로 오인하지 않는다.
		var delegated []string
		query := "ResourceRecordSets[?Type=='NS' && Name!='" + root + ".' && ends_with('." + domain + ".', join('', ['.',Name]))].Name"
		if err := a.read(ctx, &delegated, "route53:ListResourceRecordSets", "arn:aws:route53:::hostedzone/"+id, "route53", "list-resource-record-sets", "--hosted-zone-id", id, "--query", query); err != nil {
			return "", err
		}
		if len(delegated) != 0 {
			return "", errors.New("서비스 주소가 하위 DNS 영역으로 위임되어 있습니다. 해당 영역의 계정과 위임 설정을 확인하세요")
		}
	}
	return id, nil
}

func (a remoteInspection) distribution(ctx context.Context, domain, account string) (string, error) {
	var list []struct {
		DomainName, Status, WebACLId string
		Enabled                      bool
		ViewerCertificate            struct{ ACMCertificateArn string }
		DefaultCacheBehavior         struct{ ViewerProtocolPolicy, TargetOriginId string }
		Origins                      struct {
			Items []struct {
				ID              string
				VpcOriginConfig struct{ VpcOriginId string }
			}
		}
	}
	query := "DistributionList.Items[?contains(Aliases.Items || \x60[]\x60, '" + domain + "')].{DomainName:DomainName,Status:Status,Enabled:Enabled,WebACLId:WebACLId,ViewerCertificate:ViewerCertificate,DefaultCacheBehavior:DefaultCacheBehavior,Origins:{Items:Origins.Items[].{Id:Id,VpcOriginConfig:VpcOriginConfig}}}"
	if err := a.read(ctx, &list, "cloudfront:ListDistributions", "*", "cloudfront", "list-distributions", "--query", query); err != nil {
		return "", err
	}
	if len(list) != 1 {
		return "", errors.New("해당 도메인의 CloudFront 배포가 확인되지 않습니다. ACM 인증서(us-east-1), WAF, 바스티온 VPC 원본을 준비하세요")
	}
	d := list[0]
	host := awsDNS(d.DomainName)
	if !wizardDomain(host) || !strings.HasSuffix(host, ".cloudfront.net") {
		return "", errors.New("CloudFront 배포 주소가 올바르지 않습니다")
	}
	if !strings.HasPrefix(d.WebACLId, "arn:aws:wafv2:us-east-1:"+account+":global/webacl/") || !strings.HasPrefix(d.ViewerCertificate.ACMCertificateArn, "arn:aws:acm:us-east-1:"+account+":certificate/") {
		return "", errors.New("CloudFront 배포의 WAF 또는 ACM 인증서 연결을 확인하세요")
	}
	if !slices.Contains([]string{"https-only", "redirect-to-https"}, d.DefaultCacheBehavior.ViewerProtocolPolicy) {
		return "", errors.New("CloudFront 기본 경로의 HTTPS 정책을 확인하세요")
	}
	var id string
	for _, origin := range d.Origins.Items {
		if origin.ID == d.DefaultCacheBehavior.TargetOriginId {
			id = origin.VpcOriginConfig.VpcOriginId
		}
	}
	if !awsResourceID.MatchString(id) {
		return "", errors.New("CloudFront 기본 경로에서 바스티온 VPC 원본을 확인하지 못했습니다")
	}
	var vpc struct {
		Status                  string
		VpcOriginEndpointConfig struct{ OriginProtocolPolicy string }
	}
	if err := a.read(ctx, &vpc, "cloudfront:GetVpcOrigin", "arn:aws:cloudfront::"+account+":vpcorigin/"+id, "cloudfront", "get-vpc-origin", "--id", id, "--query", "VpcOrigin"); err != nil {
		return "", err
	}
	if vpc.Status != "Deployed" || vpc.VpcOriginEndpointConfig.OriginProtocolPolicy != "https-only" {
		return "", errors.New("바스티온 VPC 원본의 배포 상태와 HTTPS 전용 설정을 확인하세요")
	}
	fmt.Fprintf(a.out, "CloudFront · %s · WAF·ACM 연결 및 기본 VPC 원본 HTTPS 확인\n", host)
	if d.Status != "Deployed" || !d.Enabled {
		return "", errors.New("CloudFront 배포가 비활성 또는 변경 중입니다. 공개 설정은 변경하지 않았습니다")
	}
	return host, nil
}

func (a remoteInspection) records(ctx context.Context, domain, id, target string) error {
	var rr []struct {
		Type            string
		AliasTarget     struct{ DNSName string }
		ResourceRecords []struct{ Value string }
	}
	query := "ResourceRecordSets[?Name=='" + domain + ".' && (Type=='A' || Type=='AAAA' || Type=='CNAME')]"
	if err := a.read(ctx, &rr, "route53:ListResourceRecordSets", "arn:aws:route53:::hostedzone/"+id, "route53", "list-resource-record-sets", "--hosted-zone-id", id, "--query", query); err != nil {
		return err
	}
	if target == "" {
		if len(rr) > 0 {
			return errors.New("기존 DNS 레코드를 덮어쓰지 않습니다. 사용하지 않는 도메인을 지정하세요")
		}
		return nil
	}
	if len(rr) == 0 {
		return fmt.Errorf("Route 53에서 %s의 A 별칭 대상을 %s로 설정한 뒤 다시 확인하세요", domain, target)
	}
	for _, r := range rr {
		dest := r.AliasTarget.DNSName
		if r.Type == "CNAME" && len(r.ResourceRecords) == 1 {
			dest = r.ResourceRecords[0].Value
		}
		if awsDNS(dest) != target {
			return errors.New("서비스 도메인에 다른 대상의 DNS 레코드가 있습니다. 덮어쓰지 않았습니다")
		}
	}
	fmt.Fprintln(a.out, "Route 53 · 서비스 레코드와 CloudFront 배포 주소 일치")
	return nil
}
