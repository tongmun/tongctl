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
	"strconv"
	"strings"
	"time"
)

// 요청 본문의 상한. 통문의 메시지 상한(1 MiB)과 같다.
const maxBody = 1 << 20

const userAgent = "tongctl/0.1.0"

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
	ReplyTo    *replyTo        `json:"reply_to,omitempty"`
}

type delivery struct {
	Publisher  string          `json:"publisher"`
	ID         string          `json:"id"`
	Topic      string          `json:"topic"`
	OccurredAt string          `json:"occurred_at"`
	Subject    string          `json:"subject"`
	Payload    json.RawMessage `json:"payload"`
	ReplyTo    *replyTo        `json:"reply_to,omitempty"`
}

type identity struct {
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
	http *http.Client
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
	return &client{base: u, key: key, http: &http.Client{
		Transport: tr,
		// 키가 다른 주소로 따라가지 않게 한다.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	u := *c.base
	u.Path = path
	u.RawQuery = query.Encode()
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return errors.New("요청을 만들지 못했습니다")
		}
		if len(data) > maxBody {
			return errors.New("내용이 1 MiB를 넘어 보내지 않았습니다")
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return errors.New("요청을 만들지 못했습니다")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// 원인에는 주소와 연결 오류만 있다. 머리말은 들어가지 않는다.
		return fmt.Errorf("통문에 닿지 못했습니다: %s", cause(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*maxBody+1))
	if err != nil || len(data) > 2*maxBody {
		return errors.New("통문의 응답을 읽지 못했습니다")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &apiError{Status: resp.StatusCode}
		var b struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(data, &b) == nil && len(b.Code) <= 64 && !strings.ContainsAny(b.Code, "\r\n\t ") {
			e.Code = b.Code
		}
		return e
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return errors.New("통문의 응답 형식이 맞지 않습니다")
	}
	return nil
}

func cause(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err.Error()
	}
	return "연결 오류"
}

func (c *client) loginStart(ctx context.Context, name string, publish, subscribe []string, keyHash string) (loginStart, error) {
	var out loginStart
	err := c.do(ctx, "POST", "/v1/login/requests", nil, map[string]any{
		"name": name, "publish": publish, "subscribe": subscribe, "key_hash": keyHash,
	}, &out)
	return out, err
}

func (c *client) loginPoll(ctx context.Context, requestID string) (loginState, error) {
	var out loginState
	err := c.do(ctx, "POST", "/v1/login/poll", nil, map[string]string{"request_id": requestID}, &out)
	return out, err
}

func (c *client) publish(ctx context.Context, m message) (string, error) {
	var out struct {
		Status    string `json:"status"`
		Publisher string `json:"publisher"`
		ID        string `json:"id"`
	}
	if err := c.do(ctx, "POST", "/v1/messages", nil, m, &out); err != nil {
		return "", err
	}
	if out.Status != "accepted" || out.ID != m.ID {
		return "", errors.New("통문의 응답 형식이 맞지 않습니다")
	}
	return out.Publisher, nil
}

func (c *client) deliveries(ctx context.Context, replyToID string, limit, wait int) ([]delivery, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}, "wait": {strconv.Itoa(wait)}}
	if replyToID != "" {
		q.Set("reply_to_id", replyToID)
	}
	var out struct {
		Deliveries []delivery `json:"deliveries"`
	}
	err := c.do(ctx, "GET", "/v1/deliveries", q, nil, &out)
	return out.Deliveries, err
}

func (c *client) ack(ctx context.Context, d delivery) error {
	return c.do(ctx, "POST", "/v1/deliveries/ack", nil, map[string]string{"publisher": d.Publisher, "id": d.ID}, nil)
}

func (c *client) whoami(ctx context.Context) (identity, error) {
	var out identity
	err := c.do(ctx, "GET", "/v1/whoami", nil, nil, &out)
	return out, err
}
