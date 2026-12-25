// Package desk는 책상에서 통문을 쓰는 명령 tongctl의 일을 한다.
// 로그인, 파일, whoami는 https 문으로, 발행과 받아 가기와 수신 확인은 wss 문으로 한다.
// 키는 키 파일에서만 읽고 쓴다. 인자, 출력, 오류 문구에 키 값을 내지 않는다.
package desk

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

// 키의 고정 접두어. 비밀 감지기가 이 접두어로 통문 키를 알아본다.
const keyPrefix = "tmk1_"

const (
	maxLoginWait = 900
	maxReplyWait = 600
	maxNameLen   = 256
)

// desk는 명령이 닿는 바깥이다. 시험에서 바꿔 끼운다.
type desk struct {
	home  string
	in    io.Reader
	out   io.Writer
	now   func() time.Time
	pause func(context.Context, time.Duration) error
}

func realDesk() (desk, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return desk{}, errors.New("사용자 홈 폴더를 찾지 못했습니다")
	}
	return desk{home: home, in: os.Stdin, out: os.Stdout, now: time.Now, pause: sleep}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type options map[string]any

func (o options) str(name string) string {
	s, _ := o[name].(string)
	return s
}

func (o options) flag(name string) bool {
	b, _ := o[name].(bool)
	return b
}

func (o options) num(name string) int {
	switch v := o[name].(type) {
	case int64:
		return int(v)
	case int:
		return v
	case float64:
		return int(v)
	}
	return 0
}

func run(c tm.Context, b tm.Backing, do func(context.Context, desk, options) error) error {
	req, err := tm.Arg[map[string]any](c, b, "request")
	if err != nil {
		return err
	}
	d, err := realDesk()
	if err != nil {
		return err
	}
	return do(tm.GoContext(c), d, options(req))
}

// Init은 설치 계획을 검토하고 승인 뒤에만 필수 구성을 만든다.
func Init(c tm.Context, b tm.Backing) error { return run(c, b, initialize) }

// Mode는 현재 운영 모드를 조회하거나 전환한다.
func Mode(c tm.Context, b tm.Backing) error { return run(c, b, changeMode) }

// Login은 키를 만들어 해시만 통문에 보내고, 사람이 브라우저에서 허락하면 키 파일에 저장한다.
func Login(c tm.Context, b tm.Backing) error { return run(c, b, login) }

// Publish는 메시지 하나를 발행한다.
func Publish(c tm.Context, b tm.Backing) error { return run(c, b, publish) }

// Request는 발행하고 그 메시지에 대한 답을 기다린다.
func Request(c tm.Context, b tm.Backing) error { return run(c, b, request) }

// Receive는 쌓인 메시지를 받아 가고 수신을 확인한다.
func Receive(c tm.Context, b tm.Backing) error { return run(c, b, receive) }

// Commands는 토문이 선언한 읽기 명령을 조회한다.
func Commands(c tm.Context, b tm.Backing) error { return run(c, b, commands) }

// Whoami는 지금 쓰는 키가 누구인지 통문에 물어 확인한다.
func Whoami(c tm.Context, b tm.Backing) error { return run(c, b, whoami) }

func name(s string) bool {
	return s != "" && len(s) <= maxNameLen && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\n\r")
}

func topics(raw string) ([]string, error) {
	list := []string{}
	seen := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		return list, nil
	}
	for _, t := range strings.Split(raw, ",") {
		t = strings.TrimSpace(t)
		if !name(t) || seen[t] {
			return nil, errors.New("주제 목록을 확인하세요. 빈 주제나 같은 주제가 두 번 있으면 안 됩니다")
		}
		seen[t] = true
		list = append(list, t)
	}
	return list, nil
}

func emit(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return errors.New("결과를 만들지 못했습니다")
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

func newKey() (key, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", errors.New("난수를 만들지 못했습니다")
	}
	key = keyPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(key))
	return key, hex.EncodeToString(sum[:]), nil
}

func login(ctx context.Context, d desk, o options) error {
	prof, err := pickProfile(o.str("profile"))
	if err != nil {
		return err
	}
	if !name(o.str("name")) {
		return errors.New("--name에 이 키의 이름을 주세요")
	}
	pub, err := topics(o.str("publish"))
	if err != nil {
		return err
	}
	sub, err := topics(o.str("subscribe"))
	if err != nil {
		return err
	}
	wait := o.num("wait")
	if wait < 1 || wait > maxLoginWait {
		return fmt.Errorf("--wait는 1에서 %d 사이여야 합니다", maxLoginWait)
	}
	if o.str("server") == "" {
		return errors.New("--server에 통문의 https 주소를 주세요")
	}
	cl, err := newClient(o.str("server"), o.str("ca"), "")
	if err != nil {
		return err
	}
	// 사람이 허락한 뒤에 저장이 막히지 않게 키 파일을 먼저 읽어 본다.
	if _, err := loadCredentials(d.home); err != nil {
		return err
	}
	key, hash, err := newKey()
	if err != nil {
		return err
	}
	start, err := cl.loginStart(ctx, o.str("name"), pub, sub, hash)
	if err != nil {
		return err
	}
	link, err := url.Parse(start.VerificationURL)
	if err != nil || link.Scheme != "https" || link.Host != cl.base.Host || start.RequestID == "" || start.UserCode == "" || len(start.UserCode) > 32 || strings.ContainsAny(start.UserCode, "\r\n\t") {
		return errors.New("통문의 응답 형식이 맞지 않습니다")
	}
	deadline := d.now().Add(time.Duration(wait) * time.Second)
	if t, err := time.Parse(time.RFC3339, start.ExpiresAt); err == nil && t.Before(deadline) {
		deadline = t
	}
	interval := time.Duration(min(max(start.Interval, 1), 30)) * time.Second
	if o.flag("json") {
		err = emit(d.out, map[string]any{"status": "pending", "verification_url": start.VerificationURL, "user_code": start.UserCode, "expires_at": deadline.UTC().Format(time.RFC3339)})
	} else {
		_, err = fmt.Fprintf(d.out, "브라우저에서 아래 주소를 열어 로그인하고, 확인 코드가 같은지 본 뒤 허락하세요.\n  주소: %s\n  확인 코드: %s\n  키 이름: %s\n허락을 기다립니다…\n", start.VerificationURL, start.UserCode, o.str("name"))
	}
	if err != nil {
		return err
	}
	for {
		st, err := cl.loginPoll(ctx, start.RequestID)
		if err != nil {
			return err
		}
		switch st.Status {
		case "approved":
			if st.Name != o.str("name") {
				return errors.New("통문이 다른 이름으로 허락했습니다. 키를 저장하지 않았습니다")
			}
			creds, err := loadCredentials(d.home)
			if err != nil {
				return err
			}
			creds.Profiles[prof] = profile{Server: cl.base.String(), CAFile: o.str("ca"), Name: st.Name, Key: key}
			if err := saveCredentials(d.home, creds); err != nil {
				return err
			}
			if o.flag("json") {
				return emit(d.out, map[string]any{"status": "approved", "profile": prof, "name": st.Name, "server": cl.base.String(), "file": storePath(d.home)})
			}
			_, err = fmt.Fprintf(d.out, "키를 받았습니다. 프로필 %s에 저장했습니다: %s\n", prof, storePath(d.home))
			return err
		case "denied":
			return errors.New("브라우저에서 거절했습니다. 키를 저장하지 않았습니다")
		case "expired":
			return errors.New("허락을 기다리는 시간이 지났습니다. 키를 저장하지 않았습니다")
		case "pending":
		default:
			return errors.New("통문의 응답 형식이 맞지 않습니다")
		}
		if !d.now().Add(interval).Before(deadline) {
			return errors.New("허락을 기다리는 시간이 지났습니다. 키를 저장하지 않았습니다")
		}
		if err := d.pause(ctx, interval); err != nil {
			return err
		}
	}
}

func connect(d desk, o options) (string, profile, *client, error) {
	prof, p, err := useProfile(d.home, o.str("profile"))
	if err != nil {
		return "", p, nil, err
	}
	cl, err := newClient(p.Server, p.CAFile, p.Key)
	if err != nil {
		return "", p, nil, err
	}
	cl.name = p.Name
	return prof, p, cl, nil
}

// compose는 명령의 선택 사항에서 발행할 메시지를 만든다. 답은 kind와 상관없이 보고다.
func compose(d desk, o options, kind string) (message, error) {
	m := message{Kind: kind, ID: o.str("id"), Topic: o.str("topic"), Subject: o.str("subject"), OccurredAt: d.now().Format(time.RFC3339)}
	if !name(m.Topic) {
		return m, errors.New("--topic에 주제를 주세요")
	}
	if !name(m.Subject) {
		return m, errors.New("--subject에 사건의 대상을 주세요")
	}
	if at := o.str("occurred-at"); at != "" {
		if _, err := time.Parse(time.RFC3339, at); err != nil {
			return m, errors.New("--occurred-at은 시간대가 있는 RFC 3339 시각이어야 합니다. 예: 2026-12-24T09:10:00+09:00")
		}
		m.OccurredAt = at
	}
	if m.ID == "" {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return m, errors.New("난수를 만들지 못했습니다")
		}
		m.ID = "tc-" + hex.EncodeToString(raw)
	} else if !name(m.ID) {
		return m, errors.New("--id를 확인하세요")
	}
	payload := []byte(o.str("payload"))
	if file := o.str("payload-file"); file != "" {
		if len(payload) > 0 {
			return m, errors.New("--payload와 --payload-file 가운데 하나만 주세요")
		}
		var err error
		if file == "-" {
			payload, err = io.ReadAll(io.LimitReader(d.in, maxBody+1))
		} else {
			var f *os.File
			if f, err = os.Open(file); err == nil {
				payload, err = io.ReadAll(io.LimitReader(f, maxBody+1))
				f.Close()
			}
		}
		if err != nil {
			return m, errors.New("업무 자료 파일을 읽지 못했습니다")
		}
	}
	if len(payload) > maxBody {
		return m, errors.New("내용이 1 MiB를 넘어 보내지 않았습니다")
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	if payload[0] != '{' || !json.Valid(payload) {
		return m, errors.New("업무 자료는 JSON 객체여야 합니다")
	}
	m.Payload = payload
	rp, ri := o.str("reply-publisher"), o.str("reply-id")
	if (rp == "") != (ri == "") {
		return m, errors.New("--reply-publisher와 --reply-id는 함께 주세요")
	}
	if rp != "" {
		if !name(rp) || !name(ri) {
			return m, errors.New("--reply-publisher와 --reply-id를 확인하세요")
		}
		m.ReplyTo = &replyTo{Publisher: rp, ID: ri}
		m.Kind = kindReport
	}
	// 생략만 전역이다. 빈 값을 주었으면 생략으로 보지 않고 거절한다.
	if _, given := o["recipient"]; given {
		m.Recipient = o.str("recipient")
		if !name(m.Recipient) {
			return m, errors.New("--recipient에 받을 이름을 주세요. 구독자 모두에게 보내려면 --recipient를 빼세요")
		}
		if m.ReplyTo != nil && m.Recipient != m.ReplyTo.Publisher {
			return m, errors.New("답의 --recipient는 --reply-publisher와 같아야 합니다")
		}
	}
	return m, nil
}

func publish(ctx context.Context, d desk, o options) error {
	_, _, cl, err := connect(d, o)
	if err != nil {
		return err
	}
	m, err := compose(d, o, kindReport)
	if err != nil {
		return err
	}
	if err := cl.attach(ctx, &m, o.str("file")); err != nil {
		return err
	}
	publisher, err := cl.publish(ctx, m)
	if err != nil {
		return err
	}
	if o.flag("json") {
		return emit(d.out, map[string]any{"status": "accepted", "publisher": publisher, "id": m.ID})
	}
	_, err = fmt.Fprintf(d.out, "접수했습니다. 식별자: %s\n", m.ID)
	return err
}

func request(ctx context.Context, d desk, o options) error {
	wait := o.num("wait")
	if wait < 0 || wait > maxReplyWait {
		return fmt.Errorf("--wait는 0에서 %d 사이여야 합니다", maxReplyWait)
	}
	dir, err := fileDir(o)
	if err != nil {
		return err
	}
	_, _, cl, err := connect(d, o)
	if err != nil {
		return err
	}
	m, err := compose(d, o, kindCommand)
	if err != nil {
		return err
	}
	if err := cl.attach(ctx, &m, o.str("file")); err != nil {
		return err
	}
	publisher, err := cl.publish(ctx, m)
	if err != nil {
		return err
	}
	deadline := d.now().Add(time.Duration(wait) * time.Second)
	got, err := await(ctx, d, cl, m.ID, deadline)
	if err != nil {
		// 접수는 끝났으므로 식별자를 남긴다. 답은 나중에 받아 갈 수 있다.
		return fmt.Errorf("접수는 했으나 답을 받는 중에 실패했습니다(식별자 %s): %w", m.ID, err)
	}
	if got == nil {
		if o.flag("json") {
			return emit(d.out, map[string]any{"status": "accepted", "publisher": publisher, "id": m.ID})
		}
		_, err = fmt.Fprintf(d.out, "접수했습니다. 아직 답이 없습니다. 식별자: %s\n나중에 받기: tongctl receive --request-id %s\n", m.ID, m.ID)
		return err
	}
	reply, err := cl.accept(ctx, *got, dir)
	if err != nil {
		return fmt.Errorf("접수는 했으나 답의 파일을 받지 못했습니다(식별자 %s). 답은 tongctl receive --request-id로 다시 받으세요: %w", m.ID, err)
	}
	if o.flag("json") {
		err = emit(d.out, map[string]any{"status": "replied", "publisher": publisher, "id": m.ID, "reply": reply})
	} else {
		_, err = fmt.Fprintf(d.out, "답을 받았습니다. 식별자: %s\n%s", m.ID, reply.text())
	}
	if err != nil {
		return err
	}
	if err := cl.ack(ctx, *got); err != nil {
		return err
	}
	return lost(reply.FileError != "")
}

// await는 쌓인 배달 하나를 받는다. 한 번에 최대 30초를 기다리고 기한이 남으면 다시 묻는다. 끝내 없으면 nil이다.
func await(ctx context.Context, d desk, cl *client, replyToID string, deadline time.Time) (*delivery, error) {
	for {
		start := d.now()
		wait := min(30, max(0, int(deadline.Sub(start)/time.Second)))
		got, err := cl.pull(ctx, replyToID, wait)
		if err != nil || got != nil || !start.Before(deadline) || !d.now().Before(deadline) {
			return got, err
		}
		// 조기 빈 응답이 반복되어도 연결을 과도하게 만들지 않는다.
		if pause := min(deadline.Sub(d.now()), time.Second-d.now().Sub(start)); pause > 0 {
			if err := d.pause(ctx, pause); err != nil {
				return nil, err
			}
		}
	}
}

func text(m delivery) string {
	s := fmt.Sprintf("[%s] %s %s (%s / %s)\n", m.OccurredAt, m.Topic, m.Subject, m.Publisher, m.ID)
	if m.ReplyTo != nil {
		s += fmt.Sprintf("  답하는 메시지: %s / %s\n", m.ReplyTo.Publisher, m.ReplyTo.ID)
	}
	return s + "  " + string(m.Payload) + "\n"
}

func receive(ctx context.Context, d desk, o options) error {
	wait := o.num("wait")
	if wait < 0 || wait > maxReplyWait {
		return fmt.Errorf("--wait는 0에서 %d 사이여야 합니다", maxReplyWait)
	}
	dir, err := fileDir(o)
	if err != nil {
		return err
	}
	if id := o.str("request-id"); id != "" && !name(id) {
		return errors.New("--request-id를 확인하세요")
	}
	_, _, cl, err := connect(d, o)
	if err != nil {
		return err
	}
	deadline := d.now().Add(time.Duration(wait) * time.Second)
	done := map[replyTo]bool{}
	missing := false
	for {
		m, err := await(ctx, d, cl, o.str("request-id"), deadline)
		if err != nil {
			return err
		}
		if m == nil || done[replyTo{m.Publisher, m.ID}] {
			return lost(missing)
		}
		got, err := cl.accept(ctx, *m, dir)
		if err != nil {
			return fmt.Errorf("식별자 %s: %w", m.ID, err)
		}
		missing = missing || got.FileError != ""
		if o.flag("json") {
			err = emit(d.out, got)
		} else {
			_, err = io.WriteString(d.out, got.text())
		}
		if err != nil {
			return err
		}
		// 낸 뒤에 확인한다. 확인 전에 끊기면 다음에 같은 메시지를 다시 받는다.
		if err := cl.ack(ctx, *m); err != nil {
			return err
		}
		done[replyTo{m.Publisher, m.ID}] = true
		// 한 건이라도 받았으면 남은 것은 기다리지 않고 받는다.
		deadline = d.now()
	}
}

// lost는 메시지는 받았으나 파일을 받지 못한 것을 실패로 끝낸다.
func lost(missing bool) error {
	if missing {
		return errors.New("메시지는 받았으나 받지 못한 파일이 있습니다. 없거나 시한이 지났습니다")
	}
	return nil
}

func whoami(ctx context.Context, d desk, o options) error {
	prof, p, cl, err := connect(d, o)
	if err != nil {
		return err
	}
	who, err := cl.whoami(ctx)
	if err != nil {
		return err
	}
	switch who.ActorKind {
	case "frontier", "tomun", "":
	default:
		return errors.New("통문의 키 분류가 잘못됐습니다")
	}
	if who.Publish == nil {
		who.Publish = []string{}
	}
	if who.Subscribe == nil {
		who.Subscribe = []string{}
	}
	if o.flag("json") {
		v := map[string]any{"profile": prof, "server": p.Server, "name": who.Name, "publish": who.Publish, "subscribe": who.Subscribe}
		if who.ActorKind != "" {
			v["actor_kind"] = who.ActorKind
		}
		if who.ExpiresAt != "" {
			v["expires_at"] = who.ExpiresAt
		}
		return emit(d.out, v)
	}
	if who.ActorKind != "" {
		if _, err = fmt.Fprintf(d.out, "키 분류: %s\n", who.ActorKind); err != nil {
			return err
		}
	}
	expires := who.ExpiresAt
	if expires == "" {
		expires = "없음"
	}
	_, err = fmt.Fprintf(d.out, "프로필: %s\n서버: %s\n키 이름: %s\n발행 주제: %s\n수신 주제: %s\n만료: %s\n", prof, p.Server, who.Name, strings.Join(who.Publish, ", "), strings.Join(who.Subscribe, ", "), expires)
	return err
}

// Funcs는 Tangdown 업무가 부르는 함수다.
var Funcs = tm.Registry{
	"Init":     {Fn: Init, Usage: "in: {request: object}\nout: {}\n"},
	"Mode":     {Fn: Mode, Usage: "in: {request: object}\nout: {}\n"},
	"Login":    {Fn: Login, Usage: "in: {request: object}\nout: {}\n"},
	"Publish":  {Fn: Publish, Usage: "in: {request: object}\nout: {}\n"},
	"Request":  {Fn: Request, Usage: "in: {request: object}\nout: {}\n"},
	"Receive":  {Fn: Receive, Usage: "in: {request: object}\nout: {}\n"},
	"Commands": {Fn: Commands, Usage: "in: {request: object}\nout: {}\n"},
	"Whoami":   {Fn: Whoami, Usage: "in: {request: object}\nout: {}\n"},
}
