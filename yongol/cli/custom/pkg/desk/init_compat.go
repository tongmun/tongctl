package desk

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

const (
	maxReleaseComponents    = 32
	maxVersionsPerComponent = 256
	maxReleaseAttempts      = 100000
)

var (
	componentID     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	stableTriple    = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	errReleaseLimit = errors.New("호환 판 조합 탐색 한도를 초과했습니다")
)

// 숫자의 자릿수부터 비교한다. 정수 변환이나 부동소수점 반올림이 없다.
type versionTriple [3]string

func parseTriple(s string) (versionTriple, bool) {
	if len(s) > 64 || !stableTriple.MatchString(s) {
		return versionTriple{}, false
	}
	return versionTriple(strings.Split(s, ".")), true
}

func (v versionTriple) compare(other versionTriple) int {
	for i, part := range v {
		if c := cmp.Compare(len(part), len(other[i])); c != 0 {
			return c
		}
		if c := strings.Compare(part, other[i]); c != 0 {
			return c
		}
	}
	return 0
}

type versionWindow struct{ lower, upper versionTriple }

func parseWindow(raw string) (versionWindow, bool) {
	if len(raw) > 132 {
		return versionWindow{}, false
	}
	if pin, ok := strings.CutPrefix(raw, "="); ok {
		v, valid := parseTriple(pin)
		return versionWindow{v, v}, valid
	}
	rest, ok := strings.CutPrefix(raw, ">=")
	lo, hi, split := strings.Cut(rest, " <")
	a, validA := parseTriple(lo)
	b, validB := parseTriple(hi)
	return versionWindow{a, b}, ok && split && validA && validB && a.compare(b) < 0
}

type releaseOption struct {
	meta     releaseMeta
	version  versionTriple
	requires map[string]versionWindow
}

func releaseOptions(name string, candidates map[string][]releaseMeta) ([]*releaseOption, error) {
	versions := candidates[name]
	if len(versions) == 0 || len(versions) > maxVersionsPerComponent {
		return nil, fmt.Errorf("%s의 안정판 후보는 1~%d개여야 합니다", name, maxVersionsPerComponent)
	}
	out := make([]*releaseOption, 0, len(versions))
	seen := map[string]bool{}
	for _, meta := range versions {
		v, ok := parseTriple(meta.Version)
		if !ok || seen[meta.Version] {
			return nil, fmt.Errorf("%s의 안정판 표기가 잘못됐거나 중복입니다", name)
		}
		seen[meta.Version] = true
		if len(meta.Requires) > len(candidates) {
			return nil, fmt.Errorf("%s %s에 등록되지 않은 의존 구성요소가 있습니다", name, meta.Version)
		}
		requires := make(map[string]versionWindow, len(meta.Requires))
		for _, dep := range slices.Sorted(maps.Keys(meta.Requires)) {
			if _, exists := candidates[dep]; !exists {
				if componentID.MatchString(dep) {
					return nil, fmt.Errorf("%s %s에 필요한 %s의 릴리즈 후보가 없습니다", name, meta.Version, dep)
				}
				return nil, fmt.Errorf("%s %s에 등록되지 않은 의존 구성요소가 있습니다", name, meta.Version)
			}
			w, ok := parseWindow(meta.Requires[dep])
			if !ok {
				return nil, fmt.Errorf("%s %s의 %s 의존 판 범위가 잘못됐습니다", name, meta.Version, dep)
			}
			requires[dep] = w
		}
		out = append(out, &releaseOption{meta, v, requires})
	}
	slices.SortFunc(out, func(a, b *releaseOption) int { return b.version.compare(a.version) })
	return out, nil
}

type versionComparison struct {
	lower, upper int
	exact        bool
}
type versionSearch struct {
	decisions map[versionComparison]bool
	attempts  int
	selected  map[string]releaseMeta
}

// 한 탐색 안에서 동일한 경계 비교 결과에 대한 정책 판정만 재사용한다.
func (s *versionSearch) accepts(candidate *releaseOption, dep string, v versionTriple) bool {
	w, ok := candidate.requires[dep]
	if !ok {
		return true
	}
	key := versionComparison{v.compare(w.lower), v.compare(w.upper), w.lower == w.upper && v == w.lower}
	if result, known := s.decisions[key]; known {
		return result
	}
	ctx := tm.NewContext()
	ctx.Set("version", map[string]any{"lower": int64(key.lower), "upper": int64(key.upper), "exact": key.exact})
	score, _ := policy.CheckingReleaseCompatible(ctx, nil)
	s.decisions[key] = score > 0
	return score > 0
}

// 처음으로 제외할 판이 나타날 때까지 기존 후보를 그대로 공유한다.
func (s *versionSearch) filterOptions(name string, pick *releaseOption, dep string, options []*releaseOption) []*releaseOption {
	var filtered []*releaseOption
	for i, other := range options {
		if !s.accepts(pick, dep, other.version) || !s.accepts(other, name, pick.version) {
			if filtered == nil {
				filtered = make([]*releaseOption, i, len(options)-1)
				copy(filtered, options[:i])
			}
			continue
		}
		if filtered != nil {
			filtered = append(filtered, other)
		}
	}
	if filtered == nil {
		return options
	}
	return filtered
}

// 앞서 고른 판과 양방향으로 맞는 후보만 남긴다. 고리도 같은 방식으로 검사한다.
func (s *versionSearch) narrow(name string, pick *releaseOption, remaining []string, choices map[string][]*releaseOption) map[string][]*releaseOption {
	next := make(map[string][]*releaseOption, len(remaining))
	for _, dep := range remaining {
		next[dep] = s.filterOptions(name, pick, dep, choices[dep])
		if len(next[dep]) == 0 {
			return nil
		}
	}
	return next
}

func (s *versionSearch) choose(names []string, choices map[string][]*releaseOption) (bool, error) {
	if len(names) == 0 {
		return true, nil
	}
	name := names[0]
	for _, pick := range choices[name] {
		if s.attempts >= maxReleaseAttempts {
			return false, errReleaseLimit
		}
		s.attempts++
		if !s.accepts(pick, name, pick.version) {
			continue
		}
		next := s.narrow(name, pick, names[1:], choices)
		if next == nil {
			continue
		}
		ok, err := s.choose(names[1:], next)
		if err != nil {
			return false, err
		}
		if ok {
			s.selected[name] = pick.meta
			return true, nil
		}
	}
	return false, nil
}

// 통문을 먼저 고르고 나머지는 이름순으로 최신 조합을 찾는다. 입력은 바꾸지 않는다.
func selectVersions(candidates map[string][]releaseMeta) (map[string]releaseMeta, error) {
	if len(candidates) == 0 || len(candidates) > maxReleaseComponents {
		return nil, fmt.Errorf("릴리즈 구성요소는 1~%d개여야 합니다", maxReleaseComponents)
	}
	names := slices.Sorted(maps.Keys(candidates))
	if i := slices.Index(names, "tongmun"); i > 0 {
		copy(names[1:i+1], names[:i])
		names[0] = "tongmun"
	}
	choices := make(map[string][]*releaseOption, len(names))
	for _, name := range names {
		if !componentID.MatchString(name) {
			return nil, errors.New("릴리즈 구성요소 이름이 잘못됐습니다")
		}
	}
	for _, name := range names {
		options, err := releaseOptions(name, candidates)
		if err != nil {
			return nil, err
		}
		choices[name] = options
	}
	search := versionSearch{decisions: map[versionComparison]bool{}, selected: make(map[string]releaseMeta, len(names))}
	ok, err := search.choose(names, choices)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("모든 의존 판 범위를 만족하는 릴리즈 조합이 없습니다")
	}
	return search.selected, nil
}
