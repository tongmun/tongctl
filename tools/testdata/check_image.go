package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"tongctl/pkg/desk"
)

func main() {
	for _, dir := range os.Args[1:] {
		read := func(name string) []byte {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				panic(err)
			}
			return data
		}
		var meta struct{ Images []string }
		if json.Unmarshal(read("release.json"), &meta) != nil || len(meta.Images) != 1 {
			panic("통문 이미지 참조 누락")
		}
		file := filepath.Join(dir, "image.tar")
		exe := read("tongmun-linux-amd64")
		if err := desk.VerifyPrivateImage(file, meta.Images[0], exe); err != nil {
			panic(err)
		}
		exe[len(exe)-1] ^= 1
		if desk.VerifyPrivateImage(file, meta.Images[0], exe) == nil {
			panic("다른 바이너리 허용")
		}
	}
}
