package desk

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const testAPIService = `{"metadata":{"name":"kubernetes","namespace":"default"},"spec":{"type":"ClusterIP","clusterIP":"10.43.0.1","clusterIPs":["10.43.0.1"],"ports":[{"name":"https","protocol":"TCP","port":443}]}}`
const testAPISlices = `{"items":[{"metadata":{"namespace":"default","labels":{"kubernetes.io/service-name":"kubernetes"}},"addressType":"IPv4","ports":[{"name":"https","protocol":"TCP","port":6443}],"endpoints":[{"conditions":{"ready":true},"addresses":["172.17.0.2"]},{"conditions":{"ready":false},"addresses":["172.17.0.3"]},{"conditions":{"ready":true,"terminating":true},"addresses":["172.17.0.4"]}]}]}`

func TestInitTrustEgress(t *testing.T) {
	s := &initSession{current: "test", run: func(_ context.Context, data []byte, args ...string) ([]byte, error) {
		if len(data) != 0 || args[1] != "test" {
			t.Fatal("unexpected write or context")
		}
		switch strings.Join(args[3:], " ") {
		case "get service kubernetes -n default -o json":
			return []byte(testAPIService), nil
		case "get endpointslices.discovery.k8s.io -n default -l kubernetes.io/service-name=kubernetes -o json":
			return []byte(testAPISlices), nil
		default:
			t.Fatal("unexpected request")
		}
		return nil, nil
	}}
	dns := installResource{kind: "NetworkPolicy", ns: "tongmun", name: "trust-bootstrap", part: "trust", phase: 5}
	plan, err := s.trustEgress(t.Context(), []installResource{dns, {phase: 10}})
	if err != nil || len(plan) != 3 || !reflect.DeepEqual(plan[0], dns) || plan[2].phase != 10 {
		t.Fatal("plan", err)
	}
	r := plan[1]
	if r.label() != "tongmun/NetworkPolicy/trust-bootstrap-apiserver" || r.phase != 5 || !r.scoped() || r.private() != nil {
		t.Fatal("unexpected scope")
	}
	want, err := bundleJSON([]byte(`{"podSelector":{"matchLabels":{"app.kubernetes.io/name":"trust-bootstrap","batch.kubernetes.io/job-name":"trust-bootstrap"}},"policyTypes":["Egress"],"egress":[{"to":[{"ipBlock":{"cidr":"10.43.0.1/32"}}],"ports":[{"protocol":"TCP","port":443}]},{"to":[{"ipBlock":{"cidr":"172.17.0.2/32"}}],"ports":[{"protocol":"TCP","port":6443}]}]}`))
	if err != nil || !reflect.DeepEqual(child(r.data, "spec"), want) {
		t.Fatal("unexpected egress")
	}
	raw, _ := json.Marshal(r.data)
	got, _ := bundleJSON(raw)
	if !r.matches(object(got)) {
		t.Fatal("policy mismatch after roundtrip")
	}
	if _, err = s.trustEgress(t.Context(), plan); err == nil {
		t.Fatal("duplicate policy")
	}
	s.run = func(context.Context, []byte, ...string) ([]byte, error) { return nil, errors.New("sensitive") }
	if _, err = s.trustEgress(t.Context(), []installResource{dns}); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("lookup failure")
	}
}

func TestInitTrustEndpointValidation(t *testing.T) {
	for _, change := range [][2]string{{"172.17.0.2", "0.0.0.0/0"}, {"172.17.0.2", "127.0.0.1"}, {"IPv4", "IPv6"}, {"TCP", "UDP"}, {"6443", "0"}, {"6443", "65536"}, {"https", "other"}, {"default", "other"}, {"true", "false"}, {"service-name", "unrelated"}} {
		bad := strings.ReplaceAll(testAPISlices, change[0], change[1])
		if _, err := apiEgressRules([]byte(testAPIService), []byte(bad)); err == nil {
			t.Errorf("accepted %v", change)
		}
	}
	v6 := strings.NewReplacer("IPv4", "IPv6", "172.17.0.2", "fd00::2").Replace(testAPISlices)
	data, err := apiEgressRules([]byte(testAPIService), []byte(v6))
	raw, _ := json.Marshal(data)
	if err != nil || !strings.Contains(string(raw), "fd00::2/128") {
		t.Fatal("IPv6", err)
	}
}
