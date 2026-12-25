package desk

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
)

// 기존 DNS 정책을 보존하고, 초기 등록 Job을 선택하는 별도 정책을 더한다.
func (s *initSession) trustEgress(ctx context.Context, plan []installResource) ([]installResource, error) {
	const name = "trust-bootstrap-apiserver"
	index := -1
	for i, r := range plan {
		if r.kind != "NetworkPolicy" || r.ns != "tongmun" {
			continue
		}
		if r.name == name {
			return nil, errors.New("설치 묶음에 초기 등록 API 송신 정책이 중복됩니다")
		}
		if r.part == "trust" && r.name == "trust-bootstrap" {
			index = i
		}
	}
	if index < 0 {
		return plan, nil // 별도 신뢰 정책이 없는 수동 묶음은 변경하지 않는다.
	}
	svc, err := s.call(ctx, nil, "get", "service", "kubernetes", "-n", "default", "-o", "json")
	if err != nil {
		return nil, errors.New("초기 등록 송신 대상을 확인하지 못했습니다. default/kubernetes Service 조회 권한을 확인하세요")
	}
	endpoints, err := s.call(ctx, nil, "get", "endpointslices.discovery.k8s.io", "-n", "default", "-l", "kubernetes.io/service-name=kubernetes", "-o", "json")
	if err != nil {
		return nil, errors.New("초기 등록 송신 대상을 확인하지 못했습니다. default 네임스페이스의 EndpointSlice 목록 조회 권한을 확인하세요")
	}
	rules, err := apiEgressRules(svc, endpoints)
	if err != nil {
		return nil, err
	}
	r := installResource{part: "trust", kind: "NetworkPolicy", ns: "tongmun", name: name}
	r.phase = r.order()
	r.data = obj{
		"apiVersion": resourceKinds[r.kind], "kind": r.kind,
		"metadata": obj{"namespace": r.ns, "name": r.name},
		"spec": obj{
			"podSelector": obj{"matchLabels": obj{"app.kubernetes.io/name": "trust-bootstrap", "batch.kubernetes.io/job-name": "trust-bootstrap"}},
			"policyTypes": []any{"Egress"}, "egress": rules,
		},
	}
	return slices.Insert(plan, index+1, r), nil
}

type apiPort struct {
	Name, Protocol string
	Port           uint16
}

func httpsPort(ports []apiPort) uint16 {
	var port uint16
	for _, p := range ports {
		if p.Name == "https" && p.Protocol == "TCP" {
			if port != 0 || p.Port == 0 {
				return 0
			}
			port = p.Port
		}
	}
	return port
}

// DNAT 전후 어느 쪽에서 정책을 평가해도 VIP:443과 실제 API 주소:포트만 허용한다.
func apiEgressRules(svc, endpoints []byte) ([]any, error) {
	var service struct {
		Metadata struct{ Name, Namespace string }
		Spec     struct {
			Type, ClusterIP string
			ClusterIPs      []string
			Ports           []apiPort
		}
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Namespace string
				Labels    map[string]string
			}
			AddressType string
			Ports       []apiPort
			Endpoints   []struct {
				Addresses  []string
				Conditions struct{ Ready, Terminating *bool }
			}
		}
	}
	invalid := errors.New("default/kubernetes의 HTTPS Service 주소와 준비된 EndpointSlice IP·포트를 확인하세요. 초기 등록 송신을 허용하지 않았습니다")
	if json.Unmarshal(svc, &service) != nil || service.Metadata.Name != "kubernetes" || service.Metadata.Namespace != "default" ||
		service.Spec.Type != "ClusterIP" || httpsPort(service.Spec.Ports) != 443 || json.Unmarshal(endpoints, &list) != nil {
		return nil, invalid
	}
	var pairs []netip.AddrPort
	add := func(raw string, port uint16, family string) bool {
		addr, err := netip.ParseAddr(raw)
		if err != nil || !addr.IsGlobalUnicast() || addr.Is4In6() || addr.Zone() != "" || port == 0 {
			return false
		}
		if family != "" && !(family == "IPv4" && addr.Is4() || family == "IPv6" && addr.Is6()) {
			return false
		}
		pairs = append(pairs, netip.AddrPortFrom(addr, port))
		return true
	}
	if !add(service.Spec.ClusterIP, 443, "") {
		return nil, invalid
	}
	for _, raw := range service.Spec.ClusterIPs {
		if !add(raw, 443, "") {
			return nil, invalid
		}
	}
	vips := len(pairs)
	for _, item := range list.Items {
		if item.Metadata.Namespace != "default" || item.Metadata.Labels["kubernetes.io/service-name"] != "kubernetes" || item.AddressType == "" {
			return nil, invalid
		}
		port := httpsPort(item.Ports)
		for _, ep := range item.Endpoints {
			c := ep.Conditions
			if c.Ready == nil || !*c.Ready || c.Terminating != nil && *c.Terminating {
				continue
			}
			for _, raw := range ep.Addresses {
				if !add(raw, port, item.AddressType) {
					return nil, invalid
				}
			}
		}
	}
	if len(pairs) == vips {
		return nil, invalid
	}
	slices.SortFunc(pairs, netip.AddrPort.Compare)
	var rules []any
	for _, pair := range slices.Compact(pairs) {
		ip := pair.Addr()
		rules = append(rules, obj{
			"to":    []any{obj{"ipBlock": obj{"cidr": netip.PrefixFrom(ip, ip.BitLen()).String()}}},
			"ports": []any{obj{"protocol": "TCP", "port": json.Number(strconv.Itoa(int(pair.Port())))}},
		})
	}
	return rules, nil
}
