package desk

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"
)

const workerServerName = "gateman-tongmun.gateman.svc"

func workerCredentials(data map[string][]byte) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(data["tls.crt"], data["tls.key"])
	ca := x509.NewCertPool()
	if err != nil || !ca.AppendCertsFromPEM(data["ca.crt"]) {
		return nil, errors.New("GateMan 전용 인증서 또는 CA 오류")
	}
	return &tls.Config{RootCAs: ca, ServerName: workerServerName, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}, Certificates: []tls.Certificate{cert}}, nil
}

// 공개용 리스너가 클라이언트 인증서를 요청하지 않으면 HTTP 자료를 전송하지 않는다.
func workerDial(conf *tls.Config) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		c := conf.Clone()
		requested := false
		c.GetClientCertificate = func(req *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			if err := req.SupportsCertificate(&c.Certificates[0]); err != nil {
				return nil, err
			}
			requested = true
			return &c.Certificates[0], nil
		}
		dialer := tls.Dialer{Config: c, NetDialer: &net.Dialer{Timeout: 10 * time.Second}}
		conn, err := dialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		if !requested {
			conn.Close()
			return nil, errors.New("GateMan이 클라이언트 인증서를 요청하지 않았습니다")
		}
		return conn, nil
	}
}

const workerViewer = "X-GateMan-Viewer-IP"

func workerProxy(domain, addr string, conf *tls.Config) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: &http.Transport{DialTLSContext: workerDial(conf), DisableCompression: true, DisableKeepAlives: true, ResponseHeaderTimeout: 60 * time.Second, MaxResponseHeaderBytes: 64 << 10},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme = "https"
			p.Out.URL.Host = addr
			p.Out.URL.RawQuery = p.In.URL.RawQuery
			p.Out.Host = domain
			p.Out.Trailer = nil
			p.Out.Header.Set(workerViewer, p.In.Header.Get(workerViewer))
		},
		ModifyResponse: func(res *http.Response) error {
			res.Header.Set("Cache-Control", "no-store")
			if res.StatusCode == 101 && (!strings.EqualFold(res.Header.Get("Upgrade"), "websocket") || !strings.EqualFold(res.Request.Header.Get("Upgrade"), "websocket")) {
				return errors.New("WebSocket 전환 실패")
			}
			return nil
		},
		ErrorLog:     log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != domain || !strings.HasPrefix(r.RequestURI, "/") || r.Method == http.MethodConnect || len(r.Trailer) > 0 ||
			len(r.Header.Values(workerViewer)) != 1 || !relayPublicIP(r.Header.Get(workerViewer)) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if upgrade := r.Header.Get("Upgrade"); upgrade != "" && !strings.EqualFold(upgrade, "websocket") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for key := range r.Header {
			k := strings.ToLower(strings.ReplaceAll(key, "_", "-"))
			if (strings.HasPrefix(k, "x-gateman-") && key != http.CanonicalHeaderKey(workerViewer)) || strings.HasPrefix(k, "x-tongmun-") ||
				strings.HasPrefix(k, "x-forwarded-") || strings.HasPrefix(k, "cloudfront-") || k == "forwarded" || k == "x-real-ip" || k == "x-tm-origin" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	})
}
