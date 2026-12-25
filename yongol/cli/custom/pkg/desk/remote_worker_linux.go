package desk

import (
	"os"
	"syscall"
)

func init() {
	workerOwned = func(info os.FileInfo) bool {
		stat, ok := info.Sys().(*syscall.Stat_t)
		return ok && int(stat.Uid) == os.Getuid()
	}
	if len(os.Args) == 1 && os.Getenv(workerMarker) == "1" {
		_ = os.Unsetenv(workerMarker)
		if workerMain() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
}
