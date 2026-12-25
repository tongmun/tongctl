package desk

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"github.com/tangine/tangsecret/go/pkg/secret"
	"tongctl/internal/tangdown/cli/services/policy"
)

const (
	hitLimit  = 20  // 오류에 적는 곳의 수
	pathLimit = 8   // 자리 하나에 적는 이름의 수
	keyTail   = 64  // 값과 이어 보는 이름의 길이. 이름의 끝쪽을 본다
	lineGap   = 100 // 서로 다른 항목의 줄이 이어진 글로 읽히지 않게 띄우는 줄 번호
	hidden    = "(가린 이름)"
)

// plainName은 오류에 그대로 적어도 되는 이름이다. 그 밖의 이름은 가린다.
var plainName = regexp.MustCompile(`^[\pL_][\pL\pN_.-]{0,39}$`)

var scanner = secret.New(secret.Examples())

// hit은 걸린 자리와 기준이다. 값은 담지 않는다.
type hit struct{ Place, Rule string }

// guard는 밖으로 내보낼 내용을 판정하는 한 자리다. 보내도 되면 nil이다.
// scan은 내용의 꼴에 맞는 검사다. 오류를 돌려주면 끝까지 보지 못한 것으로 친다.
func guard(scan func() ([]hit, error)) error {
	hits, err := scan()
	facts := tm.NewContext()
	facts.Set("scan", map[string]any{"complete": err == nil, "found": len(hits) > 0})
	holds := func(v func(tm.Context, tm.Backing) (float64, any)) bool { n, _ := v(facts, nil); return n > 0 }
	if holds(policy.CheckingBonaedoDoem) {
		return nil
	}
	if !holds(policy.CheckingBimilIteum) {
		return errors.New("보내지 않았습니다. 내용을 끝까지 검사하지 못했습니다")
	}
	s := "보내지 않았습니다. 비밀로 보이는 값이 있습니다"
	for _, h := range hits[:min(len(hits), hitLimit)] {
		s += fmt.Sprintf("\n  %s: %s (%s)", h.Place, secret.Describe(h.Rule), h.Rule)
	}
	if len(hits) > hitLimit {
		s += fmt.Sprintf("\n  걸린 곳이 많아 %d곳까지만 적었습니다", hitLimit)
	}
	return errors.New(s)
}

// spot은 JSON 안의 한 자리다. 배열의 원소는 이름 대신 index를 쓴다.
type spot struct {
	up    *spot
	name  string
	index int
	item  bool
}

func (p *spot) String() string {
	var parts []string
	for ; p != nil && len(parts) < pathLimit; p = p.up {
		switch {
		case p.item:
			parts = append(parts, fmt.Sprintf("[%d]", p.index))
		case plainName.MatchString(p.name) && len(scanner.Scan("", []secret.Line{{Number: 1, Text: p.name}})) == 0:
			parts = append(parts, "."+p.name)
		default:
			parts = append(parts, "."+hidden)
		}
	}
	if p != nil {
		parts = append(parts, "…")
	}
	slices.Reverse(parts)
	return strings.TrimPrefix(strings.Join(parts, ""), ".")
}

// sheet는 감지기에 넣을 줄들과 줄마다의 자리다. coded면 이스케이프가 든 원문이다.
type sheet struct {
	coded bool
	lines []secret.Line
	spots []*spot
	last  int
}

func (s *sheet) add(p *spot, texts ...string) {
	for _, text := range texts {
		s.last++
		s.lines = append(s.lines, secret.Line{Number: s.last, Text: text})
		s.spots = append(s.spots, p)
	}
}

// byLetters는 값에 글자와 숫자가 섞였는지로 가리는 기준이다. 이스케이프의 숫자(\u003c)를 값으로 잘못 읽으므로
// 이스케이프가 든 원문에는 쓰지 않는다. 그 값은 이스케이프를 푼 글에서 같은 기준으로 본다.
var byLetters = map[string]bool{"password-value": true, "url-password": true}

// frame은 읽는 중인 객체나 배열이다. name은 이 안의 값에 붙는 가장 가까운 이름이다.
type frame struct {
	at, member *spot // 이 묶음의 자리와 지금 읽는 항목의 자리
	object     bool
	named      bool // 객체에서 이름을 읽고 값을 기다린다
	count      int
	name       string
}

// next는 묶음 안에서 값 하나가 놓일 자리다.
func (f *frame) next() *spot {
	f.named = false
	if f.object {
		return f.member
	}
	f.count++
	return &spot{up: f.at, index: f.count - 1, item: true}
}

// scanJSON은 나갈 JSON 본문을 검사한다. 적힌 그대로의 글, 이스케이프를 푼 이름과 값, 이름과 값을 이은 글을 모두 본다.
// 같은 이름이 두 번 나와도 둘 다 본다.
func scanJSON(data []byte) ([]hit, error) {
	var opened, joined sheet
	coded := sheet{coded: true}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	stack := []*frame{{}} // 맨 바깥
	for from := int64(0); ; from = dec.InputOffset() {
		tok, err := dec.Token()
		if err == io.EOF && len(stack) == 1 && from > 0 {
			return found(&opened, &joined, &coded), nil
		}
		if err != nil {
			return nil, errors.New("JSON을 읽지 못했습니다")
		}
		f := stack[len(stack)-1]
		if tok == json.Delim('}') || tok == json.Delim(']') {
			stack = stack[:len(stack)-1]
			continue
		}
		if tok == json.Delim('{') || tok == json.Delim('[') {
			at := f.next()
			if len(stack) == 1 {
				at = nil
			}
			stack = append(stack, &frame{at: at, object: tok == json.Delim('{'), name: f.name})
			continue
		}
		text, isText := tok.(string)
		raw := string(bytes.TrimLeft(data[from:dec.InputOffset()], ",: \t\r\n"))
		if f.object && !f.named {
			f.named, f.member = true, &spot{up: f.at, name: text}
			f.name = tail(text)
			opened.last += lineGap
			coded.last += lineGap
			opened.add(f.member, strings.Split(text, "\n")...)
			if strings.Contains(raw, `\`) {
				coded.add(f.member, breaks(raw)...)
			}
			continue
		}
		at := f.next()
		if !isText {
			continue // 숫자와 참·거짓에는 글이 없다
		}
		opened.add(at, strings.Split(text, "\n")...)
		joined.last += lineGap
		if !strings.Contains(raw, `\`) {
			joined.add(at, quote(f.name)+": "+raw) // 원문과 푼 글이 같다
			continue
		}
		coded.add(at, breaks(raw)...)
		if one := strings.TrimSpace(text); !strings.Contains(one, "\n") {
			joined.add(at, quote(f.name)+": "+quote(one))
		}
	}
}

// found는 감지기에 넣어 걸린 자리를 모은다. 오류에 적을 만큼만 모은다.
func found(sheets ...*sheet) []hit {
	var out []hit
	for _, s := range sheets {
		for _, f := range scanner.Scan("", s.lines) {
			if s.coded && byLetters[f.Rule] {
				continue
			}
			i := sort.Search(len(s.lines), func(i int) bool { return s.lines[i].Number >= f.Line })
			h := hit{s.spots[i].String(), f.Rule}
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
			if len(out) > hitLimit {
				return out
			}
		}
	}
	return out
}

// tail은 이름의 끝쪽이다. 긴 이름이 원소마다 되풀이돼 메모리가 불어나지 않게 한다.
func tail(s string) string { return s[max(0, len(s)-keyTail):] }

// breaks는 원문을 적힌 줄바꿈 이스케이프(\n) 뒤에서 나눈다. 글자는 바꾸지 않는다.
func breaks(raw string) []string {
	var out []string
	start := 0
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] == 'n' {
			out = append(out, raw[start:i+1])
			start = i + 1
		}
	}
	return append(out, raw[start:])
}

// quote는 꼭 필요한 이스케이프만 둔 JSON 글이다.
func quote(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}
