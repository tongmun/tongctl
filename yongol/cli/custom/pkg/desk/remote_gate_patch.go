package desk

import (
	"context"
	"errors"
	"maps"
	"os/exec"
	"reflect"
	"strings"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

var (
	errGateConflict = errors.New("GateMan 배포 버전 충돌")
	errGateChanged  = errors.New("GateMan 배포 UID 또는 설정이 변경되어 패치를 중단했습니다")
	errGateMissing  = errors.New("GateMan 대상 배포가 없습니다")
	errGateDenied   = errors.New("GateMan 배포 패치 권한이 거부되었습니다. gateman 네임스페이스의 Deployment 변경 권한을 확인하세요")
	errGateInvalid  = errors.New("GateMan 배포 패치 요청이 거부되었습니다. UID와 배포 형식 또는 검증 정책을 확인하세요")
	errGateUnknown  = errors.New("GateMan 배포 패치 결과를 확인하지 못했습니다. API 연결과 현재 배포 상태를 확인하세요")
)

// 이 명령만 짧은 진단을 메모리에서 분류한다. stderr는 사용자 오류에 넣지 않는다.
func isGatePatch(args []string) bool {
	return len(args) == 13 && args[3] == "patch" && args[4] == "deployment" && args[5] == gatePrivate && args[6] == "--namespace" && args[7] == "gateman" && args[8] == "--type=json" && args[9] == "-p"
}

type gateDiagnostic struct {
	data      []byte
	truncated bool
}

func (d *gateDiagnostic) Write(p []byte) (int, error) {
	if !d.truncated && len(d.data)+len(p) <= 4096 {
		d.data = append(d.data, p...)
	} else {
		d.truncated = true
	}
	return len(p), nil
}

func gateFailure(raw []byte) error {
	msg := strings.TrimSpace(string(raw))
	switch {
	case msg == `Error from server (Conflict): Operation cannot be fulfilled on deployments.apps "gateman-tongmun": the object has been modified; please apply your changes to the latest version and try again`:
		return errGateConflict
	case strings.HasPrefix(msg, "Error from server (Forbidden):"), strings.HasPrefix(msg, "Error from server (Unauthorized):"):
		return errGateDenied
	case strings.HasPrefix(msg, "Error from server (NotFound):"):
		return errGateMissing
	case strings.HasPrefix(msg, "The request is invalid:"), strings.HasPrefix(msg, "Error from server (Invalid):"), strings.HasPrefix(msg, "Error from server (BadRequest):"):
		return errGateInvalid
	default:
		return errGateUnknown
	}
}

func gatePatchFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var ex *exec.ExitError
	if errors.As(err, &ex) && ex.ExitCode() == 1 {
		defer clear(ex.Stderr)
		if len(ex.Stderr) > 4096 {
			return errGateUnknown
		}
		return gateFailure(ex.Stderr)
	}
	for _, known := range []error{errGateConflict, errGateDenied, errGateInvalid, errGateMissing, context.DeadlineExceeded, context.Canceled} {
		if err == known {
			return known
		}
	}
	return errGateUnknown
}

// 상태와 서버 발급 버전 외에는 모두 처음 승인한 배포와 같아야 한다.
func sameGateDeployment(before, after obj) bool {
	stable := func(dep obj) obj {
		d := maps.Clone(dep)
		m := maps.Clone(child(dep, "metadata"))
		delete(d, "status")
		delete(m, "resourceVersion")
		d["metadata"] = m
		return d
	}
	return before != nil && after != nil && word(child(before, "metadata"), "uid") != "" && reflect.DeepEqual(stable(before), stable(after))
}

func retryGatePatch(previous, current obj, failure error, attempt int) bool {
	facts := tm.NewContext()
	rv := word(child(current, "metadata"), "resourceVersion")
	facts.Set("patch", obj{"conflict": errors.Is(failure, errGateConflict), "attempt": attempt, "same": sameGateDeployment(previous, current), "changed": rv != "" && rv != word(child(previous, "metadata"), "resourceVersion")})
	score, _ := policy.CheckingRetryGatePatch(facts, nil)
	return score > 0
}

func (s *initSession) applyGatePatch(ctx context.Context, before obj, domain string, enabled bool) error {
	var conflict error
	for attempt := 1; attempt <= 2; attempt++ {
		if id, e := s.cluster(ctx); e != nil || id != s.uid {
			return errGatePlan
		}
		if enabled {
			if e := s.checkRemoteAuth(ctx, domain); e != nil {
				return e
			}
		}
		current, e := s.get(ctx, gateDeployment)
		if e != nil {
			return e
		}
		if !sameGateDeployment(before, current) {
			return errGateChanged
		}
		if conflict != nil && !retryGatePatch(before, current, conflict, attempt-1) {
			return errors.New("GateMan 충돌 후 새 배포 버전을 확인하지 못해 중단했습니다")
		}
		patch, e := gatePatch(current, domain, enabled)
		if e != nil {
			return e
		}
		if len(patch) == 0 {
			return nil
		}
		_, e = s.call(ctx, nil, "patch", "deployment", gatePrivate, "--namespace", "gateman", "--type=json", "-p", string(patch), "-o", "name")
		if e == nil {
			return nil
		}
		conflict = gatePatchFailure(ctx, e)
		if !errors.Is(conflict, errGateConflict) {
			return conflict
		}
		before = current
	}
	return errors.New("GateMan 배포 버전이 다시 충돌했습니다. 한 차례 재시도 후 중단했습니다")
}
