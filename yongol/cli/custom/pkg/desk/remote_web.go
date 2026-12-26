package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

// AWS WAFv2 CountryCode. ME와 명령 me가 겹치므로 몬테네그로는 country:me도 지원한다.
const webCountries = " AF AX AL DZ AS AD AO AI AQ AG AR AM AW AU AT AZ BS BH BD BB BY BE BZ BJ BM BT BO BQ BA BW BV BR IO BN BG BF BI KH CM CA CV KY CF TD CL CN CX CC CO KM CG CD CK CR CI HR CU CW CY CZ DK DJ DM DO EC EG SV GQ ER EE ET FK FO FJ FI FR GF PF TF GA GM GE DE GH GI GR GL GD GP GU GT GG GN GW GY HT HM VA HN HK HU IS IN ID IR IQ IE IM IL IT JM JP JE JO KZ KE KI KP KR KW KG LA LV LB LS LR LY LI LT LU MO MK MG MW MY MV ML MT MH MQ MR MU YT MX FM MD MC MN ME MS MA MZ MM NA NR NP NL NC NZ NI NE NG NU NF MP NO OM PK PW PS PA PG PY PE PH PN PL PT PR QA RE RO RU RW BL SH KN LC MF PM VC WS SM ST SA SN RS SC SL SG SX SK SI SB SO ZA GS SS ES LK SD SR SJ SZ SE CH SY TW TJ TZ TH TL TG TK TO TT TN TR TM TC TV UG UA AE GB US UM UY UZ VU VE VN VG VI WF EH YE ZM ZW XK "
const webAll = "ALL"
const webSelf = "SELF"

func webCountry(v string) bool { return len(v) == 2 && strings.Contains(webCountries, " "+v+" ") }

type webAccess struct{ scope, ip string }

func (w webAccess) description() string {
	switch w.scope {
	case webAll:
		return "지역·IP 제한 없음"
	case webSelf:
		return "설치 PC 공인 IPv4 " + w.ip + "/32만"
	case "":
		return "기존 한국 한정 설정"
	default:
		return "국가 " + w.scope + "만 (국가 미확인 차단)"
	}
}
func (a *remoteSite) permitSelectedWeb() bool {
	facts := tm.NewContext()
	facts.Set("web", obj{"scope": a.web.scope, "country": webCountry(a.web.scope), "checked": a.anonymousChecked, "approved": a.approved})
	world, _ := policy.CheckingPermitWorldWeb(facts, nil)
	country, _ := policy.CheckingPermitCountryWeb(facts, nil)
	return world > 0 || country > 0
}
func currentWebIP(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://checkip.amazonaws.com/", nil)
	if err != nil {
		return "", err
	}
	cl := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65))
	if err != nil || resp.StatusCode != 200 || len(data) > 64 {
		return "", errors.New("공인 IPv4 확인 실패")
	}
	return strings.TrimSpace(string(data)), nil
}
func (s *initSession) chooseWebAccess(ctx context.Context, lookup func(context.Context) (string, error)) (webAccess, error) {
	for {
		raw, e := s.modeAnswer(ctx, "웹 접속 제한을 선택하세요. Enter는 지역·IP 제한 없음, me는 설치 PC의 공인 IPv4만, kr 등 국가코드는 해당 국가만 허용합니다. 몬테네그로는 country:me. Google 로그인과 2단계 인증은 필수이며 SSH 설정은 별도입니다. 취소 [q]")
		if e != nil {
			return webAccess{}, e
		}
		switch {
		case raw == "":
			return webAccess{scope: webAll}, nil
		case strings.EqualFold(raw, "me"):
			ip, err := lookup(ctx)
			if err == nil && relayPublicIP(ip) {
				return webAccess{scope: webSelf, ip: ip}, nil
			}
			fmt.Fprintln(s.out, "설치 PC의 공인 IPv4를 확인하지 못했습니다. 웹 접속 제한을 다시 선택하세요.")
		case strings.EqualFold(raw, "country:me"):
			return webAccess{scope: "ME"}, nil
		case len(raw) == 2 && webCountry(strings.ToUpper(raw)):
			return webAccess{scope: strings.ToUpper(raw)}, nil
		default:
			fmt.Fprintln(s.out, "유효한 두 글자 국가코드 또는 me를 입력하세요.")
		}
	}
}
func (a *remoteSite) webCIDR() string {
	if a.web.scope == webSelf {
		return a.web.ip + "/32"
	}
	return a.homeIP + "/32"
}
func savedWeb(st siteStack) (webAccess, error) {
	w := webAccess{scope: st.param("WebScope")}
	switch w.scope {
	case "", webAll:
		return w, nil
	case webSelf:
		cidr := st.param("HomeCidr")
		w.ip = strings.TrimSuffix(cidr, "/32")
		if w.ip != cidr && relayPublicIP(w.ip) {
			return w, nil
		}
	default:
		if webCountry(w.scope) {
			return w, nil
		}
	}
	return webAccess{}, errors.New("기존 웹 접속 범위를 확인하지 못했습니다")
}
func (w webAccess) template() string {
	if w.scope == "" {
		return globalStack
	}
	var doc obj
	if json.Unmarshal([]byte(globalStack), &doc) != nil {
		return ""
	}
	child(doc, "Parameters")["WebScope"] = obj{"Type": "String", "AllowedValues": []string{w.scope}}
	rule := object(array(object(array(child(doc, "Resources", "Access", "Properties"), "Rules")[1]), "Fn::If")[1])
	statements := array(child(rule, "Statement", "AndStatement"), "Statements")
	host := statements[1]
	ip := array(object(statements[2]), "Fn::If")[1]
	pair := obj{"AndStatement": obj{"Statements": []any{host, ip}}}
	switch w.scope {
	case webAll:
		rule["Statement"] = obj{"Fn::If": []any{"VerifyOnly", pair, host}}
	case webSelf:
		rule["Statement"] = pair
	default:
		if !webCountry(w.scope) {
			return ""
		}
		child(object(statements[0]), "GeoMatchStatement")["CountryCodes"] = []obj{{"Ref": "WebScope"}}
	}
	raw, _ := json.Marshal(doc)
	return string(raw)
}

// 먼저 조회하는 범위는 설치 계획 표시 전용이다. 변경 전에 inventory가 소유권과 템플릿을 다시 검증한다.
func (s *initSession) planWeb(ctx context.Context) error {
	a := s.remote
	raw, e := a.run(ctx, "cloudformation", "describe-stacks", "--stack-name", a.stackName(edgeRegion), "--region", edgeRegion, "--query", "Stacks[0]")
	if errors.Is(e, awsMissingStack) {
		a.web, e = s.chooseWebAccess(ctx, currentWebIP)
		return e
	}
	var st siteStack
	if e != nil || json.Unmarshal(raw, &st) != nil || st.StackId == "" || st.param("Domain") != a.domain || st.param("HostedZoneId") != a.zone {
		return errors.New("기존 웹 접속 설정 확인 실패")
	}
	a.web, e = savedWeb(st)
	if e == nil {
		fmt.Fprintln(s.out, "기존 웹 접속 범위를 유지합니다.", a.web.description())
	}
	return e
}

func (a *remoteSite) selectedLevel() string {
	if a.web.scope == webSelf {
		return "Self"
	}
	if a.web.scope == webAll {
		return "Worldwide"
	}
	if webCountry(a.web.scope) {
		return "Country-" + a.web.scope
	}
	return ""
}
