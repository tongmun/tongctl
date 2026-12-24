package desk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fake는 docs/openapi.yaml 초안대로 답하는 가짜 통문 https 문이다.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	ca  string

	mu       sync.Mutex
	keys     map[string]*fakeKey // 키 해시 → 키
	logins   map[string]*fakeLogin
	messages map[replyTo]message // 발행자·식별자 → 발행
	order    []replyTo
	queue    map[string][]delivery // 키 이름 → 확인 전 배달
	headers  []string              // 받은 Authorization 머리말
	bodies   []string              // 받은 요청 본문
	onPoll   func(*fakeLogin)      // 폴링 때마다 부른다
	onFetch  func(name string)     // 배달 조회 때마다 부른다
	fetches  int
}

type fakeKey struct {
	name               string
	publish, subscribe []string
	revoked            bool
}

type fakeLogin struct {
	name, hash         string
	publish, subscribe []string
	status             string
	polls              int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, keys: map[string]*fakeKey{}, logins: map[string]*fakeLogin{}, messages: map[replyTo]message{}, queue: map[string][]delivery{}}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	f.ca = filepath.Join(t.TempDir(), "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
	if err := os.WriteFile(f.ca, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func hashOf(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (f *fake) refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "error": code})
}

func (f *fake) answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = append(f.headers, r.Header.Get("Authorization"))
	f.bodies = append(f.bodies, string(body))
	if len(body) > maxBody {
		f.refuse(w, 413, "too_large")
		return
	}
	route := r.Method + " " + r.URL.Path
	switch route {
	case "POST /v1/login/requests":
		var in struct {
			Name      string   `json:"name"`
			Publish   []string `json:"publish"`
			Subscribe []string `json:"subscribe"`
			KeyHash   string   `json:"key_hash"`
		}
		if json.Unmarshal(body, &in) != nil || in.Name == "" || len(in.KeyHash) != 64 || in.Publish == nil || in.Subscribe == nil {
			f.refuse(w, 400, "bad_request")
			return
		}
		id := "req-" + strconv.Itoa(len(f.logins)+1)
		f.logins[id] = &fakeLogin{name: in.Name, hash: in.KeyHash, publish: in.Publish, subscribe: in.Subscribe, status: "pending"}
		f.answer(w, map[string]any{"request_id": id, "user_code": "BCDF-GHJK", "verification_url": f.srv.URL + "/approve?code=BCDF-GHJK", "expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339), "interval": 2})
		return
	case "POST /v1/login/poll":
		var in struct {
			RequestID string `json:"request_id"`
		}
		json.Unmarshal(body, &in)
		l := f.logins[in.RequestID]
		if l == nil {
			f.refuse(w, 404, "not_found")
			return
		}
		l.polls++
		if f.onPoll != nil {
			f.onPoll(l)
		}
		if l.status == "approved" {
			f.keys[l.hash] = &fakeKey{name: l.name, publish: l.publish, subscribe: l.subscribe}
		}
		f.answer(w, map[string]string{"status": l.status, "name": l.name})
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	k := f.keys[hashOf(token)]
	if !ok || !strings.HasPrefix(token, keyPrefix) || k == nil || k.revoked {
		f.refuse(w, 401, "unauthorized")
		return
	}
	switch route {
	case "GET /v1/whoami":
		f.answer(w, identity{Name: k.name, Publish: k.publish, Subscribe: k.subscribe})
	case "POST /v1/messages":
		var m message
		if json.Unmarshal(body, &m) != nil || m.ID == "" || m.Topic == "" || m.Subject == "" || len(m.Payload) == 0 || m.Payload[0] != '{' {
			f.refuse(w, 400, "bad_request")
			return
		}
		if _, err := time.Parse(time.RFC3339, m.OccurredAt); err != nil {
			f.refuse(w, 400, "bad_request")
			return
		}
		if !contains(k.publish, m.Topic) {
			f.refuse(w, 403, "topic_not_allowed")
			return
		}
		at := replyTo{k.name, m.ID}
		if old, stored := f.messages[at]; stored {
			if !reflect.DeepEqual(old, m) {
				f.refuse(w, 409, "conflict")
				return
			}
		} else {
			f.messages[at] = m
			f.order = append(f.order, at)
			f.deliver(k.name, m)
		}
		f.answer(w, map[string]string{"status": "accepted", "publisher": k.name, "id": m.ID})
	case "GET /v1/deliveries":
		f.fetches++
		if f.onFetch != nil {
			f.onFetch(k.name)
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if _, err := strconv.Atoi(r.URL.Query().Get("wait")); err != nil || limit < 1 {
			f.refuse(w, 400, "bad_request")
			return
		}
		want := r.URL.Query().Get("reply_to_id")
		out := []delivery{}
		for _, d := range f.queue[k.name] {
			if want != "" && (d.ReplyTo == nil || d.ReplyTo.Publisher != k.name || d.ReplyTo.ID != want) {
				continue
			}
			if len(out) < limit {
				out = append(out, d)
			}
		}
		f.answer(w, map[string]any{"deliveries": out})
	case "POST /v1/deliveries/ack":
		var in replyTo
		json.Unmarshal(body, &in)
		q := f.queue[k.name]
		for i, d := range q {
			if d.Publisher == in.Publisher && d.ID == in.ID {
				f.queue[k.name] = append(q[:i:i], q[i+1:]...)
				f.answer(w, map[string]string{"status": "acked", "publisher": in.Publisher, "id": in.ID})
				return
			}
		}
		f.refuse(w, 404, "no_delivery")
	default:
		f.refuse(w, 404, "not_found")
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// deliver는 주제를 받는 키마다 배달을 쌓는다. 잠금을 쥔 채 부른다.
func (f *fake) deliver(publisher string, m message) {
	for _, k := range f.keys {
		if !k.revoked && contains(k.subscribe, m.Topic) {
			f.queue[k.name] = append(f.queue[k.name], delivery{Publisher: publisher, ID: m.ID, Topic: m.Topic, OccurredAt: m.OccurredAt, Subject: m.Subject, Payload: m.Payload, ReplyTo: m.ReplyTo})
		}
	}
}

// from은 wss 참가자가 발행한 것처럼 메시지를 넣는다. 잠금을 쥔 채 부른다.
func (f *fake) from(publisher, id, topic string, payload string, to *replyTo) {
	f.deliver(publisher, message{ID: id, Topic: topic, OccurredAt: "2026-12-24T09:00:00+09:00", Subject: "s", Payload: json.RawMessage(payload), ReplyTo: to})
}

// clock은 쉬는 만큼만 흐르는 시계다.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Pause(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return ctx.Err()
}

type bench struct {
	t   *testing.T
	f   *fake
	d   desk
	out *bytes.Buffer
	clk *clock
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, f: newFake(t), out: &bytes.Buffer{}, clk: &clock{now: time.Now()}}
	b.d = desk{home: t.TempDir(), in: strings.NewReader(""), out: b.out, now: b.clk.Now, pause: b.clk.Pause}
	return b
}

func (b *bench) opts(kv ...any) options {
	o := options{"profile": "", "json": true}
	for i := 0; i < len(kv); i += 2 {
		o[kv[i].(string)] = kv[i+1]
	}
	return o
}

// login은 사람이 허락한 것으로 하고 프로필에 키를 받는다.
func (b *bench) login(profileName, keyName string, publish, subscribe string) {
	b.t.Helper()
	b.f.mu.Lock()
	b.f.onPoll = func(l *fakeLogin) { l.status = "approved" }
	b.f.mu.Unlock()
	err := login(context.Background(), b.d, b.opts("profile", profileName, "server", b.f.srv.URL, "ca", b.f.ca, "name", keyName, "publish", publish, "subscribe", subscribe, "wait", int64(600)))
	if err != nil {
		b.t.Fatal(err)
	}
	b.out.Reset()
}

func (b *bench) lines() []map[string]any {
	b.t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.out.String()), "\n") {
		if line == "" {
			continue
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			b.t.Fatalf("JSON이 아닌 출력: %q", line)
		}
		out = append(out, v)
	}
	return out
}

func (b *bench) key(profileName string) string {
	b.t.Helper()
	c, err := loadCredentials(b.d.home)
	if err != nil {
		b.t.Fatal(err)
	}
	return c.Profiles[profileName].Key
}

func TestLoginStoresKeyAndSendsOnlyHash(t *testing.T) {
	b := newBench(t)
	b.f.onPoll = func(l *fakeLogin) {
		if l.polls >= 3 {
			l.status = "approved"
		}
	}
	err := login(context.Background(), b.d, b.opts("server", b.f.srv.URL, "ca", b.f.ca, "name", "claude-desk", "publish", "ask.human, note", "subscribe", "answer", "wait", int64(600)))
	if err != nil {
		t.Fatal(err)
	}
	key := b.key("default")
	if !strings.HasPrefix(key, keyPrefix) || len(key) != len(keyPrefix)+43 {
		t.Fatalf("키 꼴이 다르다: 길이 %d", len(key))
	}
	b.f.mu.Lock()
	l := b.f.logins["req-1"]
	if l.hash != hashOf(key) || l.polls != 3 || !reflect.DeepEqual(l.publish, []string{"ask.human", "note"}) || !reflect.DeepEqual(l.subscribe, []string{"answer"}) {
		t.Fatalf("청한 내용이 다르다: %+v", l)
	}
	for i, body := range b.f.bodies {
		if strings.Contains(body, key) || strings.Contains(b.f.headers[i], key) {
			t.Fatal("로그인 중에 키 원문을 보냈다")
		}
	}
	b.f.mu.Unlock()
	if strings.Contains(b.out.String(), key) {
		t.Fatal("출력에 키가 있다")
	}
	lines := b.lines()
	if len(lines) != 2 || lines[0]["status"] != "pending" || lines[0]["user_code"] != "BCDF-GHJK" || lines[1]["status"] != "approved" || lines[1]["profile"] != "default" || lines[1]["name"] != "claude-desk" {
		t.Fatalf("출력이 다르다: %v", lines)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(storePath(b.d.home))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("키 파일 권한: %v %v", info.Mode().Perm(), err)
		}
		dir, _ := os.Stat(filepath.Dir(storePath(b.d.home)))
		if dir.Mode().Perm() != 0o700 {
			t.Fatalf("키 폴더 권한: %v", dir.Mode().Perm())
		}
	}
	left, _ := os.ReadDir(filepath.Dir(storePath(b.d.home)))
	if len(left) != 1 {
		t.Fatalf("임시 파일이 남았다: %v", left)
	}
}

func TestLoginTextOutputHidesKey(t *testing.T) {
	b := newBench(t)
	b.f.onPoll = func(l *fakeLogin) { l.status = "approved" }
	o := b.opts("server", b.f.srv.URL, "ca", b.f.ca, "name", "n", "publish", "", "subscribe", "", "wait", int64(600))
	o["json"] = false
	if err := login(context.Background(), b.d, o); err != nil {
		t.Fatal(err)
	}
	out := b.out.String()
	if strings.Contains(out, b.key("default")) || strings.Contains(out, keyPrefix) || !strings.Contains(out, "BCDF-GHJK") || !strings.Contains(out, "/approve?code=") {
		t.Fatalf("출력: %q", out)
	}
}

func TestLoginRefusedOrExpiredStoresNothing(t *testing.T) {
	for _, status := range []string{"denied", "expired", "pending", "odd"} {
		b := newBench(t)
		b.f.onPoll = func(l *fakeLogin) { l.status = status }
		err := login(context.Background(), b.d, b.opts("server", b.f.srv.URL, "ca", b.f.ca, "name", "n", "publish", "", "subscribe", "", "wait", int64(20)))
		if err == nil {
			t.Fatal(status, "허락 없이 끝났다")
		}
		if _, e := os.Stat(storePath(b.d.home)); !os.IsNotExist(e) {
			t.Fatal(status, "키 파일이 생겼다")
		}
		if status == "pending" && b.f.logins["req-1"].polls < 2 {
			t.Fatal("기다리는 동안 다시 묻지 않았다")
		}
	}
}

func TestLoginRejectsBadInput(t *testing.T) {
	b := newBench(t)
	base := func() options {
		return b.opts("server", b.f.srv.URL, "ca", b.f.ca, "name", "n", "publish", "", "subscribe", "", "wait", int64(600))
	}
	cases := map[string]func(options){
		"평문 주소":    func(o options) { o["server"] = strings.Replace(b.f.srv.URL, "https://", "http://", 1) },
		"주소 없음":    func(o options) { o["server"] = "" },
		"경로 있는 주소": func(o options) { o["server"] = b.f.srv.URL + "/x" },
		"이름 없음":    func(o options) { o["name"] = "" },
		"같은 주제":    func(o options) { o["publish"] = "a,a" },
		"빈 주제":     func(o options) { o["subscribe"] = "a,,b" },
		"긴 기다림":    func(o options) { o["wait"] = int64(901) },
		"프로필 이름":   func(o options) { o["profile"] = "a/b" },
		"없는 CA":    func(o options) { o["ca"] = filepath.Join(b.d.home, "none.pem") },
	}
	for label, change := range cases {
		o := base()
		change(o)
		if err := login(context.Background(), b.d, o); err == nil {
			t.Fatal(label, "받아들였다")
		}
	}
	if len(b.f.bodies) != 0 {
		t.Fatal("잘못된 입력으로 통문에 요청했다")
	}
}

func TestLoginRejectsUntrustedServerAndForeignLink(t *testing.T) {
	b := newBench(t)
	o := b.opts("server", b.f.srv.URL, "ca", "", "name", "n", "publish", "", "subscribe", "", "wait", int64(600))
	if err := login(context.Background(), b.d, o); err == nil {
		t.Fatal("믿지 않는 인증서의 서버에 붙었다")
	}
	// 다른 주소로 보내는 확인 주소는 받지 않는다.
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"request_id": "r", "user_code": "C", "verification_url": "https://evil.example/approve", "expires_at": time.Now().Add(time.Minute).Format(time.RFC3339), "interval": 1})
	}))
	defer other.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.Certificate().Raw}), 0o600)
	if err := login(context.Background(), b.d, b.opts("server", other.URL, "ca", ca, "name", "n", "publish", "", "subscribe", "", "wait", int64(600))); err == nil {
		t.Fatal("다른 주소의 확인 주소를 받았다")
	}
	if b.out.Len() != 0 {
		t.Fatalf("출력했다: %q", b.out.String())
	}
}

func TestProfilesAreSeparateAndReplaceable(t *testing.T) {
	b := newBench(t)
	b.login("claude", "claude-desk", "t", "")
	b.login("codex", "codex-desk", "t", "")
	first := b.key("claude")
	if first == b.key("codex") {
		t.Fatal("두 프로필의 키가 같다")
	}
	b.login("claude", "claude-desk-2", "t", "")
	if b.key("claude") == first || b.key("codex") == "" {
		t.Fatal("프로필 교체가 다른 프로필을 건드렸거나 바뀌지 않았다")
	}
	for prof, want := range map[string]string{"claude": "claude-desk-2", "codex": "codex-desk"} {
		b.out.Reset()
		if err := whoami(context.Background(), b.d, b.opts("profile", prof)); err != nil {
			t.Fatal(err)
		}
		if got := b.lines()[0]; got["name"] != want || got["profile"] != prof || got["server"] != b.f.srv.URL {
			t.Fatalf("%s: %v", prof, got)
		}
	}
	if whoami(context.Background(), b.d, b.opts("profile", "none")) == nil || whoami(context.Background(), b.d, b.opts()) == nil {
		t.Fatal("없는 프로필로 붙었다")
	}
}

func TestWhoamiShowsTopicsNotKey(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "a,b", "c")
	for _, asJSON := range []bool{true, false} {
		b.out.Reset()
		o := b.opts()
		o["json"] = asJSON
		if err := whoami(context.Background(), b.d, o); err != nil {
			t.Fatal(err)
		}
		out := b.out.String()
		if strings.Contains(out, b.key("default")) || strings.Contains(out, keyPrefix) || !strings.Contains(out, "desk") || !strings.Contains(out, "a") || !strings.Contains(out, "c") {
			t.Fatalf("출력: %q", out)
		}
	}
}

func TestPublishAcceptedAndIdempotent(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	o := b.opts("topic", "note", "subject", "repo-1", "payload", `{"n": 1}`, "id", "m-1", "reply-publisher", "other", "reply-id", "q-9")
	o["occurred-at"] = "2026-12-24T09:10:00+09:00"
	for i := 0; i < 2; i++ {
		if err := publish(context.Background(), b.d, o); err != nil {
			t.Fatal(err)
		}
		// 시계가 흘러도 같은 시각을 주면 같은 발행이다.
		b.clk.Pause(context.Background(), time.Minute)
	}
	if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "occurred-at", "yesterday")); err == nil {
		t.Fatal("시각이 아닌 값을 받았다")
	}
	got := b.lines()
	if len(got) != 2 || got[0]["status"] != "accepted" || got[0]["id"] != "m-1" || got[0]["publisher"] != "desk" {
		t.Fatalf("출력: %v", got)
	}
	m := b.f.messages[replyTo{"desk", "m-1"}]
	if len(b.f.order) != 1 || m.Topic != "note" || m.Subject != "repo-1" || string(m.Payload) != `{"n":1}` || m.ReplyTo == nil || *m.ReplyTo != (replyTo{"other", "q-9"}) {
		t.Fatalf("저장된 발행: %+v", m)
	}
	if b.f.headers[len(b.f.headers)-1] != "Bearer "+b.key("default") {
		t.Fatal("키를 Bearer로 보내지 않았다")
	}
	// 식별자를 주지 않으면 새로 만든다.
	b.out.Reset()
	if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s")); err != nil {
		t.Fatal(err)
	}
	if id, _ := b.lines()[0]["id"].(string); !strings.HasPrefix(id, "tc-") || len(id) != 35 {
		t.Fatalf("만든 식별자: %q", id)
	}
	if string(b.f.messages[b.f.order[1]].Payload) != "{}" {
		t.Fatal("빈 업무 자료가 {}가 아니다")
	}
}

func TestPublishRefusals(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	key := b.key("default")
	check := func(label string, err error, want int) {
		t.Helper()
		var e *apiError
		if err == nil {
			t.Fatal(label, "받아들였다")
		}
		if want != 0 && (!asAPI(err, &e) || e.Status != want) {
			t.Fatal(label, err)
		}
		if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), keyPrefix) {
			t.Fatal(label, "오류 문구에 키가 있다")
		}
	}
	check("허락 안 된 주제", publish(context.Background(), b.d, b.opts("topic", "secret", "subject", "s")), 403)
	publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "id", "same"))
	check("같은 식별자 다른 내용", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "other", "id", "same")), 409)
	b.f.mu.Lock()
	b.f.keys[hashOf(key)].revoked = true
	b.f.mu.Unlock()
	check("끊은 키", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s")), 401)
	check("끊은 키 whoami", whoami(context.Background(), b.d, b.opts()), 401)
	check("끊은 키 receive", receive(context.Background(), b.d, b.opts("wait", int64(0))), 401)

	sent := len(b.f.bodies)
	check("주제 없음", publish(context.Background(), b.d, b.opts("subject", "s")), 0)
	check("대상 없음", publish(context.Background(), b.d, b.opts("topic", "note")), 0)
	check("객체 아닌 자료", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload", `[1]`)), 0)
	check("깨진 자료", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload", `{"a":`)), 0)
	check("답 표시 반쪽", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "reply-id", "x")), 0)
	check("자료 둘", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload", "{}", "payload-file", "-")), 0)
	big := `{"x":"` + strings.Repeat("a", maxBody) + `"}`
	check("큰 자료", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload", big)), 0)
	nearly := `{"x":"` + strings.Repeat("a", maxBody-20) + `"}`
	check("본문이 넘는 자료", publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload", nearly)), 0)
	if len(b.f.bodies) != sent {
		t.Fatal("거절할 입력을 통문에 보냈다")
	}
}

func asAPI(err error, target **apiError) bool {
	for err != nil {
		if e, ok := err.(*apiError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestPayloadFromFileAndStdin(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	file := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(file, []byte(" {\"from\": \"file\"}\n"), 0o600)
	if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "id", "f", "payload-file", file)); err != nil {
		t.Fatal(err)
	}
	b.d.in = strings.NewReader(`{"from": "stdin"}`)
	if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "id", "i", "payload-file", "-")); err != nil {
		t.Fatal(err)
	}
	if string(b.f.messages[replyTo{"desk", "f"}].Payload) != `{"from":"file"}` || string(b.f.messages[replyTo{"desk", "i"}].Payload) != `{"from":"stdin"}` {
		t.Fatal("업무 자료가 다르다")
	}
	if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload-file", filepath.Join(t.TempDir(), "none"))); err == nil {
		t.Fatal("없는 파일을 받았다")
	}
}

func TestRequestGetsReplyWhileWaiting(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "ask", "answer")
	b.f.mu.Lock()
	b.f.onFetch = func(name string) {
		if b.f.fetches == 3 {
			b.f.from("worker", "other-1", "answer", `{"for": "someone else"}`, &replyTo{"desk", "not-mine"})
			b.f.from("worker", "ans-1", "answer", `{"ok": true}`, &replyTo{"desk", "q-1"})
		}
	}
	b.f.mu.Unlock()
	if err := request(context.Background(), b.d, b.opts("topic", "ask", "subject", "s", "id", "q-1", "wait", int64(60))); err != nil {
		t.Fatal(err)
	}
	got := b.lines()
	reply, _ := got[0]["reply"].(map[string]any)
	if len(got) != 1 || got[0]["status"] != "replied" || got[0]["id"] != "q-1" || reply["id"] != "ans-1" || reply["publisher"] != "worker" || reply["payload"].(map[string]any)["ok"] != true {
		t.Fatalf("출력: %v", got)
	}
	// 받은 답만 확인하고 다른 메시지는 남긴다.
	if q := b.f.queue["desk"]; len(q) != 1 || q[0].ID != "other-1" {
		t.Fatalf("남은 배달: %+v", q)
	}
}

func TestRequestTimesOutThenReplyIsFetchedLater(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "ask", "answer")
	start := b.clk.Now()
	if err := request(context.Background(), b.d, b.opts("topic", "ask", "subject", "s", "id", "q-2", "wait", int64(5))); err != nil {
		t.Fatal(err)
	}
	got := b.lines()
	if len(got) != 1 || got[0]["status"] != "accepted" || got[0]["id"] != "q-2" || got[0]["reply"] != nil {
		t.Fatalf("출력: %v", got)
	}
	if waited := b.clk.Now().Sub(start); waited < 5*time.Second || waited > 7*time.Second {
		t.Fatalf("기다린 시간: %v", waited)
	}
	if err := request(context.Background(), b.d, b.opts("topic", "ask", "subject", "s", "wait", int64(601))); err == nil {
		t.Fatal("상한을 넘는 기다림을 받았다")
	}
	b.out.Reset()
	b.f.mu.Lock()
	b.f.from("worker", "n-1", "answer", `{"unrelated": 1}`, nil)
	b.f.from("worker", "ans-2", "answer", `{"late": true}`, &replyTo{"desk", "q-2"})
	b.f.mu.Unlock()
	if err := receive(context.Background(), b.d, b.opts("request-id", "q-2", "wait", int64(0))); err != nil {
		t.Fatal(err)
	}
	got = b.lines()
	if len(got) != 1 || got[0]["id"] != "ans-2" || got[0]["reply_to"].(map[string]any)["id"] != "q-2" {
		t.Fatalf("출력: %v", got)
	}
	if q := b.f.queue["desk"]; len(q) != 1 || q[0].ID != "n-1" {
		t.Fatalf("남은 배달: %+v", q)
	}
}

func TestReceiveDrainsInOrderAndAcks(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "", "news")
	if err := receive(context.Background(), b.d, b.opts("wait", int64(0))); err != nil || b.out.Len() != 0 {
		t.Fatalf("쌓인 것이 없는데: %v %q", err, b.out.String())
	}
	b.f.mu.Lock()
	for i := 0; i < 120; i++ {
		b.f.from("worker", "n-"+strconv.Itoa(i), "news", `{"i": `+strconv.Itoa(i)+`}`, nil)
	}
	b.f.mu.Unlock()
	if err := receive(context.Background(), b.d, b.opts("wait", int64(0))); err != nil {
		t.Fatal(err)
	}
	got := b.lines()
	if len(got) != 120 {
		t.Fatalf("받은 수: %d", len(got))
	}
	for i, m := range got {
		if m["id"] != "n-"+strconv.Itoa(i) || m["topic"] != "news" || m["publisher"] != "worker" {
			t.Fatalf("%d번째: %v", i, m)
		}
	}
	if len(b.f.queue["desk"]) != 0 {
		t.Fatal("확인하지 않은 배달이 남았다")
	}
	// 글 출력
	b.out.Reset()
	b.f.mu.Lock()
	b.f.from("worker", "t-1", "news", `{"a": 1}`, &replyTo{"desk", "q"})
	b.f.mu.Unlock()
	o := b.opts("wait", int64(0))
	o["json"] = false
	if err := receive(context.Background(), b.d, o); err != nil {
		t.Fatal(err)
	}
	if out := b.out.String(); !strings.Contains(out, "news") || !strings.Contains(out, "worker / t-1") || !strings.Contains(out, `{"a":1}`) || !strings.Contains(out, "desk / q") {
		t.Fatalf("출력: %q", out)
	}
}

func TestReceiveWaitsForFirstMessage(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "", "news")
	b.f.mu.Lock()
	b.f.onFetch = func(string) {
		if b.f.fetches == 4 {
			b.f.from("worker", "late", "news", `{}`, nil)
		}
	}
	b.f.mu.Unlock()
	if err := receive(context.Background(), b.d, b.opts("wait", int64(30))); err != nil {
		t.Fatal(err)
	}
	if got := b.lines(); len(got) != 1 || got[0]["id"] != "late" {
		t.Fatalf("출력: %v", got)
	}
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestReceiveDoesNotAckWhatItCouldNotPrint(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "", "news")
	b.f.mu.Lock()
	b.f.from("worker", "n-1", "news", `{}`, nil)
	b.f.mu.Unlock()
	b.d.out = failing{}
	if err := receive(context.Background(), b.d, b.opts("wait", int64(0))); err == nil {
		t.Fatal("출력 실패를 넘겼다")
	}
	if len(b.f.queue["desk"]) != 1 {
		t.Fatal("내지 못한 메시지를 확인했다")
	}
}

func TestKeyFileOpenToOthersIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("윈도우는 사용자 프로필 폴더의 권한을 따른다")
	}
	b := newBench(t)
	b.login("", "desk", "note", "")
	sent := len(b.f.bodies)
	if err := os.Chmod(storePath(b.d.home), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s")); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("열린 키 파일을 썼다: %v", err)
	}
	if len(b.f.bodies) != sent {
		t.Fatal("통문에 요청했다")
	}
}

func TestBrokenKeyFileErrorHidesContent(t *testing.T) {
	b := newBench(t)
	os.MkdirAll(filepath.Dir(storePath(b.d.home)), 0o700)
	os.WriteFile(storePath(b.d.home), []byte(`{"profiles": {"default": {"key": "tmk1_SECRETSECRET", `), 0o600)
	err := whoami(context.Background(), b.d, b.opts())
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("오류: %v", err)
	}
}

func TestKeyDoesNotFollowRedirect(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	var leaked bool
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = leaked || r.Header.Get("Authorization") != ""
	}))
	defer elsewhere.Close()
	mover := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer mover.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: mover.Certificate().Raw}), 0o600)
	c, _ := loadCredentials(b.d.home)
	p := c.Profiles["default"]
	p.Server, p.CAFile = mover.URL, ca
	c.Profiles["default"] = p
	saveCredentials(b.d.home, c)
	if err := whoami(context.Background(), b.d, b.opts()); err == nil {
		t.Fatal("옮겨 가라는 응답을 성공으로 봤다")
	}
	if leaked {
		t.Fatal("키가 다른 주소로 따라갔다")
	}
}

func TestCancelStopsWaiting(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "", "news")
	ctx, cancel := context.WithCancel(context.Background())
	b.f.mu.Lock()
	b.f.onFetch = func(string) { cancel() }
	b.f.mu.Unlock()
	if err := receive(ctx, b.d, b.opts("wait", int64(600))); err == nil {
		t.Fatal("취소했는데 계속 기다렸다")
	}
}
