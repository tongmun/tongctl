package desk

import "testing"

func TestPrivateImagePolicy(t *testing.T) {
	for _, tc := range []struct {
		mode        string
		equal, want bool
	}{
		{"private", true, true}, {"private", false, false}, {"", true, false}, {"local", true, false}, {"private ", true, false},
	} {
		if privateImageAllowed(tc.mode, tc.equal) != tc.want {
			t.Fatal("잘못된 비공개 이미지 판정")
		}
	}
	if privateLinkValue([]byte("tongmun/pkg/login.bootstrapMode=private")) != "" {
		t.Fatal("문자열만으로 링크 값 인정")
	}
}
