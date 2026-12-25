package desk

import _ "embed"

// 두 스택은 기존 자원을 가져오지 않는다. 웹 보안 그룹은 VPC 원본을
// 만든 뒤 같은 VPC의 CloudFront 관리 그룹을 확인한 경우에만 연결한다.
//
//go:embed remote_stack_regional.json
var regionalStack string

//go:embed remote_stack_global.json
var globalStack string

func remoteStackTemplate(global bool) string {
	if global {
		return globalStack
	}
	return regionalStack
}
