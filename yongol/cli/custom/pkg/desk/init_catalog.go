package desk

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

const ReleaseVerificationKey = "g4T+VMPAswk1F76+EPqjL3GkkegEE/XfFLz7vsbv5vo="

var requiredRepos = []string{"tongmun", "msgman", "roleman", "frontman", "trman", "gateman", "auditman"}

type imageAsset struct {
	URL    string
	SHA256 string
	Size   int64
	Images []string
}
type releasePart struct {
	Version string   `json:"version"`
	SHA256  string   `json:"sha256"`
	Images  []string `json:"images"`
	Archive string   `json:"archive_sha256,omitempty"`
	Size    int64    `json:"archive_size,omitempty"`
}
type releaseMeta struct {
	Schema   int                    `json:"schema"`
	Name     string                 `json:"name"`
	Version  string                 `json:"version"`
	Requires map[string]string      `json:"requires"`
	Images   []string               `json:"images"`
	Parts    map[string]releasePart `json:"parts"`
}
type releaseCatalog struct {
	certman bool
	key     ed25519.PublicKey
	client  *http.Client
}

func newCatalog() releaseCatalog {
	key, _ := base64.StdEncoding.DecodeString(ReleaseVerificationKey)
	return releaseCatalog{key: key, client: &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) != 1 || r.Response == nil || r.Response.StatusCode != 302 || r.URL.Scheme != "https" || r.URL.Host != "release-assets.githubusercontent.com" || r.URL.User != nil || via[0].URL.Host != "github.com" {
			return http.ErrUseLastResponse
		}
		return nil
	}}}
}
func (c releaseCatalog) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache")
	// 같은 태그로 재발행한 경우 기존 CDN 응답과 섞이지 않게 한다.
	if req.URL.Host == "github.com" {
		req.URL.RawQuery = fmt.Sprintf("install=%d", time.Now().UnixNano())
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GitHub 연결 실패 %s", url)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub HTTP %d %s", res.StatusCode, url)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("릴리즈 자료 크기 또는 읽기 오류")
	}
	return b, nil
}
func releaseBase(name, v string) string {
	return "https://github.com/tongmun/" + name + "/releases/download/v" + v + "/"
}
func (c releaseCatalog) candidates(ctx context.Context, name string) ([]releaseMeta, error) {
	type entry struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
		Assets            []struct{ Name string }
	}
	var out []releaseMeta
	for page := 1; page <= 3; page++ {
		data, e := c.get(ctx, fmt.Sprintf("https://api.github.com/repos/tongmun/%s/releases?per_page=100&page=%d", name, page), 16<<20)
		if e != nil {
			return nil, e
		}
		var entries []entry
		if json.Unmarshal(data, &entries) != nil {
			return nil, errors.New("GitHub 릴리즈 목록 형식 오류")
		}
		for _, r := range entries {
			v, tag := strings.CutPrefix(r.Tag, "v")
			if v != "0.0.1" || !tag || r.Draft || r.Prerelease {
				continue
			}
			listed := false
			for _, a := range r.Assets {
				if a.Name == "release.json" {
					listed = true
				}
			}
			if !listed {
				continue
			}
			if len(out) >= maxVersionsPerComponent {
				return nil, errReleaseLimit
			}
			base := releaseBase(name, v)
			raw, e := c.get(ctx, base+"release.json", bundleRootMax)
			if e != nil {
				return nil, e
			}
			sig, e := c.get(ctx, base+"release.json.sig", ed25519.SignatureSize)
			if e != nil {
				return nil, e
			}
			if len(c.key) != ed25519.PublicKeySize || !ed25519.Verify(c.key, raw, sig) {
				return nil, fmt.Errorf("%s 서명 검증 실패", r.Tag)
			}
			var meta releaseMeta
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.DisallowUnknownFields()
			if _, e = bundleJSON(raw); e != nil || decoder.Decode(&meta) != nil || meta.Schema != 1 || meta.Name != name || meta.Version != v || meta.Requires == nil || meta.Parts[name].Version != v || !slices.Equal(meta.Images, meta.Parts[name].Images) {
				return nil, fmt.Errorf("%s 릴리즈 명세 불일치", r.Tag)
			}
			if name != "tongmun" && meta.Requires["tongmun"] == "" {
				return nil, errors.New("통문 의존 범위 누락")
			}
			out = append(out, meta)
		}
		if len(entries) < 100 {
			break
		}
		if page == 3 {
			return nil, errReleaseLimit
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s 서명된 정식 설치판이 없습니다", name)
	}
	return out, nil
}
func (c releaseCatalog) resolve(ctx context.Context) (*initBundle, []imageAsset, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	defer c.client.CloseIdleConnections()
	repos := withCertMan(requiredRepos, c.certman)
	candidates := map[string][]releaseMeta{}
	for _, name := range repos {
		list, err := c.candidates(ctx, name)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		candidates[name] = list
	}
	selected, err := selectVersions(candidates)
	if err != nil {
		return nil, nil, err
	}
	index := map[string]releasePart{}
	paths := map[string]string{}
	var archives []imageAsset
	for _, name := range repos {
		m := selected[name]
		keys := []string{name}
		if name == "tongmun" {
			keys = append(keys, "postgres", "trust", "cert-manager")
		}
		if len(m.Parts) != len(keys) {
			return nil, nil, fmt.Errorf("%s 구성 수 불일치", name)
		}
		for _, key := range keys {
			p, ok := m.Parts[key]
			if !ok || !bundleSum.MatchString(p.SHA256) || len(p.Images) == 0 {
				return nil, nil, fmt.Errorf("%s 설치 명세 누락", key)
			}
			prefix := ""
			if key != name {
				prefix = key + "-"
			}
			base := releaseBase(name, m.Version) + prefix
			paths[key+"/k8s/init.json"] = base + "init.json"
			if key != "cert-manager" {
				if !bundleSum.MatchString(p.Archive) || p.Size <= 0 || p.Size > 2<<30 {
					return nil, nil, fmt.Errorf("%s 이미지 정보 오류", key)
				}
				archives = append(archives, imageAsset{URL: base + "image.tar", SHA256: p.Archive, Size: p.Size, Images: p.Images})
			}
			p.Archive = ""
			p.Size = 0
			index[key] = p
		}
	}
	root, err := json.Marshal(map[string]any{"version": 1, "components": index})
	if err != nil {
		return nil, nil, err
	}
	b, err := decodeComponents(func(path string, limit int64) ([]byte, error) {
		if path == bundleRoot {
			return root, nil
		}
		return c.get(ctx, paths[path], limit)
	}, "", withCertMan(initComponents, c.certman))
	return b, archives, err
}

type installSource interface {
	resolve(context.Context) (*initBundle, []imageAsset, error)
}
