//go:build darwin

package localfs

import "golang.org/x/sys/unix"

func Publish(stage, destination string) error {
	return unix.RenamexNp(stage, destination, unix.RENAME_EXCL)
}
