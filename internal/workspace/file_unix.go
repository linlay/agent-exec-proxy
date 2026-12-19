//go:build unix

package workspace

import (
	"os"
	"syscall"
)

// A concurrent replacement with a FIFO must not block the Link reader.
const readFlags = os.O_RDONLY | syscall.O_NONBLOCK

func singleLink(_ *os.File, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}

func isReparseOrSymlink(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}
