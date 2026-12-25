package desk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

// depot은 가짜 통문에 파일 작업을 더한다. 내용은 통문이 직접 받고 준다.
type depot struct {
	*bench
	objects map[string][]byte // 참조 → 끝맺은 내용
	parts   map[string][]byte // 참조 → 받은 데까지의 내용
	sums    map[string]string
	owners  map[string]string // 참조 → 묶인 메시지 id
	calls   []string
	onStore func(w http.ResponseWriter, r *http.Request) bool // 참이면 답을 대신했다
	alter   func(map[string]any)                              // 내려받기 답을 바꾼다
	onStart func(w http.ResponseWriter) bool                  // 참이면 올리기 청의 답을 대신했다
	lose    func() bool                                       // 참이면 조각을 받고 답을 잃는다
	gone    bool
}

func newDepot(t *testing.T) *depot {
	d := &depot{bench: newBench(t), objects: map[string][]byte{}, parts: map[string][]byte{}, sums: map[string]string{}, owners: map[string]string{}}
	d.f.srv.Config.Handler = http.HandlerFunc(d.serve)
	d.login("a", "sender", "note", "answer")
	d.login("b", "taker", "answer", "note")
	return d
}

func (d *depot) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/v1/files") {
		d.f.ServeHTTP(w, r)
		return
	}
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	d.calls = append(d.calls, r.Method+" "+r.URL.Path)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+keyPrefix) {
		d.t.Error("키 없이 파일을 주고받았다")
	}
	if r.URL.Path == "/v1/files/content" {
		d.content(w, r)
		return
	}
	var in map[string]any
	json.NewDecoder(r.Body).Decode(&in)
	switch strings.TrimPrefix(r.URL.Path, "/v1/files") {
	case "":
		if d.onStart != nil && d.onStart(w) {
			return
		}
		key := sha256.Sum256([]byte(in["message_id"].(string) + in["sha256"].(string)))
		ref := "tmf1_" + base64.RawURLEncoding.EncodeToString(key[:])
		d.sums[ref], d.owners[ref] = in["sha256"].(string), in["message_id"].(string)
		d.f.answer(w, map[string]any{"file": ref, "status": "uploading", "offset": len(d.parts[ref])})
	case "/complete":
		ref := in["file"].(string)
		if sum := sha256.Sum256(d.parts[ref]); hex.EncodeToString(sum[:]) != d.sums[ref] {
			delete(d.parts, ref)
			d.f.refuse(w, 409, "file_not_ready")
			return
		}
		d.objects[ref] = d.parts[ref]
		d.f.answer(w, map[string]any{"file": ref, "status": "ready"})
	case "/download":
		ref := in["file"].(string)
		if d.gone || d.owners[ref] != in["id"] {
			d.f.refuse(w, 404, "file_not_found")
			return
		}
		out := map[string]any{"size": len(d.objects[ref]), "sha256": d.sums[ref]}
		if d.alter != nil {
			d.alter(out)
		}
		d.f.answer(w, out)
	}
}

// content는 조각을 받거나 내용을 준다.
func (d *depot) content(w http.ResponseWriter, r *http.Request) {
	if d.onStore != nil && d.onStore(w, r) {
		return
	}
	if r.Method == "POST" {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if d.owners[in["file"]] != in["id"] {
			d.f.refuse(w, 404, "file_not_found")
			return
		}
		w.Write(d.objects[in["file"]])
		return
	}
	data, _ := io.ReadAll(r.Body)
	ref := r.URL.Query().Get("file")
	if len(data) == 0 || len(data) > filePart || r.ContentLength != int64(len(data)) || r.Header.Get("Content-Type") != "application/octet-stream" {
		d.t.Error("조각의 크기, 길이 머리말, 형식이 다르다")
	}
	if r.URL.Query().Get("offset") != strconv.Itoa(len(d.parts[ref])) {
		d.f.refuse(w, 409, "file_not_ready")
		return
	}
	d.parts[ref] = append(d.parts[ref], data...)
	if d.lose != nil && d.lose() {
		panic(http.ErrAbortHandler)
	}
	d.f.answer(w, map[string]any{"file": ref, "offset": len(d.parts[ref])})
}

func (d *depot) write(name string, data []byte) string {
	d.t.Helper()
	path := filepath.Join(d.t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		d.t.Fatal(err)
	}
	return path
}

func (d *depot) send(path string, kv ...any) error {
	d.out.Reset()
	return publish(context.Background(), d.d, d.opts(append([]any{"profile", "a", "topic", "note", "subject", "s", "file", path}, kv...)...))
}

func (d *depot) take(dir string) error {
	d.out.Reset()
	return receive(context.Background(), d.d, d.opts("profile", "b", "file-dir", dir))
}

// left는 폴더에 남은 파일의 이름이다.
func left(t *testing.T, dir string) (names []string) {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range list {
		names = append(names, f.Name())
	}
	return names
}

func quiet(t *testing.T, err error, more string) {
	t.Helper()
	if err == nil {
		t.Fatal("성공했다")
	}
	if strings.Contains(err.Error()+more, keyPrefix) {
		t.Fatal("키가 나왔다")
	}
}

func TestFileRoundTrip(t *testing.T) {
	d := newDepot(t)
	data := bytes.Repeat([]byte("한 줄\n"), 200000)
	if err := d.send(d.write("비밀 아닌 이름.txt", data), "payload", `{ "n":18446744073709551616 }`, "id", "m1"); err != nil {
		t.Fatal(err)
	}
	for _, body := range d.f.bodies {
		if strings.Contains(body, "이름.txt") || strings.Contains(body, os.TempDir()) || len(body) > 4096 {
			t.Fatal("통문에 파일 이름, 경로, 내용을 메시지로 보냈다")
		}
	}
	if err := d.take(""); err == nil || len(d.f.queue["taker"]) != 1 || d.out.Len() != 0 {
		t.Fatal("폴더 없이 확인했거나 내보냈다", err)
	}
	dir := t.TempDir()
	if err := d.take(dir); err != nil {
		t.Fatal(err)
	}
	got := d.lines()[0]
	path, _ := got["file_path"].(string)
	saved, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(saved, data) || filepath.Dir(path) != dir || len(d.f.queue["taker"]) != 0 {
		t.Fatal("받은 파일이 다르거나 확인하지 않았다", err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 || len(left(t, dir)) != 1 {
		t.Fatal("권한이나 남은 파일이 다르다")
	}
	if !strings.Contains(d.out.String(), `"n":18446744073709551616`) {
		t.Fatal(d.out.String())
	}
}

func TestFileIsScannedBeforeAnyRequest(t *testing.T) {
	d := newDepot(t)
	before := len(d.f.bodies)
	for name, tt := range map[string]struct {
		path string
		more []any
	}{
		"내용":      {d.write("a.txt", []byte("첫 줄\n"+sampleToken()+"\n")), nil},
		"큰 파일의 끝": {d.write("b.bin", append(bytes.Repeat([]byte("x\n"), 3<<20), sampleToken()...)), nil},
		"파일 이름":   {d.write(sampleToken()+".txt", []byte("x")), nil},
		"메시지":     {d.write("c.txt", []byte("x")), []any{"payload", `{"note":"` + sampleToken() + `"}`}},
		"겹친 이름":   {d.write("d.txt", []byte("x")), []any{"payload", `{"file":1}`}},
		"빈 파일":    {d.write("e.txt", nil), nil},
		"폴더":      {t.TempDir(), nil},
		"없는 파일":   {filepath.Join(t.TempDir(), "none"), nil},
	} {
		err := d.send(tt.path, tt.more...)
		quiet(t, err, d.out.String())
		noSecret(t, name, err.Error()+d.out.String())
	}
	if len(d.calls) != 0 || len(d.f.bodies) != before {
		t.Fatal("검사에 걸린 것을 보냈다")
	}
}

// 올리다 끊기면 받은 데부터 잇고, 나아가지 않으면 멈춘다.
func TestFileUploadResumes(t *testing.T) {
	d := newDepot(t)
	data := bytes.Repeat([]byte("0123456789abcdef"), 5*filePart/16)
	data = append(data, "끝"...)
	path := d.write("a.bin", data)
	puts, cuts := 0, map[int]bool{2: true, 4: true}
	d.onStore = func(w http.ResponseWriter, r *http.Request) bool { puts++; return false }
	d.lose = func() bool { return cuts[puts] }
	if err := d.send(path, "id", "m1"); err != nil {
		t.Fatal(err)
	}
	if puts != 6 {
		t.Fatal("받은 조각을 다시 보냈다", puts)
	}
	for _, got := range d.objects {
		if !bytes.Equal(got, data) {
			t.Fatal("내용이 다르다")
		}
	}
	for status, want := range map[int]int{503: 2, 403: 1} {
		puts = 0
		d.onStore = func(w http.ResponseWriter, r *http.Request) bool {
			puts++
			d.f.refuse(w, status, "unavailable")
			return true
		}
		err := d.send(path, "id", "s"+strconv.Itoa(status))
		quiet(t, err, "")
		if puts != want || len(d.f.messages) != 1 {
			t.Fatal(status, puts, "올리지 못했는데 발행했거나 다시 한 수가 다르다")
		}
	}
	// 통문이 정한 크기를 넘으면 조각을 보내지 않고 사유를 알린다.
	d.onStart = func(w http.ResponseWriter) bool { d.f.refuse(w, 413, "file_too_large"); return true }
	puts = 0
	err := d.send(path, "id", "big")
	quiet(t, err, "")
	if puts != 0 || !strings.Contains(err.Error(), "허락된 크기") || len(d.f.messages) != 1 {
		t.Fatal(err, puts)
	}
	// 옮겨 가라는 응답은 따라가지 않는다.
	d.onStart = nil
	d.onStore = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Location", "/v1/elsewhere")
		w.WriteHeader(307)
		return true
	}
	quiet(t, d.send(path, "id", "m3"), "")
}

// 검사한 뒤 바뀐 파일은 통문이 끝맺지 않고, 발행하지 않는다.
func TestFileChangedAfterScan(t *testing.T) {
	d := newDepot(t)
	path := d.write("a.txt", []byte("검사한 내용"))
	d.onStore = func(http.ResponseWriter, *http.Request) bool {
		t.Error("검사 뒤 바뀐 파일을 보냈다")
		return true
	}
	d.onStart = func(http.ResponseWriter) bool { os.WriteFile(path, []byte("바뀐내용..."), 0o600); return false }
	quiet(t, d.send(path, "id", "m1"), "")
	if len(d.f.messages) != 0 || len(d.objects) != 0 {
		t.Fatal("바뀐 파일로 발행했다")
	}
}

// 크기의 경계다. 빈 자리로 된 파일이라 디스크를 쓰지 않는다.
func TestFileSizeLimit(t *testing.T) {
	d := newDepot(t)
	path := d.write("a.bin", nil)
	if err := os.Truncate(path, maxFile+1); err != nil {
		t.Fatal(err)
	}
	if err := d.send(path); err != errFileSize || len(d.calls) != 0 {
		t.Fatal("1 GiB를 넘는 파일을 막지 않았다", err)
	}
	size, _, _, err := inspect(io.LimitReader(zeros{}, maxFile+5), "a.bin")
	if err != errFileSize || size != maxFile+1 {
		t.Fatal("읽는 중에 커진 파일을 막지 않았다", size, err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// 끝까지 읽지 못한 파일은 걸린 곳이 없어도 보내지 않는다.
func TestUnfinishedFileScanIsRefused(t *testing.T) {
	_, _, _, err := inspect(io.MultiReader(strings.NewReader("앞\n"), iotest.ErrReader(errors.New("장애"))), "a.txt")
	if err == nil || !strings.Contains(err.Error(), "끝까지") {
		t.Fatal(err)
	}
}

func TestFileDownloadFailures(t *testing.T) {
	d := newDepot(t)
	if err := d.send(d.write("a.txt", []byte("원래 내용")), "id", "m1"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	still := func(what string) {
		t.Helper()
		err := d.take(dir)
		quiet(t, err, d.out.String())
		if len(d.f.queue["taker"]) != 1 || len(left(t, dir)) != 0 || d.out.Len() != 0 {
			t.Fatal(what, "확인했거나 파일을 남겼다")
		}
	}
	for ref, was := range d.objects {
		d.objects[ref] = []byte("바뀐 내용")
		still("바꿔치기")
		d.objects[ref] = append(bytes.Clone(was), "더"...)
		d.alter = func(m map[string]any) { m["size"] = len(was) }
		still("더 긺")
		d.objects[ref] = was[:3]
		still("짧음")
		d.objects[ref] = was
		d.alter = func(m map[string]any) { m["size"] = maxFile + 1 }
		still("상한을 넘는 크기")
		d.alter = nil
	}
	d.onStore = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Length", "13")
		w.Write([]byte("원래"))
		panic(http.ErrAbortHandler)
	}
	still("끊김")
	for status, code := range map[int]string{404: "file_not_found", 503: "unavailable"} {
		d.onStore = func(w http.ResponseWriter, r *http.Request) bool { d.f.refuse(w, status, code); return true }
		still(code)
	}
	d.onStore = nil
	// 통문이 없다고 한 파일은 메시지만 넘기고 실패로 끝낸다. 다음 메시지를 막지 않는다.
	d.gone = true
	if err := d.send("", "id", "m2"); err != nil {
		t.Fatal(err)
	}
	err := d.take(dir)
	quiet(t, err, "")
	if got := d.lines(); len(got) != 2 || got[0]["file_error"] != "file_not_found" || got[1]["id"] != "m2" || len(d.f.queue["taker"]) != 0 {
		t.Fatal(got)
	}
}

func TestReplyWithFile(t *testing.T) {
	d := newDepot(t)
	d.f.onFetch = func(name string) {
		if name != "sender" || len(d.f.queue["sender"]) > 0 {
			return
		}
		ref := "tmf1_" + strings.Repeat("a", 43)
		data := []byte("답 파일")
		sum := sha256.Sum256(data)
		d.objects[ref], d.sums[ref], d.owners[ref] = data, hex.EncodeToString(sum[:]), "ans"
		d.f.from("taker", "ans", "answer", `{"file":"`+ref+`"}`, &replyTo{"sender", "q"})
	}
	ask := func(dir string) error {
		d.out.Reset()
		return request(context.Background(), d.d, d.opts("profile", "a", "topic", "note", "subject", "s", "id", "q", "occurred-at", "2026-12-25T00:00:00Z", "wait", int64(5), "file-dir", dir))
	}
	if err := ask(""); err == nil || len(d.f.queue["sender"]) != 1 {
		t.Fatal("폴더 없이 답을 확인했다", err)
	}
	if err := ask(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("없는 폴더를 받았다")
	}
	if err := ask(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	reply := d.lines()[0]["reply"].(map[string]any)
	if data, _ := os.ReadFile(reply["file_path"].(string)); string(data) != "답 파일" {
		t.Fatal(reply)
	}
}
