package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func installKit(t *testing.T) *bundleKit {
	t.Helper()
	k := newBundleKit(t)
	for _, part := range initComponents {
		var items []string
		add := func(v obj) {
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, string(data))
		}
		if part != "trust" {
			add(obj{"kind": "Namespace", "apiVersion": "v1", "metadata": obj{"name": part}})
		}
		workload := func(kind, ns, name string) {
			c := obj{"name": name, "image": bundleTestImage(part), "imagePullPolicy": "Never", "securityContext": obj{"runAsNonRoot": true, "allowPrivilegeEscalation": false}, "resources": obj{"requests": obj{"cpu": "1m", "memory": "4Mi"}, "limits": obj{"cpu": "100m", "memory": "32Mi"}}}
			spec := obj{"template": obj{"spec": obj{"containers": []any{c}}}}
			pod := child(spec, "template", "spec")
			if name == "roleman" {
				pod["volumes"] = []any{obj{"secret": obj{"secretName": "roleman-tls"}}, obj{"secret": obj{"secretName": "roleman-db"}}}
				c["env"] = []any{obj{"name": "ROLEMAN_ADMIN_EMAILS", "valueFrom": obj{"configMapKeyRef": obj{"name": "roleman-access", "key": "admin-emails"}}}, obj{"name": "ROLEMAN_BOOTSTRAP_TRMAN", "valueFrom": obj{"configMapKeyRef": obj{"name": "roleman-access", "key": "bootstrap-trman"}}}}
				for n, port := range map[string]int{"roleman": 8443, "roleman-web": 8080} {
					add(obj{"kind": "Service", "apiVersion": "v1", "metadata": obj{"namespace": "roleman", "name": n}, "spec": obj{"ports": []any{obj{"port": port}}}})
				}
			}
			if name == "tongmun" {
				pod["volumes"] = []any{obj{"secret": obj{"secretName": "tongmun-roleman-tls"}}, obj{"configMap": obj{"name": "tongmun-roleman-routes"}}}
				c["env"] = []any{obj{"name": "TONGMUN_ROLEMAN_URL", "value": "https://roleman.roleman.svc:8443/v1/authorize"}, obj{"name": "TONGMUN_ROLEMAN_ROUTES", "value": "/routes"}}
			}
			if kind != "Job" {
				spec["replicas"] = 1
				c["readinessProbe"] = obj{"tcpSocket": obj{"port": 8443}}
			}
			add(obj{"kind": kind, "apiVersion": resourceKinds[kind], "metadata": obj{"name": name, "namespace": ns}, "spec": spec})
		}
		switch part {
		case "postgres":
			workload("StatefulSet", part, part)
		case "trust":
			workload("Job", "tongmun", "trust-bootstrap")
			workload("Job", "tongmun", "verify-bootstrap")
		case "cert-manager":
			for _, name := range []string{"cert-manager", "cert-manager-webhook", "cert-manager-cainjector"} {
				workload("Deployment", part, name)
			}
		default:
			if part == "msgman" {
				workload("Job", part, "sql-bootstrap")
			}
			workload("Deployment", part, appName(part))
		}
		k.files[part] = bundleTestList(items...)
	}
	return k
}

type simKube struct {
	t       *testing.T
	items   map[string]obj
	created []string
	stop    string
	blocked bool
	missing string
	calls   int
}

func (m *simKube) run(ctx context.Context, data []byte, args ...string) ([]byte, error) {
	m.t.Helper()
	if args[0] == "config" {
		return []byte("test"), nil
	}
	if args[0] != "--context" || args[1] != "test" {
		m.t.Fatal("wrong cluster")
	}
	args = args[3:]
	switch args[0] {
	case "version":
		return []byte("{\"serverVersion\":{\"gitVersion\":\"v1.34.0+k3s1\"}}"), nil
	case "get":
		if args[2] == m.missing {
			return nil, nil
		}
		if args[2] == "kube-system" {
			return []byte("uid-123"), nil
		}
		if args[2] == "roleman-access" {
			return json.Marshal(obj{"data": obj{"admin-emails": "owner@example.org", "bootstrap-trman": "true"}})
		}
		if args[2] == "tongmun-roleman-routes" {
			files := obj{}
			for service, paths := range requiredRoutes {
				var ops []obj
				for path, id := range paths {
					method, uri, _ := strings.Cut(path, " ")
					ops = append(ops, obj{"method": method, "path": uri, "operation_id": id})
				}
				data, _ := json.Marshal(obj{"schema": "yongol-authz/v1", "service": service, "operations": ops})
				files[service+".json"] = string(data)
			}
			return json.Marshal(obj{"data": files})
		}
		if args[1] == "secret" {
			if !slices.Contains(args, "name") {
				m.t.Fatal("secret values requested")
			}
			return []byte("secret/preserved"), nil
		}
		item := m.items[args[1]+"/"+args[2]]
		if item == nil {
			return nil, nil
		}
		return json.Marshal(item)
	case "create":
		m.calls++
		v, err := bundleJSON(data)
		if err != nil {
			m.t.Fatal(err)
		}
		item := object(v)
		kind := strings.ToLower(word(item, "kind"))
		name := word(child(item, "metadata"), "name")
		if name == m.stop {
			return nil, errors.New("synthetic interruption")
		}
		key := kind + "/" + name
		if m.items[key] != nil {
			m.t.Fatal("existing resource overwritten", key)
		}
		if kind == "job" && name == "trust-bootstrap" && !bytes.Contains(data, []byte("owner@example.org")) {
			m.t.Fatal("missing admin")
		}
		m.created = append(m.created, key)
		child(item, "metadata")["generation"] = 1
		condition := "Complete"
		if strings.HasPrefix(name, "verify-bootstrap-") && m.blocked {
			condition = "Failed"
		}
		item["status"] = obj{"observedGeneration": 1, "replicas": 1, "updatedReplicas": 1, "readyReplicas": 1, "conditions": []any{obj{"type": condition, "status": "True"}}}
		m.items[key] = item
		return nil, nil
	default:
		m.t.Fatal("unexpected invocation", args[0])
	}
	return nil, nil
}
func runInstall(t *testing.T, k *bundleKit, m *simKube, admin, response string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	d := desk{in: strings.NewReader(response), out: &out, pause: func(context.Context, time.Duration) error { return errors.New("not ready") }}
	err := startInstall(t.Context(), d, options{"bundle": k.dir, "email": admin}, m.run)
	return out.String(), err
}
func TestInitGoogleEmail(t *testing.T) {
	k := installKit(t)
	k.write(t)
	const prompt = "최초 관리자로 사용할 Google 계정의 이메일을 입력하세요."
	for _, input := range []struct {
		arg, answer string
		ask, valid  bool
	}{
		{"", "Owner@Example.org\n", true, true},
		{"owner@example.org", "", false, true},
		{"", "bad input\n", true, false},
		{"nobody", "", false, false},
	} {
		m := &simKube{t: t, items: map[string]obj{}}
		out, err := runInstall(t, k, m, input.arg, input.answer)
		if err == nil || m.calls != 0 || strings.Contains(out, prompt) != input.ask || strings.Contains(out, "Google 로그인 설정") != input.valid {
			t.Fatal("Google 계정 안내 또는 승인 전 중단 불일치")
		}
	}
}

func TestInitApprovalResumeAndFreshEvidence(t *testing.T) {
	k := installKit(t)
	k.write(t)

	m := &simKube{t: t, items: map[string]obj{}}
	admin := "owner@example.org"
	approve := "\n"
	for _, s := range []string{"", "no\n", "uid-123\nno\n"} {
		if _, err := runInstall(t, k, m, admin, s); err == nil || m.calls != 0 {
			t.Fatal("no consent", err)
		}
	}
	m.stop = "msgman"
	if _, err := runInstall(t, k, m, admin, approve); err == nil || !strings.Contains(err.Error(), "msgman") {
		t.Fatal("interruption", err)
	}
	m.stop = ""
	m.blocked = true
	if out, err := runInstall(t, k, m, admin, approve); err == nil || strings.Contains(out, "마쳤습니다") ||
		!strings.Contains(err.Error(), "새 검증 Job") || !strings.Contains(err.Error(), "get job verify-bootstrap-") {
		t.Fatal("no proof", err)
	}
	m.blocked = false
	if out, err := runInstall(t, k, m, admin, approve); err != nil || !strings.Contains(out, "마쳤습니다") {
		t.Fatal("resume", err)
	}
	var previous = -1
	for _, name := range []string{"job/trust-bootstrap", "job/sql-bootstrap", "deployment/msgman", "deployment/roleman", "deployment/tongmun"} {
		index := slices.Index(m.created, name)
		if index <= previous {
			t.Fatalf("initialization order for %s", name)
		}
		previous = index
	}
	n := len(m.created)
	if _, err := runInstall(t, k, m, admin, approve); err != nil || len(m.created) != n+1 || !strings.Contains(m.created[n], "verify-bootstrap-") {
		t.Fatal("idempotency", err)
	}
	if _, err := runInstall(t, k, m, "new@example.org", approve); err == nil || len(m.created) != n+1 {
		t.Fatal("administrator change", err)
	}
}

func TestInitFailedBootstrapGuidance(t *testing.T) {
	k := installKit(t)
	k.write(t)
	for _, tc := range []struct{ ns, name, condition, reason, want string }{
		{"msgman", "sql-bootstrap", "Failed", "BackoffLimitExceeded", "파드 재시도 한도"},
		{"tongmun", "trust-bootstrap", "FailureTarget", "DeadlineExceeded", "실행 제한 시간"},
		{"tongmun", "trust-bootstrap", "Failed", "sensitive-reason", "Kubernetes가 작업 실패"},
	} {
		t.Run(tc.name+"/"+tc.condition, func(t *testing.T) {
			m := &simKube{t: t, items: map[string]obj{}}
			const admin = "owner@example.org"
			if _, err := runInstall(t, k, m, admin, "\n"); err != nil {
				t.Fatal(err)
			}
			n := m.calls
			job := m.items["job/"+tc.name]
			job["status"] = obj{"conditions": []any{obj{"type": tc.condition, "status": "True", "reason": tc.reason, "message": "sensitive-message"}}}
			out, err := runInstall(t, k, m, admin, "\n")
			if err == nil || m.calls != n {
				t.Fatal("failed Job must stop installation without replacement", err)
			}
			for _, want := range []string{tc.ns + "/Job/" + tc.name, tc.want, "다시 실행되지 않습니다", "--context='test' -n " + tc.ns + " get job " + tc.name, "get pods -l job-name=" + tc.name, "exitCode"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("missing %s in %v", want, err)
				}
			}
			for _, bad := range []string{"sensitive-", "원인을 해결하고 같은 묶음으로 다시 실행하세요", " logs ", " describe ", " delete "} {
				if strings.Contains(out+err.Error(), bad) {
					t.Fatalf("unsafe diagnostic %q", bad)
				}
			}
			// 실패한 파드 수만으로는 Job의 최종 실패를 확정할 수 없다.
			job["status"] = obj{"failed": 1, "conditions": []any{obj{"type": "Failed", "status": "False"}}}
			if _, err = runInstall(t, k, m, admin, "\n"); err == nil || !strings.Contains(err.Error(), "완료 대기") || strings.Contains(err.Error(), "다시 실행되지 않습니다") {
				t.Fatal("pending Job status", err)
			}
		})
	}
}

func TestInitLocalJobChecks(t *testing.T) {
	s := initSession{localServer: true, authenticate: validateSudo, current: "team's cluster"}
	r := installResource{ns: "msgman", name: "sql-bootstrap", kind: "Job"}
	commands := s.jobChecks(r)
	want := "sudo " + k3sBinary + " kubectl --kubeconfig=" + k3sConfig + ` --context='team'"'"'s cluster' -n msgman get `
	if strings.Count(commands, want) != 2 {
		t.Fatal(commands)
	}
}

func TestInitNetworkPolicyRoundTrip(t *testing.T) {
	for _, direction := range []string{"Ingress", "Egress"} {
		key := strings.ToLower(direction)
		types := []any{"Ingress", "Egress"}
		plan := obj{"policyTypes": types, key: []any{}, "podSelector": obj{"matchLabels": obj{"app": "db"}}}
		r := installResource{kind: "NetworkPolicy", data: obj{"spec": plan}}
		got := obj{"spec": obj{"policyTypes": types, "podSelector": plan["podSelector"]}}
		spec := child(got, "spec")
		if !r.matches(got) || spec[key] != nil {
			t.Fatal("API omitempty must not alter the policy", key)
		}
		spec[key] = []any{obj{}}
		if r.matches(got) {
			t.Fatal("allow-all rule accepted", key)
		}
		delete(spec, key)
		spec["policyTypes"] = []any{"Ingress"}
		if r.matches(got) {
			t.Fatal("changed directions accepted")
		}
		plan["policyTypes"] = []any{}
		spec["policyTypes"] = []any{}
		if r.matches(got) {
			t.Fatal("missing direction was not explicit", key)
		}
		plan["policyTypes"], spec["policyTypes"] = types, types
		r.kind = "ConfigMap"
		if r.matches(got) {
			t.Fatal("normalization leaked to other resources")
		}
		r.kind = "NetworkPolicy"
		plan[key] = []any{obj{}}
		if r.matches(got) {
			t.Fatal("missing nonempty rule accepted", key)
		}
	}
}
func TestInitNoHostChanges(t *testing.T) {
	for _, input := range []string{"", "k3s 검토\n"} {
		var output bytes.Buffer
		if err := startInstall(t.Context(), desk{in: strings.NewReader(input), out: &output}, nil, nil); err == nil || !strings.Contains(output.String(), "\ntongctl init\n") || !strings.Contains(output.String(), "로컬 설치는 이메일 없이") || strings.Contains(output.String(), "sudo sh") {
			t.Fatal(err)
		}
	}
}
func TestInitRejectsIncompleteOrExposed(t *testing.T) {
	for i, modify := range []func(*bundleKit){
		func(k *bundleKit) {
			k.files["roleman"] = strings.Replace(k.files["roleman"], "roleman-web", "other", 1)
		},
		func(k *bundleKit) {
			k.files["roleman"] = strings.Replace(k.files["roleman"], "bootstrap-trman", "other", 1)
		},
		func(k *bundleKit) {
			k.files["tongmun"] = strings.Replace(k.files["tongmun"], "tongmun-roleman-tls", "other", 1)
		},
		func(k *bundleKit) {
			k.files["msgman"] = strings.ReplaceAll(k.files["msgman"], "\"replicas\":1", "\"replicas\":2")
		},
		func(k *bundleKit) {
			k.files["frontman"] = strings.Replace(k.files["frontman"], "\"containers\":", "\"hostNetwork\":true,\"containers\":", 1)
		},
		func(k *bundleKit) {
			k.files["auditman"] = strings.Replace(k.files["auditman"], "readinessProbe", "noProbe", 1)
		},
		func(k *bundleKit) {
			k.files["trust"] = strings.Replace(k.files["trust"], "verify-bootstrap", "other", 1)
		},
		func(k *bundleKit) {
			k.files["gateman"] = strings.Replace(k.files["gateman"], "\"Namespace\"", "\"Secret\"", 1)
		},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			k := installKit(t)
			modify(k)
			k.write(t)
			b, err := readBundle(k.dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = initPlan(b, "owner@example.org"); err == nil {
				t.Fatal("bad plan")
			}
		})
	}
}
func TestInitPreservesCertificate(t *testing.T) {
	m := &simKube{t: t, items: map[string]obj{}}
	s := initSession{run: m.run, current: "test", uid: "uid-123"}
	r := installResource{kind: "Certificate", name: "tls", ns: "tongmun", data: obj{"spec": obj{"secretName": "preserved"}}}
	if err := s.ensure(t.Context(), r); err == nil || m.calls != 0 {
		t.Fatal(err)
	}
}

func TestInitRolemanPrerequisites(t *testing.T) {
	k := installKit(t)
	k.write(t)

	for _, missing := range []string{"roleman-tls", "roleman-db", "tongmun-roleman-tls", "roleman-access", "tongmun-roleman-routes"} {
		m := &simKube{t: t, missing: missing, items: map[string]obj{}}
		_, err := runInstall(t, k, m, "owner@example.org", "yes\n")
		if err == nil || m.calls != 0 || !strings.Contains(err.Error(), missing) {
			t.Fatalf("%s: %v", missing, err)
		}
	}
}

func TestInitRetryGuide(t *testing.T) {
	var out bytes.Buffer
	err := startInstall(t.Context(), desk{in: strings.NewReader(""), out: &out}, options{"bundle": "./my files", "email": "a@example.org"}, nil)
	if err == nil || !strings.Contains(out.String(), "tongctl init a@example.org --bundle './my files'") {
		t.Fatal(out.String())
	}
}

func TestInitConfirmation(t *testing.T) {
	k := installKit(t)
	k.write(t)
	m := &simKube{t: t, items: map[string]obj{}}
	const prompt = "설치를 진행하시겠습니까? [Y/n]"
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		d := desk{in: strings.NewReader("wrong\nN\n"), out: &out}
		err := startInstall(t.Context(), d, options{"email": "owner@example.org", "bundle": k.dir, "verbose": verbose}, m.run)
		text := out.String()
		if err == nil || !strings.Contains(err.Error(), "취소") || m.calls != 0 || strings.Count(text, prompt) != 2 || strings.Contains(text, "uid-123") != verbose || strings.Contains(text, "spiffe://") != verbose || !strings.Contains(text, "owner@example.org") || !strings.Contains(text, "msgman") || strings.Contains(text, "UID를 입력") || strings.Contains(text, "설치 <SHA256") {
			t.Fatal("설치 확인 화면 불일치", verbose, err, text)
		}
	}
	var out bytes.Buffer
	seen := 0
	check := func(ctx context.Context, data []byte, args ...string) ([]byte, error) {
		if slices.Contains(args, "kube-system") {
			seen++
			if seen == 2 {
				return []byte("changed-uid"), nil
			}
		}
		return m.run(ctx, data, args...)
	}
	err := startInstall(t.Context(), desk{in: strings.NewReader("Y\n"), out: &out}, options{"email": "owner@example.org", "bundle": k.dir}, check)
	if err == nil || !strings.Contains(err.Error(), "클러스터가 변경") || seen != 2 || m.calls != 0 || strings.Count(out.String(), prompt) != 1 {
		t.Fatal("설치 승인 직후 대상 변경 검사 실패", err)
	}
}

func TestInitProgress(t *testing.T) {
	k := installKit(t)
	k.write(t)
	for _, verbose := range []bool{false, true} {
		m := &simKube{t: t, items: map[string]obj{}}
		var out bytes.Buffer
		d := desk{in: strings.NewReader("y\n"), out: &out}
		if err := startInstall(t.Context(), d, options{"email": "owner@example.org", "bundle": k.dir, "verbose": verbose}, m.run); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		last := -1
		for _, step := range []string{"[1/5]", "[2/5]", "[3/5]", "[4/5]", "[5/5]"} {
			i := strings.Index(text, step)
			if i <= last || strings.Count(text, step) != 1 {
				t.Fatal(step, text)
			}
			last = i
		}
		if strings.Contains(text, "확인 Namespace/") != verbose || strings.Contains(text, "확인 tongmun/Deployment/") != verbose {
			t.Fatal(verbose, text)
		}
	}
}

func TestInitLocalRegistryRoutes(t *testing.T) {
	k := &simKube{t: t}
	raw, err := k.run(t.Context(), nil, "--context", "test", "--request-timeout=10s", "get", "configmap", "tongmun-roleman-routes")
	var cm obj
	if err != nil || json.Unmarshal(raw, &cm) != nil {
		t.Fatal("route map")
	}
	plan := []installResource{{kind: "ConfigMap", ns: "tongmun", name: "tongmun-roleman-routes", data: cm}}
	if managed, err := managedInputs(plan, false); err != nil || !managed {
		t.Fatal("고급 설치의 기존 경로가 거절됨", err)
	}
	data := child(cm, "data")
	var tr obj
	if err := json.Unmarshal([]byte(word(data, "trman.json")), &tr); err != nil {
		t.Fatal(err)
	}
	if _, err := managedInputs(plan, true); err == nil {
		t.Fatal("로컬 현황판 경로 누락 허용")
	}
	// 명령 전용 ReadStatus 경로가 없어도 웹 현황판을 열 수 있다.
	tr["operations"] = append(array(tr, "operations"), obj{"method": "GET", "path": "/trman/", "operation_id": "RegistryPage"})
	b, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	data["trman.json"] = string(b)
	for name, id := range map[string]string{"msgman": "StatusPage", "gateman": "ReadPage", "auditman": "AuditPage"} {
		if _, err := managedInputs(plan, true); err == nil {
			t.Fatal("로컬 전용 명세 누락 허용")
		}
		raw, _ := json.Marshal(obj{"schema": "yongol-authz/v1", "service": name, "operations": []obj{{"method": "GET", "path": "/" + name + "/", "operation_id": id}}})
		data[name+".json"] = string(raw)
	}
	if managed, err := managedInputs(plan, true); err != nil || !managed {
		t.Fatal("로컬 현황판 경로 확인 실패", err)
	}
	if len(requiredRoutes["trman"]) != 1 {
		t.Fatal("고급 설치 요건이 변경됨")
	}
}

func TestInitLocalWebServices(t *testing.T) {
	var plan []installResource
	for _, pair := range [][2]string{{"frontman", "frontman"}, {"roleman", "roleman-web"}, {"trman", "trman"}, {"msgman", "msgman"}, {"gateman", "gateman"}, {"auditman", "auditman"}} {
		plan = append(plan, installResource{ns: pair[0], name: pair[1], kind: "Service", data: obj{"spec": obj{"ports": []any{obj{"port": json.Number("8080")}}}}})
	}
	if err := checkLocalWebApps(plan); err != nil {
		t.Fatal(err)
	}
	for i := range plan {
		port := object(array(child(plan[i].data, "spec"), "ports")[0])
		port["protocol"] = "UDP"
		if err := checkLocalWebApps(plan); err == nil {
			t.Fatal("UDP 허용")
		}
		port["protocol"] = "TCP"
		if err := checkLocalWebApps(slices.Delete(slices.Clone(plan), i, i+1)); err == nil {
			t.Fatal("필수 화면 서비스 누락 허용")
		}
	}
}

func TestInitLocalInstalledSnapshot(t *testing.T) {
	b := &initBundle{}
	for _, name := range initComponents {
		b.Parts = append(b.Parts, initPart{Name: name, Version: "0.0.1"})
	}
	b.Parts[3].Version = "1.2.3"
	var plan []installResource
	for _, app := range webAppsFor(true) {
		plan = append(plan, installResource{ns: app.namespace, name: app.service, kind: "Service", data: obj{"spec": obj{"ports": []any{obj{"port": 8080}}}}})
	}
	catalog := installResource{part: "trman", ns: "trman", name: "trman-catalog-example", kind: "ConfigMap", data: obj{"immutable": true, "data": obj{"catalog.json": `{"items":[]}`}}}
	if err := localWebPlan(plan, b); err == nil || !strings.Contains(err.Error(), "installed.json") {
		t.Fatal("로컬 카탈로그 누락 허용", err)
	}
	plan = append(plan, catalog)
	last := len(plan) - 1
	if err := localWebPlan(plan, b); err == nil || !strings.Contains(err.Error(), "installed.json") || len(child(plan[last].data, "data")) != 1 {
		t.Fatal("로컬 설치 명부 누락 허용 또는 원본 변경", err)
	}
	original := child(catalog.data, "data")
	original["installed.json"] = `{"items":[]}`
	remote := []installResource{catalog}
	if err := initialRegistry(remote, b); err != nil {
		t.Fatal(err)
	}
	if err := localWebPlan(plan, b); err != nil {
		t.Fatal(err)
	}
	fields := child(plan[last].data, "data")
	if fields["installed.json"] != child(remote[0].data, "data")["installed.json"] {
		t.Fatal("고급 설치 명부 불일치")
	}
	if original["installed.json"] != `{"items":[]}` || fields["catalog.json"] != original["catalog.json"] {
		t.Fatal("원본 또는 설치 후보 변경")
	}
	var saved obj
	if err := json.Unmarshal([]byte(word(fields, "installed.json")), &saved); err != nil {
		t.Fatal(err)
	}
	items := array(saved, "items")
	if len(items) != 7 {
		t.Fatal("초기 설치 명부 수량")
	}
	for i, v := range items {
		entry := object(v)
		if len(entry) != 2 || word(entry, "name") != initComponents[i+3] || word(entry, "version") != b.Parts[i+3].Version {
			t.Fatal("구성 이름·판 불일치")
		}
	}
	if err := localWebPlan(plan, b); err == nil {
		t.Fatal("기존 명부 덮어쓰기 허용")
	}
}

func TestInitLocalAppIsolation(t *testing.T) {
	for _, local := range []bool{true, false} {
		admin := "owner@example.org"
		if local {
			admin = wizardLocalAdmin
		}
		m, err := makeInputs(admin, local)
		if err != nil {
			t.Fatal(err)
		}
		var apps []obj
		if err := json.Unmarshal(m["tongmun/tongmun-services"]["services"], &apps); err != nil {
			t.Fatal(err)
		}
		want := []string{"front", "roleman", "trman"}
		if local {
			want = append(want, "msgman", "gateman", "auditman")
		}
		if len(apps) != len(want) {
			t.Fatal("웹 앱 수 불일치")
		}
		for i, app := range apps {
			emails := array(app, "emails")
			if word(app, "name") != want[i] || len(emails) != 1 || emails[0] != admin {
				t.Fatal("웹 앱 등록 대상 불일치")
			}
			if i >= 3 && word(app, "origin") != "http://"+want[i]+"."+want[i]+".svc:8080" {
				t.Fatal("로컬 현황판 주소 불일치")
			}
		}
	}
}
