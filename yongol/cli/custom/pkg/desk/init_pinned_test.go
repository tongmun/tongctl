package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var errReleasePin = errors.New("이 빌드에는 공식 설치 묶음의 판과 SHA-256이 없습니다. 공식 배포판을 사용하거나 --bundle로 검증된 로컬 묶음을 지정하세요")

type officialBundle struct {
	version, digest string
	transport       http.RoundTripper
}

func (b officialBundle) valid() bool {
	return len(b.version) <= 64 && bundleVersion.MatchString(b.version) && bundleSum.MatchString(b.digest)
}

func (b officialBundle) baseURL() string {
	return "https://github.com/tongmun/tongctl/releases/download/v" + b.version + "/"
}

// 배포 묶음은 프로필과 수신 인증 정보를 사용하지 않는다.
func (b officialBundle) download(ctx context.Context) (*initBundle, error) {
	if !b.valid() {
		return nil, errReleasePin
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cl := &http.Client{Transport: b.transport, Timeout: 30 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) != 1 || r.Response == nil || r.Response.StatusCode != http.StatusFound || r.URL.Scheme != "https" || r.URL.Host != "release-assets.githubusercontent.com" || r.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	defer cl.CloseIdleConnections()
	return decodeBundle(func(path string, limit int64) ([]byte, error) {
		// 경로는 검증된 initComponents에서만 만든다.
		asset := strings.TrimSuffix(path, "/k8s/init.json")
		if asset != path {
			asset += "-init.json"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.baseURL()+asset, nil)
		if err != nil {
			return nil, errors.New("공식 설치 묶음 주소 생성 실패")
		}
		req.Header.Set("Accept", "application/octet-stream")
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := cl.Do(req)
		if err != nil {
			return nil, fmt.Errorf("공식 v%s 파일 %s 다운로드 실패. 네트워크와 배포판을 확인하세요", b.version, asset)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("공식 v%s 파일 %s 다운로드 실패 (HTTP %d)", b.version, asset, resp.StatusCode)
		}
		if resp.ContentLength > limit {
			return nil, fmt.Errorf("파일 크기가 %d바이트를 초과합니다", limit)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || int64(len(data)) > limit {
			return nil, fmt.Errorf("파일 읽기 실패 또는 %d바이트 초과", limit)
		}
		return data, nil
	}, b.digest)
}

func (b officialBundle) resolve(ctx context.Context) (*initBundle, []imageAsset, error) {
	bundle, err := b.download(ctx)
	return bundle, nil, err
}
