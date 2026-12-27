//go:build (linux && !android) || (darwin && !ios)

package main

import (
	"io"
	"os"
	"syscall"
)

const maxSelectorBytes = 64 << 10

func checkTargetFile(path string) scanRefusal {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() > maxSelectorBytes {
		return invalidSelector
	}
	return checkTargetFileAfterLstat(path, before)
}

// The final component may change after Lstat. Never wait for a FIFO writer
// or follow a substituted symlink, even if it points at the original inode.
func checkTargetFileAfterLstat(path string, before os.FileInfo) scanRefusal {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return invalidSelector
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(before, info) || info.Size() != before.Size() {
		return invalidSelector
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSelectorBytes+1))
	if err != nil || len(data) > maxSelectorBytes || int64(len(data)) != info.Size() {
		return invalidSelector
	}
	return checkTargetData(data)
}
