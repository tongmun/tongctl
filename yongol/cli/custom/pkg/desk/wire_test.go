package desk

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// socket은 가짜 통문의 wss 문이다. 연결 하나에서 요청 하나만 받고 답 하나를 준다.
func (f *fake) socket(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	k := f.holder(r)
	at := len(f.bodies)
	f.headers = append(f.headers, r.Header.Get("Authorization"))
	f.bodies = append(f.bodies, "")
	f.mu.Unlock()
	if r.TLS == nil || r.Method != "GET" || r.ProtoMajor != 1 || r.URL.RequestURI() != "/ws" || len(r.Header.Values("Authorization")) != 1 || r.Header.Values("Origin") != nil || r.Header.Values("Cookie") != nil {
		f.t.Error("wss 문에 붙는 요청의 꼴이 다르다")
	}
	if k == nil {
		f.refuse(w, 401, "unauthorized")
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		f.t.Error("WebSocket을 열지 못했다", err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxBody)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	kind, data, err := conn.Read(ctx)
	if err != nil {
		return
	}
	if kind != websocket.MessageText {
		f.t.Error("글이 아닌 프레임을 보냈다")
	}
	f.mu.Lock()
	f.bodies[at] = string(data)
	var out []byte
	done := false
	if f.onAsk != nil {
		out, done = f.onAsk(data)
	}
	if !done {
		out = f.reply(k, data)
	}
	f.mu.Unlock()
	if out == nil {
		// 닫는 사유에 키를 비춰 오류로 새는지 본다.
		conn.Close(websocket.StatusInternalError, r.Header.Get("Authorization"))
		return
	}
	if conn.Write(ctx, websocket.MessageText, out) != nil {
		return
	}
	if _, _, err := conn.Read(ctx); err == nil {
		f.t.Error("연결 하나에 요청을 둘 보냈다")
	}
}

func wire(v any) []byte { return []byte(text2json(v)) }

func wireError(code string) []byte {
	return wire(map[string]any{"type": "error", "version": 1, "code": code})
}

// shape는 required가 모두 있고 optional 말고 다른 이름이 없는지 본다.
func shape(raw map[string]json.RawMessage, required []string, optional ...string) bool {
	n := 0
	for _, k := range required {
		if raw[k] == nil {
			return false
		}
	}
	for _, k := range optional {
		if raw[k] != nil {
			n++
		}
	}
	return n+len(required) == len(raw)
}

// reply는 요청 하나를 처리하고 답을 만든다. 잠금을 쥔 채 부른다.
func (f *fake) reply(k *fakeKey, data []byte) []byte {
	var raw map[string]json.RawMessage
	var in struct {
		Type, Publisher, ID string
		Version             int
		Limit, Wait         int
		ReplyToID           string `json:"reply_to_id"`
	}
	if json.Unmarshal(data, &raw) != nil || json.Unmarshal(data, &in) != nil || in.Version != 1 {
		return wireError("요청 형식 오류")
	}
	switch in.Type {
	case "publish":
		var m message
		if json.Unmarshal(data, &m) != nil || m.ID == "" || m.Topic == "" || m.Subject == "" || len(m.Payload) == 0 || m.Payload[0] != '{' ||
			!shape(raw, []string{"type", "version", "publisher", "id", "topic", "occurred_at", "subject", "payload", "kind"}, "recipient", "reply_to") ||
			m.Kind != "report" && m.Kind != "command" || m.Kind == "command" && m.ReplyTo != nil || raw["recipient"] != nil && m.Recipient == "" {
			return wireError("요청 형식 오류")
		}
		if _, err := time.Parse(time.RFC3339, m.OccurredAt); err != nil {
			return wireError("요청 형식 오류")
		}
		if in.Publisher != k.name {
			return wireError("본인 아님")
		}
		if !contains(k.publish, m.Topic) {
			return wireError("허용 안 된 발행 주제")
		}
		at := replyTo{k.name, m.ID}
		if old, stored := f.messages[at]; stored {
			if !reflect.DeepEqual(old, m) {
				return wireError("발행 내용 충돌")
			}
		} else {
			if m.Recipient != "" && !f.takes(m.Recipient, m.Topic) {
				return wireError("전달 불가")
			}
			f.messages[at] = m
			f.order = append(f.order, at)
			f.deliver(k.name, m)
		}
		return wire(map[string]any{"type": "accepted", "version": 1, "publisher": k.name, "id": m.ID})
	case "pull":
		f.fetches++
		if f.onFetch != nil {
			f.onFetch(k.name)
		}
		if !shape(raw, []string{"type", "version", "limit", "wait"}, "reply_to_id") || in.Limit != 1 || in.Wait < 0 || in.Wait > 30 || raw["reply_to_id"] != nil && in.ReplyToID == "" {
			f.t.Error("pull의 꼴이 다르다")
			return wireError("요청 형식 오류")
		}
		out := []delivery{}
		for _, d := range f.queue[k.name] {
			if in.ReplyToID != "" && (d.ReplyTo == nil || *d.ReplyTo != replyTo{k.name, in.ReplyToID}) {
				continue
			}
			out = append(out, d)
			break
		}
		return wire(map[string]any{"type": "pulled", "version": 1, "deliveries": out})
	case "ack":
		if !shape(raw, []string{"type", "version", "publisher", "id"}) {
			return wireError("요청 형식 오류")
		}
		q := f.queue[k.name]
		for i, d := range q {
			if d.Publisher == in.Publisher && d.ID == in.ID {
				f.queue[k.name] = append(q[:i:i], q[i+1:]...)
				return wire(map[string]any{"type": "acked", "version": 1, "publisher": in.Publisher, "id": in.ID})
			}
		}
		return wireError("확인할 배달 없음")
	}
	return wireError("모르는 종류")
}

// takes는 그 이름의 키가 주제를 받는지다. 잠금을 쥔 채 부른다.
func (f *fake) takes(name, topic string) bool {
	for _, k := range f.keys {
		if k.name == name && !k.revoked && contains(k.subscribe, topic) {
			return true
		}
	}
	return false
}

func (f *fake) set(do func()) { f.mu.Lock(); defer f.mu.Unlock(); do() }

// lastFrame은 마지막으로 받은 요청이다.
func (f *fake) lastFrame(t *testing.T) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var v map[string]any
	if err := json.Unmarshal([]byte(f.bodies[len(f.bodies)-1]), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func hiddenKey(t *testing.T, b *bench, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("성공했다")
	}
	if s := err.Error() + b.out.String(); strings.Contains(s, keyPrefix) || strings.Contains(s, b.key("default")[len(keyPrefix):]) {
		t.Fatal("키가 나왔다")
	}
}

func TestRecipientGetsItAlone(t *testing.T) {
	b := newBench(t)
	b.login("mine", "desk", "ask", "") // 프로필 이름과 키 이름이 다르다
	b.login("one", "worker-1", "", "ask")
	b.login("two", "worker-2", "", "ask")
	send := func(do func(context.Context, desk, options) error, kv ...any) map[string]any {
		t.Helper()
		if err := do(context.Background(), b.d, b.opts(append([]any{"profile", "mine", "topic", "ask", "subject", "s", "wait", int64(0)}, kv...)...)); err != nil {
			t.Fatal(err)
		}
		var frame map[string]any
		b.f.set(func() {
			for _, body := range b.f.bodies {
				if strings.Contains(body, `"type":"publish"`) {
					frame = nil
					json.Unmarshal([]byte(body), &frame)
				}
			}
		})
		if frame["publisher"] != "desk" || frame["version"] != float64(1) {
			t.Fatalf("발행자나 버전이 다르다: %v", frame)
		}
		return frame
	}
	queued := func(one, two int) {
		t.Helper()
		if len(b.f.queue["worker-1"]) != one || len(b.f.queue["worker-2"]) != two {
			t.Fatalf("쌓인 수가 다르다: %d %d", len(b.f.queue["worker-1"]), len(b.f.queue["worker-2"]))
		}
	}
	if f := send(publish, "recipient", "worker-2"); f["kind"] != "report" || f["recipient"] != "worker-2" {
		t.Fatal(f)
	}
	queued(0, 1)
	if f := send(request, "recipient", "worker-1"); f["kind"] != "command" || f["recipient"] != "worker-1" {
		t.Fatal(f)
	}
	queued(1, 1)
	// 생략하면 필드를 보내지 않고 모두에게 간다.
	f := send(publish)
	if _, given := f["recipient"]; given || f["kind"] != "report" {
		t.Fatal(f)
	}
	queued(2, 2)
	// 답은 request로 보내도 보고다. 수신자는 요청자와 같을 때만 받는다.
	if f := send(request, "reply-publisher", "worker-1", "reply-id", "q", "recipient", "worker-1"); f["kind"] != "report" || f["recipient"] != "worker-1" {
		t.Fatal(f)
	}
	queued(3, 2)
	b.out.Reset()
	if err := receive(context.Background(), b.d, b.opts("profile", "one", "wait", int64(0))); err != nil {
		t.Fatal(err)
	}
	if got := b.lines(); len(got) != 3 || got[0]["kind"] != "command" || got[0]["recipient"] != "worker-1" || got[1]["recipient"] != nil {
		t.Fatal(got)
	}
	queued(0, 2)
	// 받을 사람이 없으면 거절이다.
	err := publish(context.Background(), b.d, b.opts("profile", "mine", "topic", "ask", "subject", "s", "recipient", "nobody"))
	if err == nil || !strings.Contains(err.Error(), "recipient_not_found") {
		t.Fatal(err)
	}
	queued(0, 2)
}

// 명시한 빈 값과 잘못된 이름은 전역 발행이 되지 않고, 파일도 올리지 않는다.
func TestBadRecipientSendsNothing(t *testing.T) {
	d := newDepot(t)
	path := d.write("a.txt", []byte("내용"))
	before := len(d.f.bodies)
	for label, kv := range map[string][]any{
		"빈 값":    {"recipient", ""},
		"값 없음":   {"recipient", nil},
		"공백":     {"recipient", " "},
		"앞 공백":   {"recipient", " taker"},
		"줄바꿈":    {"recipient", "taker\n"},
		"긴 이름":   {"recipient", strings.Repeat("a", maxNameLen+1)},
		"다른 요청자": {"recipient", "taker", "reply-publisher", "other", "reply-id", "q"},
		"빈 값과 답": {"recipient", "", "reply-publisher", "taker", "reply-id", "q"},
	} {
		for name, do := range map[string]func(context.Context, desk, options) error{"publish": publish, "request": request} {
			for _, file := range []string{"", path} {
				d.out.Reset()
				err := do(context.Background(), d.d, d.opts(append([]any{"profile", "a", "topic", "note", "subject", "s", "wait", int64(0), "file", file}, kv...)...))
				if err == nil || !strings.Contains(err.Error(), "--recipient") || d.out.Len() != 0 {
					t.Fatal(label, name, err)
				}
			}
		}
	}
	if len(d.f.bodies) != before || len(d.calls) != 0 || len(d.f.messages) != 0 {
		t.Fatal("거절할 수신자로 통문에 요청했다")
	}
}

// HTTP/2를 쓰는 서버에도 HTTP/1.1로 붙고, 받은 쿠키를 돌려보내지 않는다. 붙기 전의 거절에서 키가 새지 않는다.
func TestWireHandshake(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	var seen []string
	answer := func(w http.ResponseWriter, r *http.Request) {}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Proto+" "+r.URL.RequestURI()+" "+r.Header.Get("Cookie")+r.Header.Get("Origin"))
		w.Header().Set("Set-Cookie", "a=b; Path=/")
		answer(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	c, _ := loadCredentials(b.d.home)
	p := c.Profiles["default"]
	p.Server, p.CAFile = srv.URL, ca
	c.Profiles["default"] = p
	if err := saveCredentials(b.d.home, c); err != nil {
		t.Fatal(err)
	}
	raw := func(w http.ResponseWriter, text string) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString(text)
		buf.Flush()
	}
	for label, tt := range map[string]struct {
		answer func(http.ResponseWriter, *http.Request)
		want   string
	}{
		"401": {func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			json.NewEncoder(w).Encode(map[string]string{"code": strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		}, "HTTP 401"},
		"503": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, "HTTP 503"},
		"200": {func(w http.ResponseWriter, r *http.Request) {}, "HTTP 200"},
		"깨진 응답": {func(w http.ResponseWriter, r *http.Request) {
			raw(w, r.Header.Get("Authorization")+"\r\n\r\n")
		}, "연결 오류"},
		"깨진 101": {func(w http.ResponseWriter, r *http.Request) {
			raw(w, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: "+r.Header.Get("Authorization")+"\r\n\r\n")
		}, "형식"},
	} {
		answer = tt.answer
		seen = nil
		for _, err := range []error{
			publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s")),
			receive(context.Background(), b.d, b.opts("wait", int64(0))),
		} {
			hiddenKey(t, b, err)
			if !strings.Contains(err.Error(), tt.want) || strings.Contains(err.Error(), "접수됐는지") {
				t.Fatal(label, err)
			}
		}
		if !reflect.DeepEqual(seen, []string{"HTTP/1.1 /ws ", "HTTP/1.1 /ws "}) {
			t.Fatalf("%s: 붙은 요청이 다르다: %q", label, seen)
		}
	}
}

func TestWireRefusals(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	for code, want := range map[string]string{
		"인증 안 됨": "unauthorized", "요청 형식 오류": "bad_request", "등록 전 요청": "not_registered",
		"등록 안 된 발행 주제": "topic_not_registered", "허용 안 된 발행 주제": "topic_not_allowed", "답할 요청 없음": "reply_not_allowed",
		"발행 내용 충돌": "message_conflict", "확인할 배달 없음": "delivery_not_found", "파일 준비 안 됨": "file_not_ready", "전달 불가": "recipient_not_found",
		"처음 보는 사유": "알 수 없는 사유", b.key("default"): "알 수 없는 사유", "": "알 수 없는 사유",
	} {
		b.f.set(func() { b.f.onAsk = func([]byte) ([]byte, bool) { return wireError(code), true } })
		for _, err := range []error{
			publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s")),
			receive(context.Background(), b.d, b.opts("wait", int64(0))),
		} {
			hiddenKey(t, b, err)
			var r *refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "처음 보는 사유") || strings.Contains(err.Error(), "접수됐는지") {
				t.Fatal(want, err)
			}
		}
	}
	if len(b.f.messages) != 0 || b.out.Len() != 0 {
		t.Fatal("거절을 접수로 봤다")
	}
}

// 답이 틀렸거나 없으면 성공으로 보지 않는다. 발행은 다시 보낼 식별자와 시각을 알린다.
func TestWireBadAnswers(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "news")
	const at = "2026-12-24T09:10:00+09:00"
	answer := func(raw string) {
		b.f.set(func() {
			b.f.onAsk = func([]byte) ([]byte, bool) {
				if raw == "" {
					return nil, true
				}
				return []byte(raw), true
			}
		})
	}
	send := func() error {
		return publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "id", "m-1", "occurred-at", at))
	}
	for _, raw := range []string{
		"", "{", "null", `[]`,
		`{"type":"accepted","publisher":"desk","id":"m-1"}`,
		`{"type":"accepted","version":2,"publisher":"desk","id":"m-1"}`,
		`{"type":"accepted","version":1,"publisher":"other","id":"m-1"}`,
		`{"type":"accepted","version":1,"publisher":"desk","id":"m-2"}`,
		`{"type":"accepted","version":1,"id":"m-1"}`,
		`{"type":"acked","version":1,"publisher":"desk","id":"m-1"}`,
		`{"type":"accepted","version":1,"publisher":"desk","id":"m-1","pad":"` + strings.Repeat("a", maxBody) + `"}`,
	} {
		answer(raw)
		err := send()
		hiddenKey(t, b, err)
		if !strings.Contains(err.Error(), "접수됐는지 알 수 없습니다") || !strings.Contains(err.Error(), `"m-1"`) || !strings.Contains(err.Error(), at) {
			t.Fatalf("%.80s: %v", raw, err)
		}
	}
	answer(`{"type":"accepted","version":1,"publisher":"desk","id":"m-1"}`)
	if err := send(); err != nil {
		t.Fatal(err)
	}
	b.out.Reset()

	item := func(more string) string {
		return `{"publisher":"worker","id":"n","topic":"news","occurred_at":"` + at + `","subject":"s","payload":{}` + more + `}`
	}
	pulled := func(items string) string { return `{"type":"pulled","version":1,"deliveries":` + items + `}` }
	for _, tt := range []struct{ raw, id string }{
		{"", ""},
		{`{"type":"pulled","version":1}`, ""},
		{pulled("null"), ""},
		{pulled("{}"), ""},
		{pulled("[null]"), ""},
		{pulled("[{}]"), ""},
		{pulled("[" + item("") + "," + item("") + "]"), ""},
		{pulled("[" + item(`,"recipient":"other"`) + "]"), ""},
		{pulled("[" + item(`,"reply_to":{"publisher":"other","id":"q"}`) + "]"), ""},
		{pulled("[" + item("") + "]"), "q"},
		{pulled("[" + item(`,"reply_to":{"publisher":"desk","id":"other"}`) + "]"), "q"},
		{pulled("[" + item(`,"reply_to":{"publisher":"other","id":"q"}`) + "]"), "q"},
		{`{"type":"accepted","version":1,"deliveries":[]}`, ""},
	} {
		answer(tt.raw)
		before := len(b.f.bodies)
		err := receive(context.Background(), b.d, b.opts("wait", int64(0), "request-id", tt.id))
		hiddenKey(t, b, err)
		if b.out.Len() != 0 || len(b.f.bodies) != before+1 {
			t.Fatal("틀린 배달을 냈거나 확인했다", tt.raw)
		}
	}

	// 다른 배달을 확인했다는 답은 확인이 아니다.
	b.f.set(func() {
		b.f.from("worker", "n-1", "news", `{}`, nil)
		b.f.onAsk = func(data []byte) ([]byte, bool) {
			return []byte(`{"type":"acked","version":1,"publisher":"worker","id":"other"}`), strings.Contains(string(data), `"type":"ack"`)
		}
	})
	hiddenKey(t, b, receive(context.Background(), b.d, b.opts("wait", int64(0))))
	if len(b.f.queue["desk"]) != 1 {
		t.Fatal("확인하지 않은 배달이 없어졌다")
	}
}

func TestWireSizeLimits(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "news")
	_, _, cl, err := connect(b.d, b.opts())
	if err != nil {
		t.Fatal(err)
	}
	m := message{ID: "m", Topic: "note", OccurredAt: "2026-12-24T09:10:00+09:00", Subject: "s", Kind: kindReport}
	fill := func(n int) json.RawMessage { return json.RawMessage(`{"x":"` + strings.Repeat("a", n) + `"}`) }
	m.Payload = fill(0)
	small, err := cl.encode(m)
	if err != nil {
		t.Fatal(err)
	}
	room := maxBody - 64 - len(small) - len("delivery") + len("publish")
	m.Payload = fill(room)
	if _, err := cl.publish(context.Background(), m); err != nil {
		t.Fatal("상한에 맞는 발행을 거절했다", err)
	}
	m.Payload = fill(room + 1)
	before := len(b.f.bodies)
	if _, err := cl.publish(context.Background(), m); !errors.Is(err, errTooLarge) || len(b.f.bodies) != before {
		t.Fatal("상한을 넘는 발행을 보냈다", err)
	}
	// 참조를 넣으면 넘을 메시지는 파일도 올리지 않는다.
	m.Payload = fill(room)
	file := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(file, []byte("내용"), 0o600)
	if err := cl.attach(context.Background(), &m, file); !errors.Is(err, errTooLarge) || len(b.f.bodies) != before {
		t.Fatal("보내지 못할 메시지의 파일을 올렸다", err)
	}
	// 응답은 1 MiB까지 받는다.
	head, foot := `{"type":"pulled","version":1,"deliveries":[],"pad":"`, `"}`
	for extra, ok := range map[int]bool{0: true, 1: false} {
		answer := head + strings.Repeat("a", maxBody-len(head)-len(foot)+extra) + foot
		b.f.set(func() { b.f.onAsk = func([]byte) ([]byte, bool) { return []byte(answer), true } })
		if _, err := cl.pull(context.Background(), "", 0); (err == nil) != ok {
			t.Fatal("응답 상한이 다르다", extra, err)
		}
	}
}

// 요청마다 연결 하나를 쓰고, 프레임의 필드가 정한 것과 같다.
func TestWireOneRequestPerConnection(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "news")
	b.f.set(func() { b.f.from("worker", "n-1", "news", `{}`, &replyTo{"desk", "q"}) })
	before := len(b.f.bodies)
	if err := receive(context.Background(), b.d, b.opts("wait", int64(0), "request-id", "q")); err != nil {
		t.Fatal(err)
	}
	pull := map[string]any{"type": "pull", "version": 1.0, "limit": 1.0, "wait": 0.0, "reply_to_id": "q"}
	want := []map[string]any{pull, {"type": "ack", "version": 1.0, "publisher": "worker", "id": "n-1"}, pull}
	var got []map[string]any
	for _, body := range b.f.bodies[before:] {
		var v map[string]any
		json.Unmarshal([]byte(body), &v)
		got = append(got, v)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("주고받은 요청이 다르다: %v", got)
	}
	// 필터가 없으면 이름도 보내지 않는다.
	if err := receive(context.Background(), b.d, b.opts("wait", int64(0))); err != nil {
		t.Fatal(err)
	}
	if _, given := b.f.lastFrame(t)["reply_to_id"]; given {
		t.Fatal("필터 없이 reply_to_id를 보냈다")
	}
}
