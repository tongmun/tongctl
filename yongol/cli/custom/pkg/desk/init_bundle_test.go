package desk

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bundleKit은 시험마다 고쳐 쓰는 합성 설치묶음이다.
type bundleKit struct {
	dir   string
	root  string            // 비어 있지 않으면 루트 파일을 이 내용으로 쓴다
	files map[string]string // 구성요소별 매니페스트
	index map[string]map[string]any
}

func bundleTestImage(name string) string {
	return "registry.example.org/" + name + "@sha256:" + strings.Repeat("a", 64)
}

func bundleTestPod(name, container string) string {
	return fmt.Sprintf(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":%q,"namespace":"x"},"spec":{"replicas":9007199254740993,"template":{"spec":{"containers":[%s]}}}}`, name, container)
}

func bundleTestList(items ...string) string {
	return `{"apiVersion":"v1","kind":"List","items":[` + strings.Join(items, ",") + `]}`
}

func newBundleKit(t *testing.T) *bundleKit {
	t.Helper()
	k := &bundleKit{dir: t.TempDir(), files: map[string]string{}, index: map[string]map[string]any{}}
	for _, name := range initComponents {
		k.files[name] = bundleTestList(bundleTestPod(name, fmt.Sprintf(`{"name":"c","image":%q}`, bundleTestImage(name))))
		k.index[name] = map[string]any{"version": "1.2.3", "images": []string{bundleTestImage(name)}}
	}
	return k
}

func (k *bundleKit) write(t *testing.T) {
	t.Helper()
	for name, data := range k.files {
		if err := os.MkdirAll(filepath.Join(k.dir, name, "k8s"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(k.dir, name, "k8s", "init.json"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if m := k.index[name]; m != nil && m["sha256"] == nil {
			sum := sha256.Sum256([]byte(data))
			m["sha256"] = hex.EncodeToString(sum[:])
		}
	}
	if k.root == "" {
		data, err := json.Marshal(map[string]any{"version": 1, "components": k.index})
		if err != nil {
			t.Fatal(err)
		}
		k.root = string(data)
	}
	if err := os.WriteFile(filepath.Join(k.dir, "init.json"), []byte(k.root), 0o644); err != nil {
		t.Fatal(err)
	}
}

// refused는 묶음이 거부되고 오류에 자리가 모두 있으며 내용은 없는지 본다.
func (k *bundleKit) refused(t *testing.T, wants ...string) {
	t.Helper()
	b, err := readBundle(k.dir)
	if err == nil || b != nil {
		t.Fatalf("거부하지 않았다: %v", err)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("오류에 %q가 없다:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "LEAK") {
		t.Errorf("오류에 내용이 있다:\n%v", err)
	}
}

func TestReadBundle(t *testing.T) {
	k := newBundleKit(t)
	k.write(t)
	b, err := readBundle(k.dir)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256([]byte(k.root)); b.Digest != hex.EncodeToString(sum[:]) {
		t.Error("Digest가 루트 파일의 해시가 아니다")
	}
	if len(b.Parts) != len(initComponents) {
		t.Fatalf("구성요소가 %d개다", len(b.Parts))
	}
	for i, p := range b.Parts {
		if p.Name != initComponents[i] || p.Version != "1.2.3" || p.SHA256 != k.index[p.Name]["sha256"] || len(p.Images) != 1 || len(p.Items) != 1 {
			t.Errorf("%d번째 구성요소가 다르다: %s", i, p.Name)
		}
	}
	if n := b.Parts[0].Items[0]["spec"].(map[string]any)["replicas"]; n != json.Number("9007199254740993") {
		t.Errorf("숫자가 바뀌었다: %v", n)
	}
}

func TestReadBundleRefusesIndex(t *testing.T) {
	image := bundleTestImage("postgres")
	for name, c := range map[string]struct {
		change func(k *bundleKit)
		want   string
	}{
		"누락":       {func(k *bundleKit) { delete(k.index, "trman") }, "components: trman 항목이 없습니다"},
		"모르는 이름":   {func(k *bundleKit) { k.index["LEAK"] = map[string]any{} }, "components: 정해지지 않은"},
		"모르는 항목":   {func(k *bundleKit) { k.index["postgres"]["LEAK"] = 1 }, "components.postgres: 정해지지 않은"},
		"판":        {func(k *bundleKit) { k.index["postgres"]["version"] = "LEAK" }, "components.postgres.version"},
		"대문자 해시":   {func(k *bundleKit) { k.index["postgres"]["sha256"] = strings.Repeat("A", 64) }, "components.postgres.sha256"},
		"이미지 null": {func(k *bundleKit) { k.index["postgres"]["images"] = nil }, "components.postgres.images"},
		"이미지 중복":   {func(k *bundleKit) { k.index["postgres"]["images"] = []string{image, image} }, "postgres.images[1]"},
		"태그":       {func(k *bundleKit) { k.index["postgres"]["images"] = []string{"registry.example.org/LEAK:1"} }, "postgres.images[0]"},
		"태그와 해시":   {func(k *bundleKit) { k.index["postgres"]["images"] = []string{strings.Replace(image, "@", ":1@", 1)} }, "postgres.images[0]"},
		"저장소 없음": {func(k *bundleKit) {
			k.index["postgres"]["images"] = []string{strings.TrimPrefix(image, "registry.example.org/")}
		}, "postgres.images[0]"},
		"안 쓰는 이미지": {func(k *bundleKit) { k.index["postgres"]["images"] = []string{image, bundleTestImage("other")} }, "postgres.images[1]"},
		"해시 불일치":   {func(k *bundleKit) { k.index["postgres"]["sha256"] = strings.Repeat("0", 64) }, "postgres/k8s/init.json: SHA-256"},
		"판 번호":     {func(k *bundleKit) { k.root = `{"version":1.0,"components":{}}` }, "init.json: version"},
		"겹친 키":     {func(k *bundleKit) { k.root = `{"version":1,"version":1,"components":{}}` }, "같은 JSON 키"},
		"구문":       {func(k *bundleKit) { k.root = `{"LEAK"` }, "init.json: JSON"},
		"뒤에 붙은 값":  {func(k *bundleKit) { k.root = `{} {}` }, "init.json: JSON"},
		"크기":       {func(k *bundleKit) { k.root = strings.Repeat(" ", bundleRootMax+1) }, "넘습니다"},
	} {
		t.Run(name, func(t *testing.T) {
			k := newBundleKit(t)
			c.change(k)
			k.write(t)
			k.refused(t, c.want)
		})
	}
}

func TestReadBundleRefusesManifest(t *testing.T) {
	image := bundleTestImage("postgres")
	good := fmt.Sprintf(`"name":"c","image":%q`, image)
	pod := func(extra string) string { return bundleTestList(bundleTestPod("p", "{"+good+extra+"}")) }
	first := "postgres/k8s/init.json: items[0]"
	for name, c := range map[string]struct{ data, want string }{
		"command":     {pod(`,"command":["LEAK"]`), first + ".containers[0]: command"},
		"대소문자 섞기":     {pod(`,"Command":["LEAK"]`), "command"},
		"exec":        {pod(`,"livenessProbe":{"exec":{"command":["LEAK"]}}`), "exec"},
		"lifecycle":   {pod(`,"lifecycle":{}`), "lifecycle"},
		"args":        {pod(`,"args":["serve","LEAK"]`), "args[1]"},
		"args 문자열":    {pod(`,"args":"serve"`), "args: 배열"},
		"남의 플래그":      {pod(`,"args":["--v=2"]`), "args[0]"},
		"없는 이미지":      {bundleTestList(bundleTestPod("p", `{"name":"LEAK"}`)), "containers[0].image"},
		"목록 밖 이미지":    {bundleTestList(bundleTestPod("p", fmt.Sprintf(`{"image":%q}`, bundleTestImage("other")))), "images에 없는"},
		"init 컨테이너":   {strings.Replace(pod(""), `"spec":{"containers"`, `"spec":{"initContainers":[{"image":"LEAK"}],"containers"`, 1), "initContainers[0].image"},
		"이미지 볼륨":      {strings.Replace(pod(""), `"spec":{"containers"`, `"spec":{"volumes":[{"image":{"reference":"LEAK"}}],"containers"`, 1), "volumes[0].image.reference"},
		"겹친 리소스":      {bundleTestList(bundleTestPod("p", "{"+good+"}"), bundleTestPod("p", "{"+good+"}")), "items[1]: 같은 리소스"},
		"다른 묶음과 겹침":   {bundleTestList(bundleTestPod("cert-manager", "{"+good+"}")), "cert-manager/k8s/init.json: items[0]: 같은 리소스"},
		"목록 속 목록":     {bundleTestList(`{"apiVersion":"v1","kind":"List","metadata":{"name":"LEAK"}}`), "목록 안에"},
		"이름 없음":       {bundleTestList(`{"apiVersion":"v1","kind":"LEAK"}`), "metadata.name"},
		"객체 아닌 항목":    {bundleTestList(`"LEAK"`), first},
		"빈 목록":        {bundleTestList(), "items는"},
		"List 아님":     {`{"apiVersion":"v1","kind":"LEAK","items":[]}`, "kind는 List"},
		"겹친 키":        {pod(`,"image":"LEAK"`), "같은 JSON 키"},
		"이스케이프로 겹친 키": {pod(`,"im\u0061ge":"LEAK"`), "같은 JSON 키"},
		"중첩":          {strings.Repeat("[", 65) + strings.Repeat("]", 65), "중첩"},
		"UTF-8 아님":    {"\"\xff\"", "JSON"},
		"크기":          {strings.Repeat(" ", bundlePartMax+1), "넘습니다"},
	} {
		t.Run(name, func(t *testing.T) {
			k := newBundleKit(t)
			k.files["postgres"] = c.data
			k.write(t)
			k.refused(t, "k8s/init.json", c.want)
		})
	}
}

func TestReadBundleReportsEveryFile(t *testing.T) {
	k := newBundleKit(t)
	delete(k.files, "trust")
	k.index["trust"]["sha256"] = strings.Repeat("0", 64)
	k.files["gateman"] = `LEAK`
	k.files["auditman"] = bundleTestList(`1`, `2`)
	k.write(t)
	k.refused(t, "trust/k8s/init.json: 파일이 없습니다", "gateman/k8s/init.json: JSON",
		"auditman/k8s/init.json: items[0]", "auditman/k8s/init.json: items[1]")
}

func TestReadBundleRefusesLinks(t *testing.T) {
	for _, path := range []string{"init.json", "postgres", "postgres/k8s", "postgres/k8s/init.json"} {
		for _, inside := range []bool{false, true} {
			t.Run(fmt.Sprint(path, inside), func(t *testing.T) {
				k := newBundleKit(t)
				k.write(t)
				moved := filepath.Join(t.TempDir(), "moved")
				if inside {
					moved = filepath.Join(k.dir, "moved")
				}
				if err := os.Rename(filepath.Join(k.dir, path), moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, filepath.Join(k.dir, path)); err != nil {
					t.Fatal(err)
				}
				k.refused(t, "링크가 아닌")
			})
		}
	}
}

func TestReadBundleArgs(t *testing.T) {
	solver := bundleTestImage("solver")
	for name, c := range map[string]struct {
		part, args string
		images     []string
		want       string
	}{
		"serve":       {"tongmun", `["serve"]`, nil, ""},
		"공식 플래그":      {"cert-manager", `["--v=2","--cluster-resource-namespace=$(POD_NAMESPACE)","--leader-election-namespace=kube-system","--acme-http01-solver-image=` + solver + `","--max-concurrent-challenges=60","--secure-port=10250","--dynamic-serving-ca-secret-namespace=$(POD_NAMESPACE)","--dynamic-serving-ca-secret-name=cert-manager-webhook-ca","--dynamic-serving-dns-names=cert-manager-webhook","--dynamic-serving-dns-names=cert-manager-webhook.$(POD_NAMESPACE).svc"]`, []string{solver}, ""},
		"목록 밖 풀이 이미지": {"cert-manager", `["--acme-http01-solver-image=` + solver + `"]`, nil, "images에 없는"},
		"모르는 플래그":     {"cert-manager", `["--LEAK=1"]`, nil, "args[0]"},
		"나쁜 값":        {"cert-manager", `["--leader-election-namespace=LEAK;"]`, nil, "args[0]"},
		"값 없음":        {"cert-manager", `["--v","2"]`, nil, "args[1]"},
	} {
		t.Run(name, func(t *testing.T) {
			k := newBundleKit(t)
			k.files[c.part] = bundleTestList(bundleTestPod(c.part, fmt.Sprintf(`{"image":%q,"args":%s}`, bundleTestImage(c.part), c.args)))
			k.index[c.part]["images"] = append([]string{bundleTestImage(c.part)}, c.images...)
			k.write(t)
			if c.want != "" {
				k.refused(t, c.want)
			} else if _, err := readBundle(k.dir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadBundleAllowsSchemaFieldNames(t *testing.T) {
	k := newBundleKit(t)
	crd := `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"x.example.org"},"spec":{"containers":{"type":"array"}}}`
	k.files["trust"] = bundleTestList(crd)
	k.index["trust"]["images"] = []string{}
	k.write(t)
	if _, err := readBundle(k.dir); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresTLSArguments(t *testing.T) {
	args := make([]any, len(postgresTLSArgs))
	for i, arg := range postgresTLSArgs {
		args[i] = arg
	}
	for _, tc := range []struct {
		name, part, container, image string
		allow                        bool
	}{
		{"exact", "postgres", "postgres", "postgres", true},
		{"wrong part", "trman", "postgres", "postgres", false},
		{"other container", "postgres", "backup", "postgres", false},
		{"other image", "postgres", "postgres", "frontman", false},
		{"altered", "postgres", "postgres", "postgres", false},
		{"extra", "postgres", "postgres", "postgres", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := append([]any{}, args...)
			if tc.name == "altered" {
				values[2] = "ssl=off"
			}
			if tc.name == "extra" {
				values = append(values, "-c", "ssl=off")
			}
			s := bundleScan{part: &initPart{Name: tc.part}}
			s.args("args", values, obj{"name": tc.container, "image": bundleTestImage(tc.image)})
			if (len(s.errs) == 0) != tc.allow {
				t.Fatal(s.errs)
			}
		})
	}
}

func TestOfficialCertNames(t *testing.T) {
	for _, tc := range []struct {
		ns, name, kind string
		ok             bool
	}{
		{"", "cert-manager-controller-approve:cert-manager-io", "ClusterRole", true},
		{"", "cert-manager-webhook:subjectaccessreviews", "ClusterRoleBinding", true},
		{"kube-system", "cert-manager:leaderelection", "RoleBinding", true},
		{"cert-manager", "cert-manager-webhook:dynamic-serving", "Role", true},
		{"cert-manager", "cert-manager:leaderelection", "Role", false},
		{"kube-system", "cert-manager:other", "Role", false},
		{"", "cert-manager-webhook:dynamic-serving", "ClusterRole", false},
	} {
		r := installResource{part: "cert-manager", kind: tc.kind, ns: tc.ns, name: tc.name, data: obj{"apiVersion": "rbac.authorization.k8s.io/v1"}}
		if r.scoped() != tc.ok {
			t.Fatal(tc)
		}
		r.part = "trman"
		if r.scoped() {
			t.Fatal("cert-manager only")
		}
	}
}
