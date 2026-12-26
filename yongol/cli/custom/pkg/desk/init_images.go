package desk

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var imageReleaseURL = regexp.MustCompile(`^https://github\.com/tongmun/[a-z0-9][a-z0-9-]*/releases/download/v([0-9A-Za-z.-]+)/(image|trust-image|postgres-image)\.tar$`)
var errImageFile = errors.New("설치 이미지 파일 또는 SHA-256 검증 실패")
var errImageLayout = errors.New("linux/amd64 OCI 이미지 구성 또는 참조가 일치하지 않습니다")

func fetchImages(ctx context.Context, assets []imageAsset) ([]string, error) {
	return fetchImageSet(ctx, assets, nil)
}

func fetchImageSet(ctx context.Context, assets []imageAsset, transport http.RoundTripper) ([]string, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return nil, errImageLayout
	}
	dir, err := imageCacheDir()
	if err != nil {
		return nil, err
	}
	cl := &http.Client{Transport: transport, Timeout: 10 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) != 1 || r.Response == nil || r.Response.StatusCode != http.StatusFound || r.URL.Scheme != "https" || r.URL.Host != "release-assets.githubusercontent.com" || r.URL.User != nil || r.URL.Fragment != "" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	defer cl.CloseIdleConnections()
	files := make([]string, 0, len(assets))
	for i, a := range assets {
		match := imageReleaseURL.FindStringSubmatch(a.URL)
		if match == nil || !bundleVersion.MatchString(match[1]) || !bundleSum.MatchString(a.SHA256) || a.Size < 1024 || a.Size > 2<<30 || len(a.Images) == 0 {
			return nil, errImageFile
		}
		path := filepath.Join(dir, a.SHA256+".tar")
		if err := cacheImage(ctx, cl, path, a); err != nil {
			return nil, fmt.Errorf("설치 이미지 %d 검증 실패: %w", i+1, err)
		}
		files = append(files, path)
	}
	return files, nil
}

func imageCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(base) {
		return "", errImageFile
	}
	dir := filepath.Join(base, "tongctl", "images")
	if os.MkdirAll(dir, 0700) != nil {
		return "", errImageFile
	}
	real, err := filepath.EvalSymlinks(dir)
	info, e := os.Lstat(dir)
	if err != nil || real != dir || e != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", errors.New("설치 이미지 캐시 디렉터리와 권한(0700)을 확인하세요")
	}
	return dir, nil
}

func cacheImage(ctx context.Context, cl *http.Client, path string, a imageAsset) error {
	if _, err := os.Lstat(path); err == nil {
		f, err := openImage(ctx, path, a.Size)
		if err != nil {
			return err
		}
		defer f.Close()
		return checkLayout(ctx, f, a.Images)
	} else if !errors.Is(err, os.ErrNotExist) {
		return errImageFile
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return errImageFile
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Accept", "application/octet-stream")
	req.URL.RawQuery = "sha256=" + a.SHA256
	res, err := cl.Do(req)
	if err != nil {
		return errors.New("설치 이미지 다운로드 실패")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || (res.ContentLength >= 0 && res.ContentLength != a.Size) {
		return errImageFile
	}
	// 검증을 완료한 파일만 캐시 이름으로 노출한다.
	f, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return errImageFile
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, a.Size+1))
	if err != nil || n != a.Size || hex.EncodeToString(h.Sum(nil)) != a.SHA256 || f.Sync() != nil {
		return errImageFile
	}
	if err := checkLayout(ctx, f, a.Images); err != nil {
		return err
	}
	if os.Rename(f.Name(), path) != nil {
		return errImageFile
	}
	return nil
}

// 가져오기 직전에도 같은 열린 파일을 다시 검증하고 처음으로 되감는다.
func openImage(ctx context.Context, path string, size int64) (*os.File, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm() != 0600 || before.Size() > 2<<30 || (size != 0 && before.Size() != size) {
		return nil, errImageFile
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errImageFile
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		f.Close()
		return nil, errImageFile
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
	_, seekErr := f.Seek(0, 0)
	if ctx.Err() != nil || err != nil || seekErr != nil || n != info.Size() || filepath.Base(path) != hex.EncodeToString(h.Sum(nil))+".tar" {
		f.Close()
		return nil, errImageFile
	}
	return f, nil
}

type imageDescriptor struct {
	Digest      string
	Size        int64
	Annotations map[string]string
}
type imageSection struct{ offset, size int64 }
type imageEntries map[string]imageSection

func (entries imageEntries) decode(f *os.File, key string, size int64, dst any) error {
	sec, ok := entries[key]
	if !ok || sec.size < 1 || sec.size > 2<<20 || (size >= 0 && size != sec.size) {
		return errImageLayout
	}
	raw, err := io.ReadAll(io.NewSectionReader(f, sec.offset, sec.size))
	if err != nil || json.Unmarshal(raw, dst) != nil {
		return errImageLayout
	}
	return nil
}

// 서명된 전체 파일 외에도 모든 blob, 배포 참조, 실제 실행 플랫폼을 확인한다.
func checkLayout(ctx context.Context, f *os.File, images []string) error {
	return checkImageLayout(ctx, f, images, nil)
}

func checkImageLayout(ctx context.Context, f *os.File, images []string, expected []byte) error {
	if _, err := f.Seek(0, 0); err != nil {
		return errImageFile
	}
	r := tar.NewReader(f)
	entries := imageEntries{}
	for {
		hdr, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil || ctx.Err() != nil || len(entries) > 4096 {
			return errImageLayout
		}
		key := strings.TrimPrefix(hdr.Name, "./")
		if hdr.Typeflag == tar.TypeDir && (key == "" || key == "blobs/" || key == "blobs/sha256/") {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return errImageLayout
		}
		if _, ok := entries[key]; ok {
			return errImageLayout
		}
		pos, e := f.Seek(0, io.SeekCurrent)
		if e != nil {
			return errImageFile
		}
		entries[key] = imageSection{pos, hdr.Size}
		if key == "index.json" || key == "oci-layout" {
			continue
		}
		h := sha256.New()
		if _, err := io.Copy(h, r); err != nil || key != "blobs/sha256/"+hex.EncodeToString(h.Sum(nil)) {
			return errImageLayout
		}
	}
	var layout struct{ ImageLayoutVersion string }
	var index struct {
		SchemaVersion int
		Manifests     []imageDescriptor
	}
	if entries.decode(f, "oci-layout", -1, &layout) != nil || layout.ImageLayoutVersion != "1.0.0" || entries.decode(f, "index.json", -1, &index) != nil || index.SchemaVersion != 2 || len(index.Manifests) != len(images) {
		return errImageLayout
	}
	want := map[string]bool{}
	for _, image := range images {
		want[image] = true
	}
	for _, desc := range index.Manifests {
		ref := desc.Annotations["io.containerd.image.name"]
		if !want[ref] || !strings.HasSuffix(ref, "@"+desc.Digest) || !strings.HasPrefix(desc.Digest, "sha256:") {
			return errImageLayout
		}
		delete(want, ref)
		if entries.checkPlatform(f, desc) != nil {
			return errImageLayout
		}
		if expected != nil || strings.HasPrefix(ref, "ghcr.io/tongmun/tongmun@") {
			if err := entries.privateImage(f, desc, expected); err != nil {
				return err
			}
		}
	}
	return nil
}

func (entries imageEntries) checkPlatform(f *os.File, desc imageDescriptor) error {
	var manifest struct {
		SchemaVersion int
		Config        imageDescriptor
		Layers        []imageDescriptor
	}
	var cfg struct{ OS, Architecture string }
	if entries.decode(f, desc.blob(), desc.Size, &manifest) != nil || manifest.SchemaVersion != 2 || len(manifest.Layers) == 0 {
		return errImageLayout
	}
	if entries.decode(f, manifest.Config.blob(), manifest.Config.Size, &cfg) != nil || cfg.OS != "linux" || cfg.Architecture != "amd64" {
		return errImageLayout
	}
	for _, layer := range manifest.Layers {
		if sec, ok := entries[layer.blob()]; !ok || sec.size != layer.Size {
			return errImageLayout
		}
	}
	return nil
}
func (d imageDescriptor) blob() string {
	if !strings.HasPrefix(d.Digest, "sha256:") || d.Size <= 0 {
		return ""
	}
	return "blobs/sha256/" + strings.TrimPrefix(d.Digest, "sha256:")
}

// 서명된 묶음은 모든 manifest에 완전한 이름이 있다. 임시 index의 digest 별칭을 만들지 않는다.
func imageImportCommand(ctx context.Context, f *os.File) *exec.Cmd {
	path, _, env := k3sInvocation(true)
	cmd := exec.CommandContext(ctx, path, "-n", "--", k3sBinary, "ctr", "-n", "k8s.io", "images", "import", "--local", "-")
	cmd.Stdin = f
	cmd.Env = env
	return cmd
}

func importImages(ctx context.Context, files []string) error {
	return importVerified(ctx, files, imageImportCommand)
}
func importVerified(ctx context.Context, files []string, command func(context.Context, *os.File) *exec.Cmd) error {
	if len(files) == 0 {
		return nil
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errImageLayout
	}
	dir, err := imageCacheDir()
	if err != nil {
		return err
	}
	for i, path := range files {
		if path != filepath.Join(dir, filepath.Base(path)) {
			return errImageFile
		}
		f, err := openImage(ctx, path, 0)
		if err != nil {
			return err
		}
		child, cancel := context.WithTimeout(ctx, 10*time.Minute)
		err = command(child, f).Run()
		cancel()
		f.Close()
		if err != nil {
			return fmt.Errorf("설치 이미지 %d 가져오기 실패. k3s 상태와 이미지 가져오기 권한을 확인하세요", i+1)
		}
	}
	return nil
}
