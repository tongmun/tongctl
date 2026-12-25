package desk

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type imageTransport func(*http.Request) (*http.Response, error)

func (tr imageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return tr(r) }

func imageFixture(t *testing.T, arch string) (imageAsset, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	put := func(name string, data []byte) {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	blob := func(v any) imageDescriptor {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		put("blobs/sha256/"+hash, data)
		return imageDescriptor{Digest: "sha256:" + hash, Size: int64(len(data))}
	}
	config := blob(map[string]any{"os": "linux", "architecture": arch})
	layer := blob("layer")
	manifest := blob(map[string]any{"schemaVersion": 2, "config": config, "layers": []imageDescriptor{layer}})
	name := "ghcr.io/tongmun/test@" + manifest.Digest
	manifest.Annotations = map[string]string{"io.containerd.image.name": name}
	idx, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []imageDescriptor{manifest}})
	put("index.json", idx)
	put("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return imageAsset{URL: "https://github.com/tongmun/test/releases/download/v0.1.0/image.tar", Size: int64(buf.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(buf.Bytes())), Images: []string{name}}, buf.Bytes()
}

func TestInitImageCache(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip()
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ctx := context.Background()
	a, data := imageFixture(t, "amd64")
	hits := 0
	tr := imageTransport(func(r *http.Request) (*http.Response, error) {
		hits++
		if r.URL.Host == "github.com" {
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://release-assets.githubusercontent.com/download?token=test"}}, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 200, ContentLength: int64(len(data)), Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	files, err := fetchImageSet(ctx, []imageAsset{a}, tr)
	if err != nil || len(files) != 1 {
		t.Fatal(err)
	}
	if _, err := fetchImageSet(ctx, []imageAsset{a}, tr); err != nil || hits != 2 {
		t.Fatal("cache", err)
	}
	f, err := openImage(ctx, files[0], a.Size)
	if err != nil {
		t.Fatal(err)
	}
	cmd := imageImportCommand(ctx, f)
	if strings.Join(cmd.Args, " ") != "/usr/bin/sudo -n -- /usr/local/bin/k3s ctr -n k8s.io images import --digests -" || cmd.Stdin != f || strings.Join(cmd.Env, " ") != "PATH=/usr/local/bin:/usr/bin:/bin LANG=C" {
		t.Fatal("unsafe command")
	}
	f.Close()
	if err := os.WriteFile(files[0], bytes.Repeat([]byte{'X'}, len(data)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openImage(ctx, files[0], 0); err == nil {
		t.Fatal("corruption")
	}
	link := filepath.Join(filepath.Dir(files[0]), strings.Repeat("a", 64)+".tar")
	if err := os.Symlink(files[0], link); err != nil {
		t.Fatal(err)
	}
	if _, err := openImage(ctx, link, 0); err == nil {
		t.Fatal("link")
	}
}

func TestInitImageValidation(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip()
	}
	for _, tc := range []string{"url", "redirect", "size", "sha", "platform", "ref", "truncated"} {
		t.Run(tc, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			a, data := imageFixture(t, "amd64")
			switch tc {
			case "url":
				a.URL += "?extra=true"
			case "size":
				a.Size--
			case "sha":
				a.SHA256 = strings.Repeat("a", 64)
			case "platform":
				a, data = imageFixture(t, "arm64")
			case "ref":
				a.Images[0] = "unknown"
			case "truncated":
				data = data[:len(data)-1]
			}
			tr := imageTransport(func(r *http.Request) (*http.Response, error) {
				if tc == "url" || r.URL.Host != "github.com" {
					t.Fatal("unexpected request")
				}
				if tc == "redirect" {
					return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://example.org/download?token=private"}}, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 200, ContentLength: -1, Body: io.NopCloser(bytes.NewReader(data))}, nil
			})
			if _, err := fetchImageSet(context.Background(), []imageAsset{a}, tr); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatal("validation")
			}
		})
	}
}
