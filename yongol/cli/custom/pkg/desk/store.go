package desk

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
)

// 키 파일은 사용자 홈의 .tongmun/credentials.json 하나다. 프로필 이름마다 키 하나를 둔다.
// 리눅스에서는 본인만 읽게(0600) 쓰고, 윈도우에서는 사용자 프로필 폴더의 권한을 따른다.
const (
	storeDir  = ".tongmun"
	storeFile = "credentials.json"
)

var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type profile struct {
	Server string `json:"server"`
	CAFile string `json:"ca_file,omitempty"`
	Name   string `json:"name"`
	Key    string `json:"key"`
}

type credentials struct {
	Profiles map[string]profile `json:"profiles"`
}

func storePath(home string) string { return filepath.Join(home, storeDir, storeFile) }

func pickProfile(name string) (string, error) {
	if name == "" {
		return "default", nil
	}
	if !profileName.MatchString(name) {
		return "", errors.New("프로필 이름은 영문자·숫자·점·밑줄·붙임표 64자 이하여야 합니다")
	}
	return name, nil
}

// loadCredentials는 키 파일을 읽는다. 파일이 없으면 빈 목록을 준다.
func loadCredentials(home string) (credentials, error) {
	c := credentials{Profiles: map[string]profile{}}
	path := storePath(home)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("키 파일을 읽지 못했습니다: %s", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return c, fmt.Errorf("키 파일을 다른 사용자가 읽을 수 있습니다. 본인만 읽게 바꾸세요: chmod 600 %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("키 파일을 읽지 못했습니다: %s", path)
	}
	// 해석 오류의 문구에 파일 내용이 섞이지 않게 원인을 붙이지 않는다.
	if json.Unmarshal(data, &c) != nil {
		return c, fmt.Errorf("키 파일의 형식이 맞지 않습니다: %s", path)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]profile{}
	}
	return c, nil
}

// saveCredentials는 같은 폴더의 임시 파일에 쓴 뒤 이름을 바꿔 넣는다.
func saveCredentials(home string, c credentials) error {
	dir := filepath.Join(home, storeDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("키 폴더를 만들지 못했습니다: %s", dir)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return errors.New("키 파일을 만들지 못했습니다")
	}
	tmp, err := os.CreateTemp(dir, ".credentials-*")
	if err != nil {
		return fmt.Errorf("키 폴더에 쓸 수 없습니다: %s", dir)
	}
	name := tmp.Name()
	fail := func() error {
		tmp.Close()
		os.Remove(name)
		return fmt.Errorf("키 파일을 쓰지 못했습니다: %s", storePath(home))
	}
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			return fail()
		}
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		return fail()
	}
	if err := tmp.Sync(); err != nil {
		return fail()
	}
	if err := tmp.Close(); err != nil {
		return fail()
	}
	if err := os.Rename(name, storePath(home)); err != nil {
		os.Remove(name)
		return fmt.Errorf("키 파일을 쓰지 못했습니다: %s", storePath(home))
	}
	return nil
}

// useProfile은 명령이 쓸 프로필을 키 파일에서 찾는다.
func useProfile(home, name string) (string, profile, error) {
	name, err := pickProfile(name)
	if err != nil {
		return "", profile{}, err
	}
	c, err := loadCredentials(home)
	if err != nil {
		return "", profile{}, err
	}
	p, ok := c.Profiles[name]
	if !ok || p.Key == "" || p.Server == "" {
		return "", profile{}, fmt.Errorf("프로필 %s의 키가 없습니다. 먼저 tongctl login으로 키를 받으세요", name)
	}
	return name, p, nil
}
