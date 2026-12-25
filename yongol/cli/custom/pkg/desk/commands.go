package desk

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type commandList struct {
	Service  string        `json:"service"`
	Commands []commandSpec `json:"commands"`
}

type commandSpec struct {
	Operation  string            `json:"operationId"`
	Path       string            `json:"path"`
	Parameters []string          `json:"parameters"`
	Output     map[string]string `json:"output"`
}

var (
	commandSlug    = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")
	commandID      = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_]{0,63}$")
	commandField   = regexp.MustCompile("^[a-z][a-z0-9_]{0,62}$")
	commandToken   = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._+-]{0,62}$")
	sensitiveField = regexp.MustCompile("(?i)token|secret|password|credential|approval|authorization|cookie|private|email|(^|_)key($|_)")
	badCommand     = errors.New("토문의 명령 목록이나 응답 형식이 잘못됐습니다")
	badArguments   = errors.New("명령의 필수 입력과 값 형식을 확인하세요")
)

func safeCommandJSON(data []byte) bool {
	return !strings.Contains(string(data), keyPrefix) && guard(func() ([]hit, error) { return scanJSON(data) }) == nil
}

func (cl *client) commandGet(ctx context.Context, path string, q url.Values, out any) error {
	resp, err := cl.open(ctx, http.MethodGet, path, q, "", nil)
	if err != nil {
		var api *apiError
		if errors.As(err, &api) {
			return &apiError{Status: api.Status}
		}
		return errors.New("통문에서 명령 응답을 받지 못했습니다")
	}
	defer resp.Body.Close()
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" || resp.StatusCode != http.StatusOK {
		return badCommand
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(data) > 65536 || jsonv2.Unmarshal(data, out, jsonv2.RejectUnknownMembers(true)) != nil {
		return badCommand
	}
	// 이스케이프된 문자열도 실제 출력되는 값으로 검사한다.
	normalized, err := json.Marshal(out)
	if err != nil || !safeCommandJSON(normalized) {
		return badCommand
	}
	return nil
}

func (spec commandSpec) valid(prefix string) bool {
	suffix, ok := strings.CutPrefix(spec.Path, prefix+"/")
	if !ok || !commandSlug.MatchString(suffix) || !commandID.MatchString(spec.Operation) || spec.Operation == "CommandSet" {
		return false
	}
	if spec.Parameters == nil || len(spec.Parameters) > 8 || len(spec.Output) == 0 || len(spec.Output) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, k := range spec.Parameters {
		if !commandField.MatchString(k) || sensitiveField.MatchString(k) || seen[k] {
			return false
		}
		seen[k] = true
	}
	for k, typ := range spec.Output {
		if !commandField.MatchString(k) || sensitiveField.MatchString(k) {
			return false
		}
		switch typ {
		case "string", "integer", "boolean", "datetime", "datetime?":
		default:
			return false
		}
	}
	return true
}

func (list commandList) check(service, prefix string) error {
	if list.Service != service || list.Commands == nil || len(list.Commands) > 32 {
		return badCommand
	}
	ids, paths := map[string]bool{}, map[string]bool{}
	for _, s := range list.Commands {
		if !s.valid(prefix) || ids[s.Operation] || paths[s.Path] {
			return badCommand
		}
		ids[s.Operation], paths[s.Path] = true, true
	}
	return nil
}

func commandArgs(o options) (url.Values, error) {
	q := url.Values{}
	raw, set := o["args"]
	if !set {
		return q, nil
	}
	text, _ := raw.(string)
	var args map[string]string
	if o.str("operation") == "" || len(text) > 4096 || jsonv2.Unmarshal([]byte(text), &args) != nil || args == nil || len(args) > 8 || !safeCommandJSON([]byte(text)) {
		return nil, badArguments
	}
	for k, v := range args {
		if !commandField.MatchString(k) || sensitiveField.MatchString(k) || !commandToken.MatchString(v) || strings.Contains(v, keyPrefix) {
			return nil, badArguments
		}
		q.Set(k, v)
	}
	return q, nil
}

func commandValue(raw json.RawMessage, typ string) bool {
	if string(raw) == "null" {
		return typ == "datetime?"
	}
	switch typ {
	case "boolean":
		var value bool
		return json.Unmarshal(raw, &value) == nil
	case "integer":
		var value int64
		return json.Unmarshal(raw, &value) == nil
	case "datetime", "datetime?":
		var value time.Time
		return json.Unmarshal(raw, &value) == nil
	case "string":
		var value string
		return json.Unmarshal(raw, &value) == nil && (value == "" || commandToken.MatchString(value)) && !strings.Contains(value, keyPrefix)
	}
	return false
}

func (s commandSpec) invoke(ctx context.Context, cl *client, q url.Values, w io.Writer) error {
	if len(q) != len(s.Parameters) {
		return badArguments
	}
	for _, k := range s.Parameters {
		if !q.Has(k) {
			return badArguments
		}
	}
	var response map[string]json.RawMessage
	if err := cl.commandGet(ctx, s.Path, q, &response); err != nil {
		return err
	}
	if len(response) != len(s.Output) {
		return badCommand
	}
	for k, t := range s.Output {
		if !commandValue(response[k], t) {
			return badCommand
		}
	}
	return emit(w, response)
}

func commands(ctx context.Context, d desk, o options) error {
	service, op := o.str("service"), o.str("operation")
	_, invoke := o["operation"]
	if !commandSlug.MatchString(service) || invoke && !commandID.MatchString(op) {
		return badArguments
	}
	q, err := commandArgs(o)
	if err != nil {
		return err
	}
	_, _, cl, err := connect(d, o)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prefix := "/api/" + service + "/commands"
	var list commandList
	if err = cl.commandGet(ctx, prefix, nil, &list); err != nil {
		return err
	}
	if err = list.check(service, prefix); err != nil {
		return err
	}
	if !invoke {
		return emit(d.out, list)
	}
	for _, s := range list.Commands {
		if s.Operation == op {
			return s.invoke(ctx, cl, q, d.out)
		}
	}
	return errors.New("이 토문의 허용된 명령 목록에 해당 작업이 없습니다")
}
