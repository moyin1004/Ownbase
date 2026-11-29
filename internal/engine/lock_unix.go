//go:build darwin || linux || freebsd

package engine

import (
	"fmt"
	"os"
	"syscall"
)

func lockWorkspace(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("数据目录已由另一个 Ownbase 进程打开: %w", err)
	}
	return f.Close, nil
}
