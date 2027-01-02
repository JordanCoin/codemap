package scanner

import (
	"os"
	"syscall"
)

// changeTime is when the file's content or metadata last changed. Unlike the
// modification time, a program cannot set it back.
func changeTime(info os.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ctimespec.Nano()
	}
	return 0
}
