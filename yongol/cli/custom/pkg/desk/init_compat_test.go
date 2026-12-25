package desk

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReleaseWindow(t *testing.T) {
	for _, tc := range []struct {
		constraint, version string
		want                bool
	}{
		{">=0.1.0 <0.2.0", "0.0.9", false},
		{">=0.1.0 <0.2.0", "0.1.0", true},
		{">=0.1.0 <0.2.0", "0.1.99", true},
		{">=0.1.0 <0.2.0", "0.2.0", false},
		{">=0.1.0 <0.2.0", "1.2.3", false},
		{"=0.1.0", "0.1.0", true},
		{"=0.1.0", "0.0.9", false},
		{"=0.1.0", "0.1.1", false},
	} {
		got, err := selectVersions(map[string][]releaseMeta{
			"tongmun": {{Version: "1.0.0", Requires: map[string]string{"a": tc.constraint}}},
			"a":       {{Version: tc.version}},
		})
		if (err == nil) != tc.want || (got != nil) != tc.want {
			t.Errorf("%s %s: %v", tc.constraint, tc.version, err)
		}
	}
}

func TestReleaseLatestCompatible(t *testing.T) {
	in := map[string][]releaseMeta{
		"tongmun": {{Version: "0.9.0"}, {Version: "0.10.0", Requires: map[string]string{"a": "=1.2.0"}}, {Version: "0.11.0", Requires: map[string]string{"a": "=3.0.0"}}},
		"a":       {{Version: "2.0.0"}, {Version: "1.2.0", Requires: map[string]string{"tongmun": ">=0.10.0 <0.11.0"}}},
		"b":       {{Version: "0.0.1"}, {Version: "0.0.2", Requires: map[string]string{"c": "=0.1.0"}}},
		"c":       {{Version: "0.1.0"}, {Version: "0.2.0"}},
		"d":       {{Version: "1.0.9007199254740992"}, {Version: "1.0.9007199254740993"}},
	}
	for range 5 {
		first := in["tongmun"][0]
		out, err := selectVersions(in)
		if err != nil || !reflect.DeepEqual(first, in["tongmun"][0]) {
			t.Fatal("mutated input or failed", err)
		}
		want := map[string]string{"tongmun": "0.10.0", "a": "1.2.0", "b": "0.0.2", "c": "0.1.0", "d": "1.0.9007199254740993"}
		for name, v := range want {
			if out[name].Version != v {
				t.Fatal(name, out[name].Version)
			}
		}
		for _, opts := range in {
			slices.Reverse(opts)
		}
	}
}

func TestReleaseBacktracking(t *testing.T) {
	in := map[string][]releaseMeta{
		"a": {{Version: "2.0.0", Requires: map[string]string{"c": "=1.0.0"}}, {Version: "1.0.0"}},
		"b": {{Version: "1.0.0", Requires: map[string]string{"c": "=2.0.0"}}},
		"c": {{Version: "1.0.0"}, {Version: "2.0.0"}},
	}
	got, err := selectVersions(in)
	if err != nil || got["a"].Version != "1.0.0" || got["c"].Version != "2.0.0" {
		t.Fatal(err)
	}
	in["a"] = in["a"][:1]
	if out, err := selectVersions(in); out != nil || err == nil {
		t.Fatal("no solution")
	}
}

func TestReleaseInvalidMetadata(t *testing.T) {
	bad := func(in map[string][]releaseMeta) {
		t.Helper()
		if got, err := selectVersions(in); got != nil || err == nil {
			t.Fatal("invalid candidates accepted")
		}
	}
	bad(nil)
	bad(map[string][]releaseMeta{"a": nil})
	bad(map[string][]releaseMeta{"a": make([]releaseMeta, maxVersionsPerComponent+1)})
	bad(map[string][]releaseMeta{"a": {{Version: "0.1.0"}, {Version: "0.1.0"}}})
	bad(map[string][]releaseMeta{"a": {{Version: "0.1.0", Requires: map[string]string{"b": "=1.2.3"}}}})
	for _, v := range []string{"0.1.0-beta", "0.1.0+test", "v1.2.3", "1.02.3", "1.2", "1.2.x", "", strings.Repeat("1", 65) + ".0.0"} {
		bad(map[string][]releaseMeta{"a": {{Version: v}}})
	}
	for _, r := range []string{"", ">=1.0.0", "1.0.0", "=1.0.0 ", "==1.0.0", "=v1.0.0", ">=1.0.0 <=2.0.0", ">=2.0.0 <2.0.0", ">=2.0.0 <1.0.0", ">=0.0.0 <2.0.0 || =3.0.0"} {
		bad(map[string][]releaseMeta{"a": {{Version: "2.0.0"}, {Version: "1.0.0", Requires: map[string]string{"a": r}}}})
	}
}

func TestReleaseSearchBound(t *testing.T) {
	in := map[string][]releaseMeta{"y": {{Version: "0.0.1", Requires: map[string]string{"z": "=1.0.0"}}}, "z": {{Version: "0.0.1"}}}
	for _, name := range "abcdefghijklmnopq" {
		in[string(name)] = []releaseMeta{{Version: "0.0.1"}, {Version: "0.0.2"}}
	}
	if got, err := selectVersions(in); got != nil || !errors.Is(err, errReleaseLimit) {
		t.Fatal("search budget", err)
	}
}
