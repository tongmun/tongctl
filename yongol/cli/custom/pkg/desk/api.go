package desk

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// 요청 본문의 상한. 통문의 메시지 상한(1 MiB)과 같다.
const maxBody = 1 << 20

var errTooLarge = errors.New("내용이 1 MiB를 넘어 보내지 않았습니다")

const userAgent = "tongctl/0.0.1"

type replyTo struct {
	Publisher string `json:"publisher"`
	ID        string `json:"id"`
}

type message struct {
	ID         string          `json:"id"`
	Topic      string          `json:"topic"`
	OccurredAt string          `json:"occurred_at"`
	Subject    string          `json:"subject"`
	Payload    json.RawMessage `json:"payload"`
	Kind       string          `json:"kind"`
	Recipient  string          `json:"recipient,omitempty"`
	ReplyTo    *replyTo        `json:"reply_to,omitempty"`
}

type delivery struct {
	Kind       string          `json:"kind,omitempty"`
	Recipient  string          `json:"recipient,omitempty"`
	Publisher  string          `json:"publisher"`
	ID         string          `json:"id"`
	Topic      string          `json:"topic"`
	OccurredAt string          `json:"occurred_at"`
	Subject    string          `json:"subject"`
	Payload    json.RawMessage `json:"payload"`
	ReplyTo    *replyTo        `json:"reply_to,omitempty"`
}

type identity struct {
	ActorKind string   `json:"actor_kind,omitempty"`
	Name      string   `json:"name"`
	Publish   []string `json:"publish"`
	Subscribe []string `json:"subscribe"`
	ExpiresAt string   `json:"expires_at,omitempty"`
}

type loginStart struct {
	RequestID       string `json:"request_id"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	ExpiresAt       string `json:"expires_at"`
	Interval        int    `json:"interval"`
}

type loginState struct {
	Status string `json:"status"`
	Name   string `json:"name"`
}

// apiError는 통문이 돌려준 거절이다.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	reason := map[int]string{
		400: "요청의 형식이 맞지 않습니다",
		401: "키가 없거나, 끊겼거나, 만료됐습니다",
		403: "이 키에 허락되지 않은 일입니다",
		404: "통문에 그런 것이 없습니다",
		409: "같은 식별자로 다른 내용을 이미 발행했습니다",
		413: "내용이 1 MiB를 넘습니다",
		422: "요청의 내용이 맞지 않습니다",
		429: "요청이 너무 잦습니다",
		503: "통문의 이 문이 설정되지 않았거나 잠시 쓸 수 없습니다",
	}[e.Status]
	switch e.Code {
	case "file_not_ready":
		reason = "파일 올리기가 끝나지 않았거나 시한이 지났습니다. 새 식별자로 다시 보내세요"
	case "file_too_large":
		reason = "파일이 이 키에 허락된 크기를 넘습니다"
	case "file_quota_exceeded":
		reason = "이 이름으로 올려 둔 파일이 너무 많습니다"
	}
	if reason == "" {
		reason = "통문이 요청을 처리하지 못했습니다"
	}
	s := fmt.Sprintf("%s (HTTP %d", reason, e.Status)
	if e.Code != "" {
		s += ", " + e.Code
	}
	return s + ")"
}

type client struct {
	base *url.URL
	key  string
	name string       // 승인된 키의 이름. 발행자로 적는다
	http *http.Client // 로그인, 파일, whoami
	wire *http.Client // wss 문에 붙을 때만 쓴다
}

// serverURL은 통문의 https 주소를 확인한다. 평문 http는 받지 않는다.
func serverURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("서버 주소는 https://이름[:포트] 꼴이어야 합니다")
	}
	u.Path = ""
	return u, nil
}

func newClient(server, caFile, key string) (*client, error) {
	u, err := serverURL(server)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		roots := x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("CA 파일을 읽지 못했습니다: %s", caFile)
		}
		cfg.RootCAs = roots
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSClientConfig:       cfg,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	// WebSocket은 HTTP/1.1로 붙는다. 연결은 요청마다 새로 맺는다.
	one := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     cfg.Clone(),
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
		Protocols:           new(http.Protocols),
	}
	one.Protocols.SetHTTP1(true)
	// 키가 다른 주소로 따라가지 않게 한다.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{base: u, key: key,
		http: &http.Client{Transport: tr, CheckRedirect: stay},
		wire: &http.Client{Transport: one, CheckRedirect: stay},
	}, nil
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var data []byte
	if in != nil {
		var err error
		if data, err = json.Marshal(in); err != nil {
			return errors.New("요청을 만들지 못했습니다")
		}
		if len(data) > maxBody {
			return errTooLarge
		}
	}
	return c.talk(ctx, method, path, query, "application/json", data, out)
}

// talk은 본문을 그대로 보내고 JSON 답을 out에 푼다.
func (c *client) talk(ctx context.Context, method, path string, query url.Values, kind string, data []byte, out any) error {
	resp, err := c.open(ctx, method, path, query, kind, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, 2*maxBody+1))
	if err != nil || len(data) > 2*maxBody {
		return errors.New("통문의 응답을 읽지 못했습니다")
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return errors.New("통문의 응답 형식이 맞지 않습니다")
	}
	return nil
}

// open은 키를 실어 통문에 청하고 아직 읽지 않은 답을 준다. 거절은 apiError다.
func (c *client) open(ctx context.Context, method, path string, query url.Values, kind string, data []byte) (*http.Response, error) {
	u := *c.base
	u.Path = path
	u.RawQuery = query.Encode()
	var body io.Reader
	if data != nil {
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, errors.New("요청을 만들지 못했습니다")
	}
	req.Header.Set("Accept", "application/json, application/octet-stream")
	req.Header.Set("User-Agent", userAgent)
	if data != nil {
		req.Header.Set("Content-Type", kind)
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// 원인에는 주소와 연결 오류만 있다. 머리말은 들어가지 않는다.
		return nil, fmt.Errorf("통문에 닿지 못했습니다: %s", cause(err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		e := &apiError{Status: resp.StatusCode}
		var b struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(data, &b) == nil && len(b.Code) <= 64 && !strings.Contains(b.Code, keyPrefix) && !strings.ContainsAny(b.Code, "\r\n\t ") {
			e.Code = b.Code
		}
		return nil, e
	}
	return resp, nil
}

func cause(err error) string {
	var u *url.Error
	// 깨진 응답의 오류에는 상대가 보낸 글이 섞인다. 거기에 키가 비쳤으면 옮기지 않는다.
	if errors.As(err, &u) && !strings.Contains(u.Err.Error(), keyPrefix) {
		return u.Err.Error()
	}
	return "연결 오류"
}

func (c *client) loginStart(ctx context.Context, name string, publish, subscribe []string, keyHash string) (loginStart, error) {
	var out loginStart
	// 사람이 적은 이름과 주제를 검사한다. 걸리면 연결도 만들지 않는다.
	asked, err := json.Marshal(map[string]any{"name": name, "publish": publish, "subscribe": subscribe})
	if err != nil {
		return out, errors.New("요청을 만들지 못했습니다")
	}
	if err := guard(func() ([]hit, error) { return scanJSON(asked) }); err != nil {
		return out, err
	}
	err = c.do(ctx, "POST", "/v1/login/requests", nil, map[string]any{
		"name": name, "publish": publish, "subscribe": subscribe, "key_hash": keyHash,
	}, &out)
	return out, err
}

func (c *client) loginPoll(ctx context.Context, requestID string) (loginState, error) {
	var out loginState
	err := c.do(ctx, "POST", "/v1/login/poll", nil, map[string]string{"request_id": requestID}, &out)
	return out, err
}

func (c *client) whoami(ctx context.Context) (identity, error) {
	var out identity
	err := c.do(ctx, "GET", "/v1/whoami", nil, nil, &out)
	return out, err
}
