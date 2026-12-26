package desk

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// 설치 묶음은 정해진 이름으로만 읽는다. 오류에는 파일과 항목의 자리만 적고 내용은 적지 않는다.

const (
	bundleRoot      = "init.json"
	bundleRootMax   = 64 << 10
	bundlePartMax   = 8 << 20
	bundleDepthMax  = 64 // cert-manager CRD 스키마가 40단 안팎이다
	bundleStringMax = 512
)

var (
	bundleSum     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	bundleVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*)?$`)
	// 저장소 주소를 반드시 적고 태그 없이 다이제스트로만 가리킨다.
	bundleImage = regexp.MustCompile(`^(?:[a-z0-9-]+(?:\.[a-z0-9-]+)+(?::[0-9]{1,5})?|[a-z0-9-]+:[0-9]{1,5})` +
		`(?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)+@sha256:[0-9a-f]{64}$`)
)

// bundleFlags는 cert-manager 공식 설치 매니페스트가 쓰는 플래그와 그 값의 꼴이다.
var bundleFlags = map[string]*regexp.Regexp{
	"--v":                                   regexp.MustCompile(`^[0-9]$`),
	"--cluster-resource-namespace":          bundleNamespace,
	"--leader-election-namespace":           bundleNamespace,
	"--acme-http01-solver-image":            bundleImage,
	"--max-concurrent-challenges":           regexp.MustCompile(`^[1-9][0-9]{0,3}$`),
	"--secure-port":                         regexp.MustCompile(`^[1-9][0-9]{0,4}$`),
	"--dynamic-serving-ca-secret-namespace": bundleNamespace,
	"--dynamic-serving-ca-secret-name":      regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`),
	"--dynamic-serving-dns-names":           regexp.MustCompile(`^[a-z0-9-]+(?:\.(?:[a-z0-9-]+|\$\(POD_NAMESPACE\)))*$`),
}

var bundleNamespace = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?|\$\(POD_NAMESPACE\))$`)

// initBundle은 검사를 마친 설치묶음이다. Digest는 루트 파일의 SHA-256이다.
type initBundle struct {
	Digest string
	Parts  []initPart // initComponents의 차례를 따른다
}

type initPart struct {
	Name, Version, SHA256 string
	Images                []string
	Items                 []map[string]any // 숫자는 json.Number로 둔다
}

// readBundle은 설치묶음을 읽어 형식과 무결성을 검사한다. 하나라도 어긋나면 찾은 오류를 모두 돌려주고 묶음은 주지 않는다.
// 리소스의 종류, 권한, 외부 노출은 여기서 보지 않는다.
func readBundle(dir string) (*initBundle, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("설치 묶음 경로 %q을 찾을 수 없습니다.\n배포 묶음을 압축 해제한 뒤 최상위 init.json이 있는 폴더를 --bundle로 지정하세요. 빈 폴더로는 설치할 수 없습니다.", dir)
		}
		return nil, fmt.Errorf("설치 묶음 폴더 %q을 열 수 없습니다. 경로와 읽기 권한을 확인하세요.", dir)
	}
	defer root.Close()

	return decodeBundle(func(path string, limit int64) ([]byte, error) {
		return bundleFile(root, path, limit)
	}, "")
}

type bundleReader func(string, int64) ([]byte, error)

func decodeBundle(read bundleReader, expected string) (*initBundle, error) {
	return decodeComponents(read, expected, initComponents)
}
func decodeComponents(read bundleReader, expected string, names []string) (*initBundle, error) {
	data, err := read(bundleRoot, bundleRootMax)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", bundleRoot, err)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if expected != "" && digest != expected {
		return nil, errors.New("init.json SHA-256이 실행 파일에 고정한 공식 지문과 다릅니다")
	}
	parts, err := componentIndex(data, names)
	if err != nil {
		return nil, err
	}
	var errs []error
	seen := map[string]bool{}
	for i := range parts {
		errs = append(errs, parts[i].load(read, seen)...)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return &initBundle{Digest: digest, Parts: parts}, nil
}

// bundleFile은 심볼릭 링크를 거치지 않는 일반 파일을 크기 안에서 읽는다.
func bundleFile(root *os.Root, path string, limit int64) ([]byte, error) {
	var want fs.FileInfo
	for i := 0; i <= len(path); i++ {
		if i < len(path) && path[i] != '/' {
			continue
		}
		info, err := root.Lstat(path[:i])
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("파일이 없습니다")
		}
		if err != nil {
			return nil, errors.New("파일을 읽을 수 없습니다")
		}
		if i < len(path) && !info.IsDir() || i == len(path) && !info.Mode().IsRegular() {
			return nil, errors.New("링크가 아닌 폴더 안의 일반 파일이어야 합니다")
		}
		want = info
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, errors.New("파일을 읽을 수 없습니다")
	}
	defer f.Close()
	if got, err := f.Stat(); err != nil || !os.SameFile(want, got) {
		return nil, errors.New("읽는 동안 파일이 바뀌었습니다")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, errors.New("파일을 읽을 수 없습니다")
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("파일이 %d바이트를 넘습니다", limit)
	}
	return data, nil
}

var errBundleJSON = errors.New("JSON 값 하나로 된 파일이 아닙니다")

// bundleJSON은 겹친 키와 지나친 중첩을 거부하고 숫자를 적힌 그대로 지킨다.
func bundleJSON(data []byte) (any, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, errBundleJSON
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return bundleValue(dec, 0)
}

func bundleValue(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errBundleJSON
	}
	open, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth == bundleDepthMax {
		return nil, fmt.Errorf("JSON 중첩이 %d단을 넘습니다", bundleDepthMax)
	}
	object, list := map[string]any{}, []any{}
	for dec.More() {
		key := ""
		if open == '{' {
			tok, err := dec.Token()
			if err != nil {
				return nil, errBundleJSON
			}
			key, _ = tok.(string)
			if _, dup := object[key]; dup {
				return nil, errors.New("한 객체에 같은 JSON 키가 두 번 있습니다")
			}
		}
		v, err := bundleValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		if open == '{' {
			object[key] = v
		} else {
			list = append(list, v)
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, errBundleJSON
	}
	if open == '{' {
		return object, nil
	}
	return list, nil
}

// bundleObject는 정해진 키를 빠짐없이, 그것만 가진 객체인지 본다.
func bundleObject(v any, keys ...string) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("객체여야 합니다")
	}
	var errs []error
	known := 0
	for _, k := range keys {
		if _, ok := m[k]; ok {
			known++
		} else {
			errs = append(errs, fmt.Errorf("%s 항목이 없습니다", k))
		}
	}
	if len(m) > known {
		errs = append(errs, errors.New("정해지지 않은 항목이 있습니다"))
	}
	return m, errors.Join(errs...)
}

// bundleIndex는 루트 파일에서 구성요소별 판, 해시, 이미지 목록을 읽는다.
func bundleIndex(data []byte) ([]initPart, error) {
	return componentIndex(data, initComponents)
}
func componentIndex(data []byte, names []string) ([]initPart, error) {
	at := func(where string, err error) error { return fmt.Errorf("%s: %s: %w", bundleRoot, where, err) }
	v, err := bundleJSON(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", bundleRoot, err)
	}
	top, err := bundleObject(v, "version", "components")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", bundleRoot, err)
	}
	var errs []error
	if top["version"] != json.Number("1") {
		errs = append(errs, at("version", errors.New("숫자 1이어야 합니다")))
	}
	components, err := bundleObject(top["components"], names...)
	if err != nil {
		errs = append(errs, at("components", err))
	}
	var parts []initPart
	for _, name := range names {
		v, ok := components[name]
		if !ok {
			continue
		}
		where := "components." + name
		m, err := bundleObject(v, "version", "sha256", "images")
		if err != nil {
			errs = append(errs, at(where, err))
			continue
		}
		p := initPart{Name: name}
		p.Version, _ = m["version"].(string)
		if len(p.Version) > 64 || !bundleVersion.MatchString(p.Version) {
			errs = append(errs, at(where+".version", errors.New("1.2.3 꼴의 문자열이어야 합니다")))
		}
		p.SHA256, _ = m["sha256"].(string)
		if !bundleSum.MatchString(p.SHA256) {
			errs = append(errs, at(where+".sha256", errors.New("64자리 소문자 16진수여야 합니다")))
		}
		images, ok := m["images"].([]any)
		if !ok {
			errs = append(errs, at(where+".images", errors.New("배열이어야 합니다")))
		}
		for i, v := range images {
			spot := fmt.Sprintf("%s.images[%d]", where, i)
			image, ok := bundleRef(v)
			if !ok {
				errs = append(errs, at(spot, errBundleImage))
			} else if slices.Contains(p.Images, image) {
				errs = append(errs, at(spot, errors.New("같은 이미지가 두 번 있습니다")))
			} else {
				p.Images = append(p.Images, image)
			}
		}
		parts = append(parts, p)
	}
	return parts, errors.Join(errs...)
}

var errBundleImage = errors.New("이미지는 태그 없이 저장소 주소와 sha256 다이제스트로 적어야 합니다")

func bundleRef(v any) (string, bool) {
	s, _ := v.(string)
	return s, len(s) <= bundleStringMax && bundleImage.MatchString(s)
}

// load는 구성요소의 매니페스트를 해시로 확인한 뒤 읽는다. seen은 모든 구성요소에 걸쳐 겹친 리소스를 찾는다.
func (p *initPart) load(read bundleReader, seen map[string]bool) []error {
	path := p.Name + "/k8s/init.json"
	fail := func(err error) []error { return []error{fmt.Errorf("%s: %w", path, err)} }
	data, err := read(path, bundlePartMax)
	if err != nil {
		return fail(err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != p.SHA256 {
		return fail(errors.New("SHA-256이 루트 파일에 적힌 값과 다릅니다"))
	}
	v, err := bundleJSON(data)
	if err != nil {
		return fail(err)
	}
	list, err := bundleObject(v, "apiVersion", "kind", "items")
	if err != nil {
		return fail(err)
	}
	if list["apiVersion"] != "v1" || list["kind"] != "List" {
		return fail(errors.New("apiVersion은 v1, kind는 List여야 합니다"))
	}
	items, ok := list["items"].([]any)
	if !ok || len(items) == 0 {
		return fail(errors.New("items는 비어 있지 않은 배열이어야 합니다"))
	}
	scan := bundleScan{part: p, used: map[string]bool{}}
	for i, v := range items {
		where := fmt.Sprintf("%s: items[%d]", path, i)
		item, ok := v.(map[string]any)
		if !ok {
			scan.fail(where, "객체여야 합니다")
			continue
		}
		scan.item(where, item, seen)
		p.Items = append(p.Items, item)
	}
	for i, image := range p.Images {
		if !scan.used[image] {
			scan.fail(fmt.Sprintf("%s: components.%s.images[%d]", bundleRoot, p.Name, i), "매니페스트가 쓰지 않는 이미지입니다")
		}
	}
	return scan.errs
}

// bundleScan은 매니페스트 하나를 훑으며 오류와 쓰인 이미지를 모은다.
type bundleScan struct {
	part *initPart
	used map[string]bool
	errs []error
}

func (s *bundleScan) fail(where, why string) {
	s.errs = append(s.errs, fmt.Errorf("%s: %s", where, why))
}

func (s *bundleScan) item(where string, item map[string]any, seen map[string]bool) {
	version, _ := item["apiVersion"].(string)
	kind, _ := item["kind"].(string)
	meta, _ := item["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	if version == "" || kind == "" || name == "" {
		s.fail(where, "apiVersion, kind, metadata.name이 모두 있어야 합니다")
		return
	}
	if strings.HasSuffix(kind, "List") {
		s.fail(where, "목록 안에 목록을 둘 수 없습니다")
		return
	}
	namespace, given := meta["namespace"].(string)
	if _, exists := meta["namespace"]; exists && !given {
		s.fail(where+".metadata.namespace", "문자열이어야 합니다")
	}
	if namespace == "" {
		namespace = "default"
	}
	group, _, grouped := strings.Cut(version, "/")
	if !grouped {
		group = ""
	}
	id := strings.Join([]string{group, kind, namespace, name}, "\x00")
	if seen[id] {
		s.fail(where, "같은 리소스가 두 번 있습니다")
	}
	seen[id] = true
	// CRD의 스키마는 필드 이름을 설명할 뿐 컨테이너를 띄우지 않는다.
	if group == "apiextensions.k8s.io" && kind == "CustomResourceDefinition" {
		return
	}
	s.walk(where, item)
}

// walk는 리소스의 종류와 상관없이 컨테이너와 이미지 볼륨을 모두 찾는다.
func (s *bundleScan) walk(where string, v any) {
	switch v := v.(type) {
	case []any:
		for i, e := range v {
			s.walk(fmt.Sprintf("%s[%d]", where, i), e)
		}
	case map[string]any:
		for _, k := range bundleKeys(v) {
			switch strings.ToLower(k) {
			case "containers", "initcontainers", "ephemeralcontainers":
				s.containers(where+"."+k, v[k])
			case "volumes":
				s.volumes(where+"."+k, v[k])
			default:
				s.walk(where, v[k]) // 정해지지 않은 키는 내용이므로 자리에 적지 않는다
			}
		}
	}
}

// bundleKeys는 오류의 차례가 늘 같도록 키를 줄 세운다.
func bundleKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (s *bundleScan) image(where string, v any) {
	image, ok := bundleRef(v)
	if !ok {
		s.fail(where, errBundleImage.Error())
	} else if !slices.Contains(s.part.Images, image) {
		s.fail(where, "루트 파일의 images에 없는 이미지입니다")
	} else {
		s.used[image] = true
	}
}

func (s *bundleScan) volumes(where string, v any) {
	list, ok := v.([]any)
	if !ok {
		s.walk(where, v)
		return
	}
	for i, e := range list {
		spot := fmt.Sprintf("%s[%d]", where, i)
		if volume, ok := e.(map[string]any); ok {
			if source, ok := volume["image"]; ok {
				m, _ := source.(map[string]any)
				s.image(spot+".image.reference", m["reference"])
			}
		}
		s.walk(spot, e)
	}
}

func (s *bundleScan) containers(where string, v any) {
	list, ok := v.([]any)
	if !ok {
		s.fail(where, "배열이어야 합니다")
		return
	}
	for i, e := range list {
		spot := fmt.Sprintf("%s[%d]", where, i)
		c, ok := e.(map[string]any)
		if !ok {
			s.fail(spot, "객체여야 합니다")
			continue
		}
		s.image(spot+".image", c["image"])
		if args, ok := c["args"]; ok {
			s.args(spot+".args", args, c)
		}
		s.commands(spot, c)
	}
}

// commands는 컨테이너 안 어디에서든 명령을 돌리는 필드를 거부한다. 상태 검사의 exec도 여기에 걸린다.
func (s *bundleScan) commands(where string, v any) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			s.commands(where, e)
		}
	case map[string]any:
		for _, k := range bundleKeys(v) {
			switch low := strings.ToLower(k); low {
			case "command", "exec", "lifecycle":
				s.fail(where, low+"는 쓸 수 없습니다")
			default:
				s.commands(where, v[k])
			}
		}
	}
}

// postgres 전용 고정 인자다. 다른 컨테이너나 스크립트, 임의 설정은 허용하지 않는다.
var postgresTLSArgs = []string{"postgres", "-c", "ssl=on", "-c", "ssl_min_protocol_version=TLSv1.2", "-c", "ssl_cert_file=/run/postgres/tls/tls.crt", "-c", "ssl_key_file=/run/postgres/tls/tls.key", "-c", "hba_file=/run/postgres/access/pg_hba.conf", "-c", "password_encryption=scram-sha-256"}

func (s *bundleScan) args(where string, v any, c obj) {
	args, ok := v.([]any)
	if !ok {
		s.fail(where, "배열이어야 합니다")
		return
	}
	if s.part.Name == "postgres" && word(c, "name") == "postgres" && strings.Contains(word(c, "image"), "/postgres@sha256:") && slices.EqualFunc(args, postgresTLSArgs, func(a any, want string) bool { return a == want }) {
		return
	}
	if len(args) == 1 && args[0] == "serve" {
		return
	}
	for i, e := range args {
		spot := fmt.Sprintf("%s[%d]", where, i)
		arg, _ := e.(string)
		flag, value, _ := strings.Cut(arg, "=")
		form := bundleFlags[flag]
		if s.part.Name != "cert-manager" || form == nil || len(value) > bundleStringMax || !form.MatchString(value) {
			s.fail(spot, "허용하지 않는 인자입니다")
		} else if flag == "--acme-http01-solver-image" {
			s.image(spot, value)
		}
	}
}
