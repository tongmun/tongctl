package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 합성 비밀은 완성된 꼴로 적지 않고 실행할 때 잇는다.
func sampleToken() string { return "ghp" + "_" + strings.Repeat("a1B2", 9) }
func sampleKey() string   { return keyPrefix + strings.Repeat("Zx9-", 10) + "Qw8" }
func sampleWord() string  { return "hunter" + "2hunter" }
func samplePEM() string {
	return "-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("MIIEabcd", 8) + "\n-----END " + "PRIVATE KEY-----\n"
}

// escaped는 글자마다 \u 이스케이프로 적은 JSON 글이다.
func escaped(s string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	return b.String()
}

func text2json(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

type leak struct {
	label string
	opts  []any
	place string // 오류에 있어야 하는 자리
}

func leaks() []leak {
	body := func(v string) []any { return []any{"payload", v} }
	return []leak{
		{"값", body(text2json(map[string]any{"note": "키는 " + sampleToken() + " 입니다"})), "payload.note"},
		{"중첩", body(text2json(map[string]any{"a": []any{1, map[string]any{"b": sampleToken()}}})), "payload.a[1].b"},
		{"통문 키", body(text2json(map[string]any{"note": sampleKey()})), "payload.note"},
		{"가린 값", body(`{"note":"` + escaped(sampleToken()) + `"}`), "payload.note"},
		{"가린 통문 키", body(`{"note":"` + escaped(sampleKey()) + `"}`), "payload.note"},
		{"이름과 값", body(text2json(map[string]any{"db": map[string]any{"password": sampleWord()}})), "payload.db.password"},
		{"가린 이름과 값", body(`{"p\u0061ssword":"` + escaped(sampleWord()) + `"}`), "payload.password"},
		{"이름 아래 배열", body(text2json(map[string]any{"password": []string{sampleWord()}})), "payload.password[0]"},
		{"줄바꿈으로 끝난 값", body(text2json(map[string]any{"password": sampleWord() + "\n"})), "payload.password"},
		{"같은 이름 두 번", body(`{"a":"` + sampleToken() + `","a":"x"}`), "payload.a"},
		{"이름이 비밀", body(text2json(map[string]any{"m": map[string]any{sampleToken(): 1}})), "payload.m." + hidden},
		{"가린 이름이 비밀", body(`{"` + escaped(sampleKey()) + `":{"x":"` + sampleToken() + `"}}`), "payload." + hidden + ".x"},
		{"여러 줄 글", body(text2json(map[string]any{"file": "A=1\nDB_PASSWORD=" + sampleWord() + "\n"})), "payload.file"},
		{"개인 키", body(text2json(map[string]any{"pem": samplePEM()})), "payload.pem"},
		{"줄마다 나눈 개인 키", body(text2json(map[string]any{"pem": strings.Split(samplePEM(), "\n")})), "payload.pem[0]"},
		{"대상", []any{"subject", "repo " + sampleToken()}, "subject"},
		{"식별자", []any{"id", sampleKey()}, "id"},
		{"주제", []any{"topic", sampleToken()}, "topic"},
		{"답할 발행자", []any{"reply-publisher", sampleToken(), "reply-id", "x"}, "reply_to.publisher"},
		{"수신자", []any{"recipient", sampleToken()}, "recipient"},
		{"답할 식별자", []any{"reply-publisher", "p", "reply-id", sampleToken()}, "reply_to.id"},
	}
}

func noSecret(t *testing.T, label, s string) {
	t.Helper()
	for _, v := range []string{sampleToken(), sampleKey(), sampleWord(), strings.Repeat("MIIEabcd", 2), escaped(sampleToken()), escaped(sampleKey())} {
		if strings.Contains(s, v) || strings.Contains(s, v[len(v)/2:]) {
			t.Fatal(label, "비밀이 나왔다")
		}
	}
}

// files는 폴더 안의 파일 이름과 내용을 모두 잇는다.
func files(t *testing.T, dir string) string {
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		b.WriteString(p + "\n" + string(data) + "\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// countDials는 연결을 맺는 것부터 세는 서버다. 받은 연결은 바로 끊는다.
func countDials(t *testing.T) (string, *atomic.Int32) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	dialed := new(atomic.Int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dialed.Add(1)
			c.Close()
		}
	}()
	return "https://" + ln.Addr().String(), dialed
}

func TestLoginSecretNeverReachesNetwork(t *testing.T) {
	b := newBench(t)
	server, dialed := countDials(t)
	for place, change := range map[string][]any{
		"name":         {"name", sampleToken()},
		"publish[1]":   {"publish", "note," + sampleKey()},
		"subscribe[0]": {"subscribe", sampleToken()},
	} {
		base := []any{"server", server, "ca", "", "name", "desk", "publish", "note", "subscribe", "", "wait", int64(5)}
		for _, asJSON := range []bool{true, false} {
			err := login(context.Background(), b.d, b.opts(append(append(base[:len(base):len(base)], change...), "json", asJSON)...))
			if err == nil || !strings.Contains(err.Error(), "\n  "+place+": ") {
				t.Fatal(place, "막지 않았거나 자리가 없다")
			}
			noSecret(t, place, err.Error())
		}
	}
	if dialed.Load() != 0 || b.out.Len() != 0 || files(t, b.d.home) != "" {
		t.Fatalf("연결 %d번, 출력 %d바이트, 또는 파일이 남았다", dialed.Load(), b.out.Len())
	}
	if login(context.Background(), b.d, b.opts("server", server, "ca", "", "name", "desk", "publish", "note", "subscribe", "", "wait", int64(5))) == nil || dialed.Load() == 0 {
		t.Fatal("정상 이름인데 연결하지 않았다")
	}
}

func TestSecretNeverReachesNetwork(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	server, dialed := countDials(t)
	c, _ := loadCredentials(b.d.home)
	p := c.Profiles["default"]
	p.Server = server
	c.Profiles["default"] = p
	if err := saveCredentials(b.d.home, c); err != nil {
		t.Fatal(err)
	}
	before := files(t, b.d.home)
	for _, l := range leaks() {
		for name, do := range map[string]func(context.Context, desk, options) error{"publish": publish, "request": request} {
			o := b.opts(append([]any{"topic", "note", "subject", "s", "wait", int64(5)}, l.opts...)...)
			// 같은 내용을 다시 보내도 똑같이 막는다.
			for range 2 {
				err := do(context.Background(), b.d, o)
				if err == nil || !strings.Contains(err.Error(), "비밀로 보이는 값") {
					t.Fatal(name, l.label, "막지 않았다", err)
				}
				noSecret(t, l.label, err.Error())
				if !strings.Contains(err.Error(), "\n  "+l.place+": ") {
					t.Fatalf("%s: 자리 %q가 없다: %v", l.label, l.place, err)
				}
			}
		}
	}
	if dialed.Load() != 0 {
		t.Fatalf("연결 %d번", dialed.Load())
	}
	if b.out.Len() != 0 {
		t.Fatal("출력했다")
	}
	if files(t, b.d.home) != before {
		t.Fatal("거절하고 파일을 남기거나 바꿨다")
	}
	// 시험의 연결 세기가 맞는지 본다.
	if publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s")) == nil || dialed.Load() == 0 {
		t.Fatal("정상 내용인데 연결하지 않았다")
	}
}

func TestSecretInPayloadFileAndOwnKey(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	sent := len(b.f.bodies)
	file := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(file, []byte("{\n \"k\": \""+sampleToken()+"\"\n}\n"), 0o600)
	b.d.in = strings.NewReader(text2json(map[string]string{"k": b.key("default")}))
	for _, from := range []string{file, "-"} {
		err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "s", "payload-file", from))
		if err == nil || strings.Contains(err.Error(), b.key("default")) {
			t.Fatal("막지 않았거나 키를 냈다")
		}
		noSecret(t, from, err.Error())
	}
	if len(b.f.bodies) != sent {
		t.Fatal("통문에 보냈다")
	}
}

func TestOrdinaryBodiesPass(t *testing.T) {
	b := newBench(t)
	b.login("", "desk", "note", "")
	sha := strings.Repeat("0123abcd", 5)
	for i, v := range []any{
		map[string]any{},
		map[string]any{"commit": sha, "digest": "sha256:" + strings.Repeat("ab12", 16), "id": "tc-" + strings.Repeat("0f", 16)},
		map[string]any{"text": "비밀번호를 바꾸세요. password: 는 비워 둡니다", "password": "", "token": nil, "secret": true},
		map[string]any{"password": "${DB_PASSWORD}", "token": "<TOKEN>", "api_key": "$API_KEY"},
		map[string]any{"doc": "TOKEN=<YOUR_TOKEN>\nDB_PASSWORD=<PASSWORD>\n", "url": "https://user:<PASSWORD>@example.org"},
		json.RawMessage(`{"password":"` + escaped("비밀번호를 입력하세요") + `","token":"` + escaped("여기에토큰을넣으세요") + `"}`),
		map[string]any{"token": 12345678, "tokens_used": 98765},
		map[string]any{"url": "https://example.org/a?b=1&c=<2>", "mail": "me@example.org"},
		map[string]any{"help": "키는 " + keyPrefix + "로 시작한다. " + keyPrefix + "… 꼴이다"},
		map[string]any{"doc": "-----BEGIN " + "PRIVATE KEY----- 로 시작하는 파일은 넣지 않는다", "commit": sha},
		map[string]any{"code": "token := os.Getenv(\"TOKEN\")\nif password == \"\" {\n\treturn\n}"},
		map[string]any{"한글 이름": []any{"값", []any{}, map[string]any{"a": []any{[]any{"b"}}}}},
	} {
		if err := publish(context.Background(), b.d, b.opts("topic", "note", "subject", "repo-17", "id", fmt.Sprint("n-", i), "payload", text2json(v))); err != nil {
			t.Fatal(i, err)
		}
		if got := string(b.f.messages[replyTo{"desk", fmt.Sprint("n-", i)}].Payload); got != text2json(v) { // 검사는 보내는 글을 바꾸지 않는다
			t.Fatalf("%d: 보낸 내용이 다르다: %s", i, got)
		}
	}
}

func TestGuardRefusesUnfinishedScan(t *testing.T) {
	err := guard(func() ([]hit, error) { return nil, errors.New(sampleToken()) })
	if err == nil || !strings.Contains(err.Error(), "끝까지") {
		t.Fatal("못 마친 검사를 통과시켰다")
	}
	noSecret(t, "못 마침", err.Error())
	for _, broken := range []string{``, `{`, `{"a":`, `{"a":1`, `[1,`, `{"a" 1}`} {
		if _, err := scanJSON([]byte(broken)); err == nil {
			t.Fatalf("깨진 본문을 다 봤다고 했다: %q", broken)
		}
	}
}

func TestManyHitsAreCapped(t *testing.T) {
	list := make([]string, 500)
	for i := range list {
		list[i] = sampleToken()
	}
	err := guard(func() ([]hit, error) { return scanJSON([]byte(text2json(list))) })
	if err == nil || strings.Count(err.Error(), "\n") != hitLimit+1 {
		t.Fatalf("줄 수가 다르다: %d", strings.Count(fmt.Sprint(err), "\n"))
	}
}

func TestLargeBodies(t *testing.T) {
	fill := func(unit string) string { return strings.Repeat(unit, (maxBody-200)/len(unit)) }
	slot := `"password":"` + sampleWord() + `",`
	for label, body := range map[string]string{
		"긴 값":      `{"a":"` + fill("가나다 abc ") + `"}`,
		"긴 이스케이프":  `{"a":"` + fill(`\u0061`) + `"}`,
		"줄 많은 글":   `{"a":"` + fill(`x = 1\n`) + `"}`,
		"작은 글 많음":  `{"a":[` + fill(`"b",`) + `"b"]}`,
		"긴 이름과 배열": `{"` + strings.Repeat("k", maxBody/2) + `":[` + strings.Repeat(`"b",`, maxBody/10) + `"b"]}`,
		"깊은 중첩":    `{"a":` + strings.Repeat("[", 9000) + strings.Repeat("]", 9000) + `}`,
		"비밀 많음":    `{` + fill(slot) + `"z":0}`,
		"토큰 줄 많음":  `{"a":"` + fill(sampleToken()+`\n`) + `"}`,
	} {
		runtime.GC()
		var a, z runtime.MemStats
		runtime.ReadMemStats(&a)
		start := time.Now()
		hits, err := scanJSON([]byte(body))
		took := time.Since(start)
		runtime.ReadMemStats(&z)
		t.Logf("%s: %d바이트, %v, 할당 %d MiB, 걸림 %d", label, len(body), took.Round(time.Millisecond), (z.TotalAlloc-a.TotalAlloc)>>20, len(hits))
		if err != nil || (len(hits) > 0) != strings.Contains(label, "많음") && label != "작은 글 많음" {
			t.Fatal(label, len(hits), err)
		}
		if took > 20*time.Second {
			t.Fatal(label, "너무 오래 걸린다", took)
		}
	}
}
