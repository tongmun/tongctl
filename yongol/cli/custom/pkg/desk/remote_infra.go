package desk

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

const (
	edgeRegion = "us-east-1"
	hostRegion = "ap-northeast-2"
	hostImage  = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"
)

var awsMissingStack = errors.New("CloudFormation 스택 없음")

type remoteSite struct {
	web webAccess
	remoteInspection
	certMan                            bool
	certKey, setupChoice               string
	anonymousChecked                   bool
	profile, accountID, zone, domain   string
	owner, homeIP, image, cloud        string
	host, edge                         siteStack
	approved, verified, publicApproved bool
}
type siteStack struct {
	StackName, StackId, StackStatus string
	Tags                            []struct{ Key, Value string }
	Parameters                      []struct{ ParameterKey, ParameterValue string }
	Outputs                         []struct{ OutputKey, OutputValue string }
}

func (st siteStack) param(key string) string {
	for _, p := range st.Parameters {
		if p.ParameterKey == key {
			return p.ParameterValue
		}
	}
	return ""
}
func sameParameters(a, b siteStack) bool {
	if len(a.Parameters) != len(b.Parameters) {
		return false
	}
	for _, p := range a.Parameters {
		if b.param(p.ParameterKey) != p.ParameterValue {
			return false
		}
	}
	return true
}

func (st siteStack) output(key string) string {
	for _, p := range st.Outputs {
		if p.OutputKey == key {
			return p.OutputValue
		}
	}
	return ""
}
func (a *remoteSite) stackName(region string) string {
	hash := sha256.Sum256([]byte(a.domain))
	return fmt.Sprintf("tongmun-%x-%s", hash[:10], region)
}
func (a *remoteSite) stack(ctx context.Context, region string) (siteStack, error) {
	name := a.stackName(region)
	data, err := a.run(ctx, "cloudformation", "describe-stacks", "--stack-name", name, "--region", region, "--query", "Stacks[0]")
	if errors.Is(err, awsMissingStack) {
		return siteStack{}, nil
	}
	var st siteStack
	if err != nil || json.Unmarshal(data, &st) != nil {
		return siteStack{}, fmt.Errorf("스택 %s 조회 실패. cloudformation:DescribeStacks 권한과 연결을 확인하세요", name)
	}
	prefix := "arn:aws:cloudformation:" + region + ":" + a.accountID + ":stack/" + name + "/"
	if st.StackName != name || !strings.HasPrefix(st.StackId, prefix) || a.owner == "" {
		return siteStack{}, errors.New("CloudFormation 스택 계정·이름 검증 실패")
	}
	for _, tag := range st.Tags {
		if tag.Key == "TongmunOwner" && tag.Value == a.owner {
			return st, nil
		}
	}
	return siteStack{}, errors.New("기존 스택의 통문 설치 소유 표식이 다릅니다. 인수하지 않았습니다")
}
func (a *remoteSite) readyStack(ctx context.Context, region string, wait bool) (siteStack, error) {
	for {
		st, err := a.stack(ctx, region)
		if err != nil || st.StackId == "" {
			return st, err
		}
		switch st.StackStatus {
		case "CREATE_COMPLETE", "UPDATE_COMPLETE", "UPDATE_ROLLBACK_COMPLETE":
			if st.param("Domain") != a.domain || st.param("HostedZoneId") != a.zone {
				return siteStack{}, errors.New("스택의 도메인·호스팅 영역이 다릅니다")
			}
			return st, nil
		case "CREATE_IN_PROGRESS", "UPDATE_IN_PROGRESS", "UPDATE_COMPLETE_CLEANUP_IN_PROGRESS":
			if !wait {
				return siteStack{}, fmt.Errorf("기존 %s 스택 변경이 끝나면 다시 실행하세요", region)
			}
			if err := sleep(ctx, 8*time.Second); err != nil {
				return siteStack{}, err
			}
		default:
			return siteStack{}, fmt.Errorf("%s 스택 배포가 실패 또는 중단되었습니다. CloudFormation 이벤트를 확인하세요", region)
		}
	}
}

func (a *remoteSite) inspectTemplate(ctx context.Context, st siteStack, region string) error {
	var got, want any
	if err := a.read(ctx, &got, "cloudformation:GetTemplate", st.StackId, "cloudformation", "get-template", "--stack-name", st.StackId, "--region", region, "--template-stage", "Original", "--query", "TemplateBody"); err != nil {
		return err
	}
	if raw, ok := got.(string); ok {
		if json.Unmarshal([]byte(raw), &got) != nil {
			return errors.New("스택 원본 템플릿을 확인하지 못했습니다")
		}
	}
	if json.Unmarshal([]byte(a.template(region)), &want) != nil || !reflect.DeepEqual(got, want) {
		return errors.New("기존 스택 템플릿이 이 tongctl의 관리 대상과 다릅니다. 덮어쓰지 않았습니다")
	}
	return nil
}

// 기존 설치를 다시 연결할 때 CloudFormation이 다른 자원을 교체하지 않도록
// 허용한 파라미터만 변경하고 나머지는 UsePreviousValue로 둔다.
func (a *remoteSite) apply(ctx context.Context, region string, old siteStack, params map[string]string) (siteStack, error) {
	if !a.approved || a.owner == "" || region != hostRegion && region != edgeRegion {
		return siteStack{}, errors.New("AWS 변경 미승인")
	}
	if params["AllowExternal"] == "Open" && (!a.publicApproved || ((!a.verified && !a.koreaSetup() && !a.permitSelectedWeb()) || a.web.scope == webSelf) || old.param("AllowExternal") != "Verify") {
		return siteStack{}, errors.New("웹 접속 승인 및 인증 전 차단 확인 또는 관리자 로그인·홈 검증이 필요합니다")
	}
	acc, err := a.account(ctx, a.profile)
	if err != nil || acc != a.accountID {
		return siteStack{}, errors.New("AWS 대상 계정이 바뀌었거나 확인되지 않습니다")
	}
	current, err := a.readyStack(ctx, region, false)
	if err != nil {
		return siteStack{}, err
	}
	if current.StackId != old.StackId || !sameParameters(current, old) {
		return siteStack{}, errors.New("승인 후 AWS 스택이 변경되었습니다. 계획을 다시 확인하세요")
	}
	operation := "create-stack"
	name := a.stackName(region)
	in := obj{"StackName": name}
	if region == hostRegion {
		in["Capabilities"] = []string{"CAPABILITY_IAM"}
	}
	var keys []string
	for key := range params {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var values []obj
	for _, key := range keys {
		values = append(values, obj{"ParameterKey": key, "ParameterValue": params[key]})
	}
	if old.StackId == "" {
		in["TemplateBody"] = a.template(region)
		in["Tags"] = []obj{{"Key": "TongmunOwner", "Value": a.owner}}
	} else {
		if err = a.inspectTemplate(ctx, old, region); err != nil {
			return siteStack{}, err
		}
		changed := false
		for _, key := range keys {
			allowed := key == "HomeCidr" || region == edgeRegion && key == "AllowExternal" || region == hostRegion && key == "CloudFrontSecurityGroupId"
			if !allowed {
				return siteStack{}, errors.New("승인 범위 밖 스택 변경")
			}
			changed = changed || old.param(key) != params[key]
		}
		if !changed {
			return old, nil
		}
		operation = "update-stack"
		in["StackName"] = old.StackId
		in["UsePreviousTemplate"] = true
		for _, p := range old.Parameters {
			if _, ok := params[p.ParameterKey]; !ok {
				values = append(values, obj{"ParameterKey": p.ParameterKey, "UsePreviousValue": true})
			}
		}
	}
	in["Parameters"] = values
	body, err := json.Marshal(in)
	if err != nil {
		return siteStack{}, err
	}
	fmt.Fprintf(a.out, "CloudFormation %s · %s 실행 중. 배포와 인증서 검증에 시간이 걸릴 수 있습니다.\n", name, operation)
	data, err := a.write(ctx, body, "cloudformation", operation, "--region", region, "--cli-input-json", "file:///dev/stdin")
	var resp struct{ StackId string }
	if err != nil || json.Unmarshal(data, &resp) != nil || resp.StackId == "" {
		if errors.Is(err, awsDenied) {
			return siteStack{}, fmt.Errorf("스택 %s의 cloudformation:%sStack 권한이 없습니다. 기존 IAM 정책과 실행 역할을 확인하세요", name, map[string]string{"create-stack": "Create", "update-stack": "Update"}[operation])
		}
		return siteStack{}, fmt.Errorf("CloudFormation %s 실패. %s 스택 권한과 이벤트를 확인하세요", operation, name)
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	result, err := a.readyStack(ctx, region, true)
	if err != nil {
		return siteStack{}, err
	}
	if result.StackId != resp.StackId || result.StackStatus == "UPDATE_ROLLBACK_COMPLETE" {
		return siteStack{}, errors.New("스택 변경이 완료되지 않았습니다")
	}
	for k, v := range params {
		if result.param(k) != v {
			return siteStack{}, fmt.Errorf("스택 %s 적용 불일치", k)
		}
	}
	return result, nil
}
func (a *remoteSite) inventory(ctx context.Context, uid string) error {
	a.owner = bootstrapID(uid, a.domain, a.accountID)
	var err error
	a.host, err = a.readyStack(ctx, hostRegion, false)
	if err != nil {
		return err
	}
	a.edge, err = a.readyStack(ctx, edgeRegion, false)
	if err != nil {
		return err
	}
	if a.edge.StackId != "" {
		a.web, err = savedWeb(a.edge)
		if err != nil {
			return err
		}
	}
	if a.host.StackId != "" {
		if err = a.inspectTemplate(ctx, a.host, hostRegion); err != nil {
			return err
		}
	} else {
		if a.edge.StackId != "" {
			return errors.New("기존 바스티온 스택이 없습니다. 외부 구성을 확인하세요")
		}
		image := hostImage
		if a.cloud != "" {
			image = strings.Replace(image, "arm64", "x86_64", 1)
		}
		if err = a.read(ctx, &a.image, "ssm:GetParameter", "arn:aws:ssm:"+hostRegion+"::parameter"+image, "ssm", "get-parameter", "--region", hostRegion, "--name", image, "--query", "Parameter.Value"); err != nil {
			return err
		}
		if !strings.HasPrefix(a.image, "ami-") || !awsResourceID.MatchString(a.image) {
			return errors.New("공식 AL2023 AMI를 확인하지 못했습니다")
		}
	}
	if a.edge.StackId != "" {
		if err = a.inspectTemplate(ctx, a.edge, edgeRegion); err != nil {
			return err
		}
		if a.edge.param("InstanceArn") == "" || a.edge.param("InstanceArn") != a.host.output("InstanceArn") {
			return errors.New("VPC 원본과 바스티온 스택이 일치하지 않습니다")
		}
		target := a.edge.output("DistributionDomain")
		if target == "" {
			return errors.New("CloudFront 배포 주소 누락")
		}
		return a.records(ctx, a.domain, a.zone, target)
	}
	if err = a.records(ctx, a.domain, a.zone, ""); err != nil {
		return err
	}
	if a.host.StackId == "" {
		var conflicts []string
		query := "ResourceRecordSets[?Name=='_acme-challenge." + a.domain + ".' && (Type=='TXT' || Type=='CNAME' || Type=='NS')].Type"
		if err = a.read(ctx, &conflicts, "route53:ListResourceRecordSets", "arn:aws:route53:::hostedzone/"+a.zone, "route53", "list-resource-record-sets", "--hosted-zone-id", a.zone, "--query", query); err != nil {
			return err
		}
		if len(conflicts) != 0 {
			return errors.New("기존 ACME 검증 레코드가 있어 덮어쓰지 않았습니다")
		}
	}
	var conflicts []string
	query := "DistributionList.Items[?contains(Aliases.Items || \x60[]\x60, '" + a.domain + "')].Id"
	if err = a.read(ctx, &conflicts, "cloudfront:ListDistributions", "*", "cloudfront", "list-distributions", "--query", query); err != nil {
		return err
	}
	if len(conflicts) != 0 {
		return errors.New("별도로 관리 중인 CloudFront 배포를 변경하지 않습니다")
	}
	return nil
}

func (a *remoteSite) provision(ctx context.Context, uid string) error {
	var err error
	cidr := a.homeIP + "/32"
	if a.host.StackId == "" {
		key, e := relayPublicKey(uid, a.domain)
		if e != nil {
			return e
		}
		bootFn := relayUserData
		if a.cloud != "" {
			bootFn = cloudUserData
		}
		boot, e := bootFn(key, a.homeIP, a.domain, a.zone)
		if e != nil {
			return e
		}
		if a.certMan {
			boot, e = certManBoot(boot, a.certKey, a.domain)
			if e != nil {
				return e
			}
		}
		var out bytes.Buffer
		zip := gzip.NewWriter(&out)
		if _, e = zip.Write([]byte(boot)); e != nil {
			return e
		}
		if e = zip.Close(); e != nil {
			return e
		}
		data := base64.StdEncoding.EncodeToString(out.Bytes())
		if len(data) > 8192 || len(data) > 4096 && !a.certMan {
			return errors.New("바스티온 초기 설정이 CloudFormation 파라미터 상한을 넘습니다")
		}
		params := map[string]string{"Domain": a.domain, "HostedZoneId": a.zone, "HomeCidr": cidr, "ImageId": a.image, "UserData": data}
		if a.certMan {
			n := min(4096, len(data))
			params["UserData"] = data[:n]
			params["OriginData"] = data[n:]
		}
		if a.cloud == "eks" {
			params["WorkerBoot"] = workerBoot(key)
		}
		a.host, err = a.apply(ctx, hostRegion, a.host, params)
		if err != nil {
			return err
		}
	}
	if a.edge.StackId == "" {
		params := map[string]string{"Domain": a.domain, "HostedZoneId": a.zone, "HomeCidr": a.webCIDR(), "InstanceArn": a.host.output("InstanceArn"), "OriginDomain": a.host.output("OriginDomain"), "AllowExternal": "Closed"}
		if a.web.scope != "" {
			params["WebScope"] = a.web.scope
		}
		a.edge, err = a.apply(ctx, edgeRegion, a.edge, params)
		if err != nil {
			return err
		}
	}
	if err = a.access(ctx, "Closed"); err != nil {
		return err
	}
	vpc := a.host.output("VpcId")
	if !strings.HasPrefix(vpc, "vpc-") || !awsResourceID.MatchString(vpc) {
		return errors.New("바스티온 VPC 식별자 오류")
	}
	var groups []string
	if err = a.read(ctx, &groups, "ec2:DescribeSecurityGroups", "*", "ec2", "describe-security-groups", "--region", hostRegion, "--filters", "Name=vpc-id,Values="+vpc, "Name=group-name,Values=CloudFront-VPCOrigins-Service-SG*", "--query", "SecurityGroups[].GroupId"); err != nil {
		return err
	}
	if len(groups) != 1 || !strings.HasPrefix(groups[0], "sg-") || !awsResourceID.MatchString(groups[0]) {
		return errors.New("CloudFront VPC 원본 보안 그룹이 한 개로 확인되지 않습니다")
	}
	st, err := a.apply(ctx, hostRegion, a.host, map[string]string{"HomeCidr": cidr, "CloudFrontSecurityGroupId": groups[0]})
	if err == nil {
		a.host = st
	}
	return err
}
