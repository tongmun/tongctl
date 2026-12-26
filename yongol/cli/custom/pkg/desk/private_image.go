package desk

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"slices"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"tongctl/internal/tangdown/cli/services/policy"
)

var errPrivateImage = errors.New("통문 이미지의 실제 실행 파일과 비공개 초기 로그인 설정을 확인하세요")

// -trimpath 빌드는 ldflags 문자열을 기록하지 않는다. ELF에 링크된 Go 문자열 자체를 읽는다.
func privateLinkValue(raw []byte) string {
	f, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil || f.Machine != elf.EM_X86_64 || f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Type != elf.ET_EXEC {
		return ""
	}
	symbols, err := f.Symbols()
	if err != nil {
		return ""
	}
	read := func(addr, n uint64) []byte {
		for _, seg := range f.Progs {
			if seg.Type != elf.PT_LOAD || seg.Vaddr > addr || seg.Filesz < n || addr-seg.Vaddr > seg.Filesz-n {
				continue
			}
			b := make([]byte, n)
			if _, e := seg.ReadAt(b, int64(addr-seg.Vaddr)); e == nil {
				return b
			}
		}
		return nil
	}
	for _, sym := range symbols {
		if sym.Name != "tongmun/pkg/login.bootstrapMode" || sym.Size != 16 {
			continue
		}
		pair := read(sym.Value, 16)
		if len(pair) != 16 {
			return ""
		}
		n := binary.LittleEndian.Uint64(pair[8:])
		if n == 0 || n > 64 {
			return ""
		}
		return string(read(binary.LittleEndian.Uint64(pair), n))
	}
	return ""
}

func privateImageAllowed(mode string, same bool) bool {
	facts := tm.NewContext()
	facts.Set("image", obj{"mode": mode, "same": same})
	score, _ := policy.CheckingPrivateImage(facts, nil)
	return score > 0
}

// 설치판의 통문은 단일 레이어다. 다른 레이어에서 실행 파일을 가릴 수 없게 한다.
func (entries imageEntries) privateImage(f *os.File, desc imageDescriptor, expected []byte) error {
	var m struct {
		Config imageDescriptor
		Layers []imageDescriptor
	}
	var cfg struct{ Config struct{ Entrypoint []string } }
	if entries.decode(f, desc.blob(), desc.Size, &m) != nil || len(m.Layers) != 1 ||
		entries.decode(f, m.Config.blob(), m.Config.Size, &cfg) != nil || !slices.Equal(cfg.Config.Entrypoint, []string{"/tongmun"}) {
		return errPrivateImage
	}
	layer, ok := entries[m.Layers[0].blob()]
	if !ok || layer.size != m.Layers[0].Size {
		return errPrivateImage
	}
	z, err := gzip.NewReader(io.NewSectionReader(f, layer.offset, layer.size))
	if err != nil {
		return errPrivateImage
	}
	defer z.Close()
	r := tar.NewReader(io.LimitReader(z, 192<<20))
	var exe []byte
	for {
		h, e := r.Next()
		if e == io.EOF {
			break
		}
		if e != nil || h.Typeflag != tar.TypeReg {
			return errPrivateImage
		}
		switch h.Name {
		case "etc/ssl/certs/ca-certificates.crt":
			continue
		case "tongmun":
			if exe != nil || h.Mode&0111 == 0 || h.Size <= 0 || h.Size > 128<<20 {
				return errPrivateImage
			}
			exe, e = io.ReadAll(r)
			if e != nil {
				return errPrivateImage
			}
		default:
			return errPrivateImage
		}
	}
	if !privateImageAllowed(privateLinkValue(exe), expected == nil || bytes.Equal(exe, expected)) {
		return errPrivateImage
	}
	return nil
}

// VerifyPrivateImage는 비공개 조립 도구가 서명 직전에 호출한다.
func VerifyPrivateImage(path, ref string, expected []byte) error {
	if len(expected) == 0 || ref == "" {
		return errPrivateImage
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return checkImageLayout(context.Background(), f, []string{ref}, expected)
}
