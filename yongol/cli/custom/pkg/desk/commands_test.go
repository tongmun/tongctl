package desk

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

const officeList = `{"service":"office","commands":[{"operationId":"ReadTotals","path":"/api/office/commands/totals","parameters":["group"],"output":{"when":"datetime","last":"datetime?","count":"integer","open":"boolean","group":"string"}}]}`
const totals = `{"count":9007199254740993,"group":"blue","last":null,"open":false,"when":"2026-12-25T12:00:00Z"}`

func (b *bench) commandReply(list, result string, status int) {
	b.f.mu.Lock()
	defer b.f.mu.Unlock()
	b.f.onCommands = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.RequestURI() {
		case "/api/office/commands":
			io.WriteString(w, list)
		case "/api/office/commands/totals?group=blue", "/api/office/commands/totals":
			w.WriteHeader(status)
			io.WriteString(w, result)
		default:
			b.t.Error("unexpected request")
		}
	}
}

func TestCommandsDiscoveryAndRead(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "a", "b")
	b.commandReply(officeList, totals, 200)
	o := b.opts("service", "office")
	if err := commands(t.Context(), b.d, o); err != nil || !strings.Contains(b.out.String(), "ReadTotals") {
		t.Fatal(err)
	}
	b.out.Reset()
	o["operation"] = "ReadTotals"
	o["args"] = `{"group":"blue"}`
	if err := commands(t.Context(), b.d, o); err != nil || strings.TrimSpace(b.out.String()) != totals {
		t.Fatal(err)
	}
	b.out.Reset()
	b.commandReply(`{"service":"office","commands":[]}`, totals, 200)
	if commands(t.Context(), b.d, o) == nil || b.out.Len() != 0 {
		t.Fatal("stale command")
	}
	// 토문이 명령 이름과 인자 구성을 바꿔도 새로운 목록만으로 실행한다.
	next := strings.NewReplacer("ReadTotals", "Overview", `["group"]`, "[]").Replace(officeList)
	b.commandReply(next, totals, 200)
	if err := commands(t.Context(), b.d, b.opts("service", "office", "operation", "Overview")); err != nil || strings.TrimSpace(b.out.String()) != totals {
		t.Fatal("updated command", err)
	}
}

func TestCommandsNoUnverifiedOutput(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "a", "b")
	o := b.opts("service", "office", "operation", "ReadTotals", "args", `{"group":"blue"}`)
	for _, tc := range []struct {
		list, result string
		code         int
	}{
		{officeList, totals, 202}, {officeList, totals, 403}, {officeList, "", 200},
		{officeList, strings.Replace(totals, "blue", "tmk1_synthetic", 1), 200},
		{officeList, strings.Replace(totals, "false", "0", 1), 200},
		{officeList, strings.Replace(totals, "null", "0", 1), 200},
		{officeList, strings.Replace(totals, `"last":null,`, "", 1), 200},
		{officeList, strings.Replace(totals, "9007199254740993", "9223372036854775808", 1), 200},
		{officeList, strings.Replace(totals, "2026-12-25T12:00:00Z", "invalid", 1), 200},
		{officeList, strings.Replace(totals, "{", `{"approval":"private",`, 1), 200},
		{officeList, strings.Replace(totals, "{", `{"count":1,`, 1), 200},
		{strings.Replace(officeList, "/office/", "/elsewhere/", 1), totals, 200},
		{strings.Replace(officeList, "ReadTotals", "Different", 1), totals, 200},
	} {
		b.commandReply(tc.list, tc.result, tc.code)
		if err := commands(t.Context(), b.d, o); err == nil || strings.Contains(err.Error(), "private") || b.out.Len() != 0 {
			t.Fatal("unverified response")
		}
	}
	b.commandReply(officeList, totals, 200)
	for _, args := range []string{"", "null", "{}", `{"group":"blue","group":"blue"}`, `{"group":"blue","extra":"x"}`} {
		o["args"] = args
		if commands(t.Context(), b.d, o) == nil || b.out.Len() != 0 {
			t.Fatal("invalid args")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if commands(ctx, b.d, b.opts("service", "office")) == nil || b.out.Len() != 0 {
		t.Fatal("timeout")
	}
}
