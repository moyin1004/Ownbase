//go:build !darwin && !linux && !freebsd

package engine

import "fmt"

func lockWorkspace(string) (func() error, error) {
	return nil, fmt.Errorf("当前版本仅支持 macOS / Linux / FreeBSD 的工作区文件锁")
}
