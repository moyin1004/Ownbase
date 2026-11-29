//go:build !darwin && !linux

package localfs

import "errors"

func Publish(_, _ string) error {
	return errors.New("此平台尚不支持独占发布工作区")
}
