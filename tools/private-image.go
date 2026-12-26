// 용골 생성본의 tongctl 모듈에서 tools/private-image가 실행한다.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"tongctl/pkg/desk"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func require(ok bool) {
	if !ok {
		panic("비공개 설치판의 서명 또는 구성 불일치")
	}
}
func raw(x any) []byte        { b, e := json.Marshal(x); check(e); return b }
func sum(b []byte) string     { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func read(path string) []byte { b, e := os.ReadFile(path); check(e); return b }

type obj = map[string]any

func put(t *tar.Writer, name string, mode int64, b []byte) {
	check(t.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(b)), Typeflag: tar.TypeReg}))
	_, e := t.Write(b)
	check(e)
}

func archive(exe []byte) ([]byte, string) {
	var layer, compressed, outer bytes.Buffer
	t := tar.NewWriter(&layer)
	put(t, "tongmun", 0555, exe)
	put(t, "etc/ssl/certs/ca-certificates.crt", 0444, read("/etc/ssl/certs/ca-certificates.crt"))
	check(t.Close())
	z := gzip.NewWriter(&compressed)
	_, e := z.Write(layer.Bytes())
	check(e)
	check(z.Close())
	t = tar.NewWriter(&outer)
	blob := func(kind string, b []byte) obj {
		digest := sum(b)
		put(t, "blobs/sha256/"+digest, 0444, b)
		return obj{"mediaType": "application/vnd.oci.image." + kind, "digest": "sha256:" + digest, "size": len(b)}
	}
	cfg := blob("config.v1+json", raw(obj{"architecture": "amd64", "os": "linux", "config": obj{"Entrypoint": []string{"/tongmun"}, "User": "65532:65532", "WorkingDir": "/"}, "rootfs": obj{"type": "layers", "diff_ids": []string{"sha256:" + sum(layer.Bytes())}}}))
	l := blob("layer.v1.tar+gzip", compressed.Bytes())
	desc := blob("manifest.v1+json", raw(obj{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json", "config": cfg, "layers": []obj{l}}))
	ref := "ghcr.io/tongmun/tongmun@" + desc["digest"].(string)
	desc["annotations"] = obj{"io.containerd.image.name": ref}
	put(t, "index.json", 0444, raw(obj{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": []obj{desc}}))
	put(t, "oci-layout", 0444, raw(obj{"imageLayoutVersion": "1.0.0"}))
	check(t.Close())
	return outer.Bytes(), ref
}

func main() {
	require(len(os.Args) == 4)
	source, bin, dest := os.Args[1], os.Args[2], os.Args[3]
	from := func(name string) []byte { return read(filepath.Join(source, name)) }
	pub, e := base64.StdEncoding.DecodeString(desk.ReleaseVerificationKey)
	check(e)
	base := from("release.json")
	require(ed25519.Verify(pub, base, from("release.json.sig")))
	var meta obj
	check(json.Unmarshal(base, &meta))
	require(meta["schema"] == float64(1) && meta["name"] == "tongmun" && meta["version"] == "0.0.1")
	parts := meta["parts"].(obj)
	require(len(parts) == 4)
	check(os.Mkdir(dest, 0700))
	var sums []string
	write := func(name string, data []byte) {
		check(os.WriteFile(filepath.Join(dest, name), data, 0600))
		sums = append(sums, sum(data)+"  "+name+"\n")
	}
	for _, name := range []string{"postgres", "trust", "cert-manager"} {
		p := parts[name].(obj)
		file := name + "-init.json"
		data := from(file)
		require(p["sha256"] == sum(data))
		write(file, data)
		if name != "cert-manager" {
			file = name + "-image.tar"
			data = from(file)
			require(p["archive_sha256"] == sum(data) && p["archive_size"] == float64(len(data)))
			write(file, data)
		}
	}
	part := parts["tongmun"].(obj)
	orig := from("init.json")
	require(part["sha256"] == sum(orig))
	refs := part["images"].([]any)
	require(len(refs) == 1)
	old := refs[0].(string)
	require(strings.HasPrefix(old, "ghcr.io/tongmun/tongmun@sha256:") && bytes.Contains(orig, []byte(old)))
	exe := read(bin)
	tarball, ref := archive(exe)
	write("image.tar", tarball)
	check(desk.VerifyPrivateImage(filepath.Join(dest, "image.tar"), ref, exe))
	doc := bytes.ReplaceAll(orig, []byte(old), []byte(ref))
	write("tongmun-linux-amd64", exe)
	check(os.Chmod(filepath.Join(dest, "tongmun-linux-amd64"), 0700))
	write("init.json", doc)
	part["images"] = []string{ref}
	meta["images"] = part["images"]
	part["archive_size"] = len(tarball)
	part["archive_sha256"] = sum(tarball)
	part["sha256"] = sum(doc)
	// 비공개 조립본만을 위한 일회 키다. 개인 키를 파일로 저장하지 않는다.
	key, priv, e := ed25519.GenerateKey(nil)
	check(e)
	defer clear(priv)
	sign := func(name string, data []byte) {
		sig := ed25519.Sign(priv, data)
		require(ed25519.Verify(key, data, sig))
		write(name, data)
		write(name+".sig", sig)
	}
	sign("release.json", raw(meta))
	slices.Sort(sums)
	sign("SHA256SUMS", []byte(strings.Join(sums, "")))
	write("local.pub", []byte(base64.StdEncoding.EncodeToString(key)+"\n"))
	fmt.Println("비공개 통문 이미지 검증 완료", ref)
}
