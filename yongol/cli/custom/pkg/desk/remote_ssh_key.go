package desk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var relayInstanceID = regexp.MustCompile(`^i-([0-9a-f]{8}|[0-9a-f]{17})$`)

func relayPublicIP(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil || !a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, cidr := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		if netip.MustParsePrefix(cidr).Contains(a) {
			return false
		}
	}
	return true
}

// OpenSSH의 Ed25519 공개키 한 개만 허용한다. 주석과 키 옵션은 입력에서 받지 않는다.
func relayKeyOK(key string) bool {
	data, ok := strings.CutPrefix(key, "ssh-ed25519 ")
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	return ok && err == nil && len(raw) == 51 && bytes.HasPrefix(raw, []byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20")) && data == base64.StdEncoding.EncodeToString(raw)
}

func relayID(uid string) string {
	hash := sha256.Sum256([]byte(uid))
	return fmt.Sprintf("tongctl-relay-%x", hash[:12])
}

// 일반 사용자 키 및 기존 ~/.ssh 설정을 읽거나 변경하지 않는다.
func relayDir(uid, domain string) (string, error) {
	root, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(root) || !initNames.MatchString(uid) || !wizardDomain(domain) {
		return "", errors.New("통문 전용 SSH 폴더를 확인할 수 없습니다")
	}
	dir := filepath.Join(root, "tongctl", relayID(uid), domain)
	if strings.ContainsAny(dir, "\r\n\t \"'\\%$") || os.MkdirAll(dir, 0700) != nil {
		return "", errors.New("통문 전용 SSH 폴더를 만들 수 없습니다. 공백이나 특수 문자가 없는 개인 설정 경로를 사용하세요")
	}
	real, e := filepath.EvalSymlinks(dir)
	info, err := os.Lstat(dir)
	if e != nil || real != dir || err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", errors.New("통문 전용 SSH 폴더는 사용자 전용 일반 디렉터리(0700)여야 합니다")
	}
	return dir, nil
}

func relayPublicKey(uid, domain string) (string, error) {
	dir, err := relayDir(uid, domain)
	if err != nil {
		return "", err
	}
	return relayKeyAt(filepath.Join(dir, "identity"), func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "ssh-keygen", args...).Output()
	})
}

func relayKeyAt(path string, run func(...string) ([]byte, error)) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, e := os.Lstat(path + ".pub"); !errors.Is(e, os.ErrNotExist) {
			return "", errors.New("기존 SSH 공개키만 남아 있습니다. 전용 키 쌍을 확인하세요")
		}
		if _, e := run("-q", "-t", "ed25519", "-N", "", "-C", "tongmun-relay", "-f", path); e != nil {
			return "", errors.New("전용 키 생성 실패. OpenSSH 클라이언트와 ssh-keygen 설치를 확인하세요")
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return "", errors.New("통문 전용 SSH 개인 키는 일반 파일(0600)이어야 합니다")
	}
	raw, err := run("-y", "-P", "", "-f", path)
	pub := strings.TrimSuffix(strings.TrimSpace(string(raw)), " tongmun-relay")
	if err != nil || !relayKeyOK(pub) {
		return "", errors.New("전용 SSH 공개키를 확인하지 못했습니다. 기존 키를 보존합니다")
	}
	return pub, nil
}

const relayMarker = "TONGMUN_HOST_ED25519="

func relayHostKnown(uid, domain, instance string) bool {
	dir, err := relayDir(uid, domain)
	if err != nil {
		return false
	}
	_, err = relayHostPin(dir, instance, "")
	return err == nil
}

// 인스턴스 ID를 AWS가 돌려준 콘솔 출력에 결합한다. SSH 최초 접속 시
// 네트워크에서 제시하는 키를 신뢰하지 않으며 같은 ID의 키 변경을 거부한다.
func relayHostPin(dir, instance, console string) (string, error) {
	bad := errors.New("신뢰할 인스턴스 콘솔 호스트 키가 없거나 기존 지문과 다릅니다. AWS 콘솔과 인스턴스 식별자를 확인하세요")
	if !relayInstanceID.MatchString(instance) || len(console) > 1<<20 {
		return "", bad
	}
	path := filepath.Join(dir, instance+".hosts")
	info, err := os.Lstat(path)
	var known string
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 512 {
			return "", bad
		}
		raw, e := os.ReadFile(path)
		if e != nil {
			return "", bad
		}
		known = strings.TrimSuffix(strings.TrimPrefix(string(raw), instance+" "), "\n")
		if !relayKeyOK(known) || string(raw) != instance+" "+known+"\n" {
			return "", bad
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", bad
	}
	if !strings.Contains(console, relayMarker) {
		if decoded, e := base64.StdEncoding.DecodeString(strings.TrimSpace(console)); e == nil {
			console = string(decoded)
		}
	}
	found := ""
	for _, line := range strings.Split(console, "\n") {
		if !strings.Contains(line, relayMarker) {
			continue
		}
		value, ok := strings.CutPrefix(strings.TrimSpace(line), relayMarker)
		if !ok || !relayKeyOK(value) || found != "" && found != value {
			return "", bad
		}
		found = value
	}
	if known != "" {
		if found != "" && known != found {
			return "", bad
		}
		return path, nil
	}
	if found == "" {
		return "", bad
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return "", bad
	}
	_, e = f.WriteString(instance + " " + found + "\n")
	if f.Close() != nil || e != nil {
		return "", bad
	}
	return path, nil
}
