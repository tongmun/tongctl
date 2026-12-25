package desk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tangine/tangsecret/go/pkg/secret"
)

// 파일 내용은 키를 실어 통문과 직접 주고받는다. 올릴 때는 조각으로 나눈다.

const (
	maxFile  = 1 << 30 // 이 키로 보낼 수 있는 크기는 그 안에서 통문이 판정한다
	filePart = 1 << 20 // 통문에 한 번에 올리는 크기
)

var fileRef = regexp.MustCompile(`^tmf1_[A-Za-z0-9_-]{43}$`)

var errFileSize = errors.New("비어 있지 않은 1 GiB 이하의 파일만 보낼 수 있습니다")

var errNoDir = errors.New("파일이 있는 메시지입니다. --file-dir에 저장할 폴더를 주세요. 수신은 확인하지 않았습니다")

// fileStart는 올리기 청과 조각 올리기의 답이다. offset은 통문이 받은 데까지다.
type fileStart struct {
	File   string `json:"file"`
	Status string `json:"status"`
	Offset *int64 `json:"offset"`
}

type fileSource struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// arrival은 받은 배달과 그 파일이다.
type arrival struct {
	delivery
	FilePath  string `json:"file_path,omitempty"`
	FileError string `json:"file_error,omitempty"`
}

// attach는 파일을 검사해 올리고 메시지의 업무 자료에 참조를 넣는다. 메시지의 식별자에 묶이므로 발행 전에 부른다.
func (c *client) attach(ctx context.Context, m *message, path string) error {
	if path == "" {
		return nil
	}
	var old map[string]json.RawMessage
	if json.Unmarshal(m.Payload, &old) != nil || old["file"] != nil || old["file_id"] != nil {
		return errors.New("--file을 쓰면 업무 자료에 file 또는 file_id라는 이름을 둘 수 없습니다")
	}
	// 메시지가 걸리거나 참조를 넣어 1 MiB를 넘을 것이면 파일도 올리지 않는다.
	data, err := c.encode(*m)
	if err != nil {
		return err
	}
	if err := guard(func() ([]hit, error) { return scanJSON(data) }); err != nil {
		return err
	}
	full := *m
	full.Payload = withFile(m.Payload, "tmf1_"+strings.Repeat("0", 43))
	if _, err := c.encode(full); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return errors.New("파일을 열지 못했습니다")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxFile {
		return errFileSize
	}
	size, sum, sums, err := inspect(f, filepath.Base(path))
	if err != nil {
		return err
	}
	ref, err := c.upload(ctx, m.ID, f, size, sum, sums)
	if err != nil {
		return fmt.Errorf("파일을 보내지 못해 발행하지 않았습니다(식별자 %s): %w", m.ID, err)
	}
	m.Payload = withFile(m.Payload, ref)
	return nil
}

// withFile은 업무 자료의 맨 앞에 파일 참조를 넣는다.
func withFile(payload json.RawMessage, ref string) json.RawMessage {
	rest := strings.TrimSpace(string(payload[1:]))
	if rest != "}" {
		rest = "," + rest
	}
	return json.RawMessage(`{"file":"` + ref + `"` + rest)
}

// inspect는 파일을 한 번 흘려 읽어 비밀을 찾고 크기와 SHA-256을 셈한다.
// 이 뒤에 파일이 바뀌면 청한 SHA-256과 어긋나 통문이 끝맺지 않는다.
func inspect(r io.Reader, name string) (size int64, sum string, sums [][32]byte, err error) {
	h := sha256.New()
	n := &counter{hash: h, part: sha256.New()}
	err = guard(func() ([]hit, error) {
		found, err := scanner.ScanReader(name, io.TeeReader(io.LimitReader(r, maxFile+1), n))
		var hits []hit
		for _, f := range found {
			hits = append(hits, hit{filePlace(f), f.Rule})
		}
		return hits, err
	})
	if err == nil && n.size > maxFile {
		err = errFileSize
	}
	if n.size%filePart != 0 {
		n.finishPart()
	}
	return n.size, hex.EncodeToString(h.Sum(nil)), n.sums, err
}

func filePlace(f secret.Finding) string {
	if f.Line == 0 {
		return "파일 이름 " + hidden
	}
	return fmt.Sprintf("파일 %d번째 줄", f.Line)
}

type counter struct {
	hash hash.Hash
	size int64
	part hash.Hash
	sums [][32]byte
}

// 검사한 바이트와 전송하는 바이트가 같은지 조각마다 확인한다. 1 GiB일 때 32 KiB다.
func (c *counter) finishPart() {
	c.sums = append(c.sums, [32]byte(c.part.Sum(nil)))
	c.part.Reset()
}
func (c *counter) Write(p []byte) (int, error) {
	n, err := c.hash.Write(p)
	for len(p) > 0 {
		k := min(int64(len(p)), filePart-c.size%filePart)
		c.part.Write(p[:k])
		c.size += k
		if c.size%filePart == 0 {
			c.finishPart()
		}
		p = p[k:]
	}
	return n, err
}

// upload는 청하고, 올리고, 끝맺는다. 안 되면 한 번 더 하고, 통문이 앞서보다 더 받았으면 거기서 이어 계속한다.
// 같은 청에는 같은 참조가 온다.
func (c *client) upload(ctx context.Context, messageID string, f *os.File, size int64, sum string, sums [][32]byte) (string, error) {
	last := int64(0)
	for try := 0; ; try++ {
		var start fileStart
		err := c.do(ctx, "POST", "/v1/files", nil, map[string]any{"message_id": messageID, "size": size, "sha256": sum}, &start)
		if err != nil {
			return "", err
		}
		if !fileRef.MatchString(start.File) {
			return "", errors.New("통문의 응답 형식이 맞지 않습니다")
		}
		if start.Status == "ready" || start.Status == "sent" {
			return start.File, nil
		}
		if start.Status != "uploading" || start.Offset == nil || *start.Offset < 0 || *start.Offset > size {
			return "", errors.New("통문의 응답 형식이 맞지 않습니다")
		}
		from := *start.Offset
		if err = c.write(ctx, start.File, f, from, size, sums); err == nil {
			err = c.do(ctx, "POST", "/v1/files/complete", nil, map[string]string{"file": start.File}, nil)
		}
		if err == nil {
			return start.File, nil
		}
		if final(err) || try > 0 && from <= last {
			return "", err
		}
		last = from
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// final은 다시 해도 같은 거절인지다.
func final(err error) bool {
	var refused *apiError
	return errors.As(err, &refused) && refused.Status < 500 && refused.Code != "file_not_ready"
}

// write는 offset부터 끝까지 나눠 통문에 올린다.
func (c *client) write(ctx context.Context, ref string, f io.ReaderAt, offset, size int64, sums [][32]byte) error {
	part := make([]byte, min(filePart, size))
	for offset < size {
		at := offset / filePart * filePart
		part = part[:min(filePart, size-at)]
		if n, _ := f.ReadAt(part, at); n < len(part) {
			return errors.New("파일을 끝까지 읽지 못했습니다")
		}
		if sha256.Sum256(part) != sums[at/filePart] {
			return errors.New("검사한 뒤 파일이 바뀌어 전송을 멈췄습니다")
		}
		data := part[offset-at:]
		var got fileStart
		q := url.Values{"file": {ref}, "offset": {strconv.FormatInt(offset, 10)}}
		if err := c.talk(ctx, "PUT", "/v1/files/content", q, "application/octet-stream", data, &got); err != nil {
			return err
		}
		offset += int64(len(data))
		if got.File != ref || got.Offset == nil || *got.Offset != offset {
			return errors.New("통문의 응답 형식이 맞지 않습니다")
		}
	}
	return nil
}

func (m delivery) file() string {
	var v map[string]json.RawMessage
	if json.Unmarshal(m.Payload, &v) != nil {
		return ""
	}
	for _, name := range []string{"file", "file_id"} {
		var ref string
		if json.Unmarshal(v[name], &ref) == nil && fileRef.MatchString(ref) {
			return ref
		}
	}
	return ""
}

func fileDir(o options) (string, error) {
	dir := o.str("file-dir")
	if dir == "" {
		return "", nil
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", errors.New("--file-dir의 폴더가 없습니다")
	}
	return dir, nil
}

// accept는 배달의 파일을 받아 둔다. 수신을 확인하면 통문이 파일을 지울 수 있으므로 확인하기 전에 부른다.
// 통문이 그런 파일이 없다고 하면 다시 받아도 없으므로, 그렇게 적고 메시지는 그대로 넘긴다.
func (c *client) accept(ctx context.Context, m delivery, dir string) (arrival, error) {
	got := arrival{delivery: m}
	ref := m.file()
	if ref == "" {
		return got, nil
	}
	if dir == "" {
		return got, errNoDir
	}
	var from fileSource
	want := map[string]string{"publisher": m.Publisher, "id": m.ID, "file": ref}
	err := c.do(ctx, "POST", "/v1/files/download", nil, want, &from)
	var refused *apiError
	if errors.As(err, &refused) && refused.Code == "file_not_found" {
		got.FileError = refused.Code
		return got, nil
	}
	if err != nil {
		return got, err
	}
	got.FilePath = filepath.Join(dir, ref)
	return got, c.save(ctx, want, from, dir, got.FilePath)
}

// save는 임시 파일에 받으며 크기와 SHA-256을 확인하고, 맞을 때만 제 이름으로 옮긴다.
func (c *client) save(ctx context.Context, want map[string]string, from fileSource, dir, path string) error {
	if from.Size < 1 || from.Size > maxFile {
		return errors.New("통문의 응답 형식이 맞지 않습니다")
	}
	data, err := json.Marshal(want)
	if err != nil {
		return errors.New("요청을 만들지 못했습니다")
	}
	resp, err := c.open(ctx, "POST", "/v1/files/content", nil, "application/json", data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	tmp, err := os.CreateTemp(dir, ".tongctl-*")
	if err != nil {
		return errors.New("--file-dir에 쓸 수 없습니다")
	}
	defer os.Remove(tmp.Name()) // 옮긴 뒤에는 없는 이름이다
	defer tmp.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, from.Size+1))
	if err != nil {
		return errors.New("파일을 끝까지 받지 못했습니다")
	}
	if n != from.Size || hex.EncodeToString(h.Sum(nil)) != from.SHA256 {
		return errors.New("받은 파일의 내용이 통문이 확인한 것과 다릅니다. 저장하지 않았습니다")
	}
	if tmp.Sync() != nil || tmp.Close() != nil || os.Rename(tmp.Name(), path) != nil {
		return errors.New("--file-dir에 쓸 수 없습니다")
	}
	return nil
}

func (a arrival) text() string {
	s := text(a.delivery)
	if a.FilePath != "" {
		s += "  파일: " + a.FilePath + "\n"
	}
	if a.FileError != "" {
		s += "  파일: 받지 못했습니다. 없거나 시한이 지났습니다\n"
	}
	return s
}
