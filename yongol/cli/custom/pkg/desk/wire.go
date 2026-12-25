package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// 발행, 받아 가기, 수신 확인은 통문의 wss 문으로 한다. 요청 하나에 연결 하나를 쓰고, 답 하나를 받으면 닫는다.

const (
	wireVersion = 1
	answerWait  = 60 * time.Second // 연결부터 답까지의 상한
)

const (
	kindReport  = "report"
	kindCommand = "command"
)

var errFormat = errors.New("통문의 응답 형식이 맞지 않습니다")

type publishFrame struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	Publisher string `json:"publisher"`
	message
}

type pullFrame struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	Limit     int    `json:"limit"`
	Wait      int    `json:"wait"`
	ReplyToID string `json:"reply_to_id,omitempty"`
}

type ackFrame struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	Publisher string `json:"publisher"`
	ID        string `json:"id"`
}

// answerFrame은 통문의 답이다. 종류마다 쓰는 필드가 다르다.
type answerFrame struct {
	Type       string     `json:"type"`
	Version    int        `json:"version"`
	Publisher  string     `json:"publisher"`
	ID         string     `json:"id"`
	Deliveries []delivery `json:"deliveries"`
	Code       string     `json:"code"`
}

// refusal은 통문이 error로 답한 거절이다. 통문이 보낸 글은 옮기지 않고 아는 사유만 우리 글로 적는다.
type refusal struct{ Code, Reason string }

func (e *refusal) Error() string {
	if e.Code == "" {
		return e.Reason
	}
	return fmt.Sprintf("%s (%s)", e.Reason, e.Code)
}

var refusals = map[string]refusal{
	"인증 안 됨":       {"unauthorized", "키가 없거나, 끊겼거나, 만료됐습니다"},
	"요청 형식 오류":     {"bad_request", "요청의 형식이 맞지 않습니다"},
	"등록 전 요청":      {"not_registered", "등록되지 않은 이름입니다"},
	"등록 안 된 발행 주제": {"topic_not_registered", "이 이름으로 등록하지 않은 발행 주제입니다"},
	"허용 안 된 발행 주제": {"topic_not_allowed", "이 키에 허락되지 않은 주제입니다"},
	"답할 요청 없음":     {"reply_not_allowed", "이 키가 받은 요청이 아니어서 답할 수 없습니다"},
	"발행 내용 충돌":     {"message_conflict", "같은 식별자로 다른 내용을 이미 발행했습니다"},
	"확인할 배달 없음":    {"delivery_not_found", "그런 배달이 없습니다"},
	"파일 준비 안 됨":    {"file_not_ready", "파일 올리기가 끝나지 않았거나 시한이 지났습니다. 새 식별자로 다시 보내세요"},
	"전달 불가":        {"recipient_not_found", "수신 가능한 대상에게 전달할 수 없습니다"},
}

func refused(code string) error {
	if r, ok := refusals[code]; ok {
		return &r
	}
	return &refusal{Reason: "통문이 알 수 없는 사유로 요청을 거절했습니다"}
}

// unsettled는 요청을 보냈으나 통문이 처리했는지 알 수 없는 오류다.
type unsettled struct{ err error }

func (e *unsettled) Error() string { return e.err.Error() }
func (e *unsettled) Unwrap() error { return e.err }

// ask는 연결 하나를 열어 요청 하나를 보내고 want 종류의 답 하나를 받는다.
func (c *client) ask(ctx context.Context, data []byte, want string) (answerFrame, error) {
	var out answerFrame
	limited, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	conn, err := c.dial(limited)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxBody)
	lost := func(text string) error {
		if ctx.Err() != nil {
			return &unsettled{ctx.Err()}
		}
		return &unsettled{errors.New(text)}
	}
	if conn.Write(limited, websocket.MessageText, data) != nil {
		return out, lost("통문에 요청을 끝까지 보내지 못했습니다")
	}
	// 읽기 오류에는 통문이 적은 닫는 사유가 섞이므로 원인을 붙이지 않는다.
	kind, got, err := conn.Read(limited)
	if errors.Is(err, websocket.ErrMessageTooBig) {
		return out, lost("통문의 응답이 1 MiB를 넘습니다")
	}
	if err != nil {
		return out, lost("통문의 응답을 받지 못했습니다")
	}
	if kind != websocket.MessageText || json.Unmarshal(got, &out) != nil || out.Version != wireVersion {
		return out, &unsettled{errFormat}
	}
	if out.Type == "error" {
		err = refused(out.Code)
	} else if out.Type != want {
		return out, &unsettled{errFormat}
	}
	conn.Close(websocket.StatusNormalClosure, "")
	return out, err
}

// dial은 키를 실어 wss 문에 붙는다. 붙기 전의 거절은 상태만 옮긴다.
func (c *client) dial(ctx context.Context) (*websocket.Conn, error) {
	u := *c.base
	u.Scheme, u.Path = "wss", "/ws"
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: c.wire,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.key}, "User-Agent": {userAgent}},
	})
	switch {
	case err == nil:
		return conn, nil
	case resp == nil:
		return nil, fmt.Errorf("통문에 닿지 못했습니다: %s", cause(err))
	case resp.StatusCode == http.StatusSwitchingProtocols:
		return nil, errFormat
	}
	return nil, &apiError{Status: resp.StatusCode}
}

// encode는 메시지를 나갈 글 그대로 만들고 크기를 본다. 통문은 구독자에게 보낼 delivery의 크기로도 잰다.
func (c *client) encode(m message) ([]byte, error) {
	if !name(c.name) {
		return nil, errors.New("프로필에 키 이름이 없습니다. tongctl login으로 키를 다시 받으세요")
	}
	data, err := json.Marshal(publishFrame{Type: "publish", Version: wireVersion, Publisher: c.name, message: m})
	if err != nil {
		return nil, errors.New("요청을 만들지 못했습니다")
	}
	if len(data)+len("delivery")-len("publish") > maxBody-64 {
		return nil, errTooLarge
	}
	return data, nil
}

func (c *client) publish(ctx context.Context, m message) (string, error) {
	data, err := c.encode(m)
	if err != nil {
		return "", err
	}
	// 나갈 글 그대로를 검사한다. 걸리면 연결도 만들지 않는다.
	if err := guard(func() ([]hit, error) { return scanJSON(data) }); err != nil {
		return "", err
	}
	got, err := c.ask(ctx, data, "accepted")
	if err == nil && (got.Publisher != c.name || got.ID != m.ID) {
		err = &unsettled{errFormat}
	}
	var unknown *unsettled
	if errors.As(err, &unknown) {
		return "", fmt.Errorf("접수됐는지 알 수 없습니다. 같은 내용을 --id %q --occurred-at %s로 다시 보내세요. 한 번만 접수됩니다: %w", m.ID, m.OccurredAt, err)
	}
	return got.Publisher, err
}

// pull은 쌓인 배달 하나를 청한다. 없으면 최대 30초 기다렸다가 nil을 돌려준다.
func (c *client) pull(ctx context.Context, replyToID string, wait int) (*delivery, error) {
	data, err := json.Marshal(pullFrame{Type: "pull", Version: wireVersion, Limit: 1, Wait: wait, ReplyToID: replyToID})
	if err != nil {
		return nil, errors.New("요청을 만들지 못했습니다")
	}
	got, err := c.ask(ctx, data, "pulled")
	if err != nil {
		return nil, err
	}
	if got.Deliveries == nil || len(got.Deliveries) > 1 {
		return nil, errFormat
	}
	if len(got.Deliveries) == 0 {
		return nil, nil
	}
	d := got.Deliveries[0]
	if !c.mine(d, replyToID) {
		return nil, errFormat
	}
	return &d, nil
}

// mine은 배달의 꼴이 맞고, 내가 청한 것인지 본다.
func (c *client) mine(d delivery, replyToID string) bool {
	if !name(d.Publisher) || !name(d.ID) || !name(d.Topic) || len(d.Payload) == 0 || d.Payload[0] != '{' {
		return false
	}
	if d.Recipient != "" && d.Recipient != c.name {
		return false
	}
	if d.ReplyTo != nil && (d.ReplyTo.Publisher != c.name || !name(d.ReplyTo.ID) || d.Kind == "command") {
		return false
	}
	if d.Kind != "" && d.Kind != "report" && d.Kind != "command" {
		return false
	}
	return replyToID == "" || d.ReplyTo != nil && *d.ReplyTo == replyTo{c.name, replyToID}
}

func (c *client) ack(ctx context.Context, d delivery) error {
	data, err := json.Marshal(ackFrame{Type: "ack", Version: wireVersion, Publisher: d.Publisher, ID: d.ID})
	if err != nil {
		return errors.New("요청을 만들지 못했습니다")
	}
	got, err := c.ask(ctx, data, "acked")
	if err == nil && (got.Publisher != d.Publisher || got.ID != d.ID) {
		err = errFormat
	}
	return err
}
