package persistence

import (
	"errors"
	"io"
	"os"
)

// CopyNewFile exclusively creates the destination for filesystems without an atomic move or hard links.
func CopyNewFile(dest string, source io.Reader) error {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	created, err := out.Stat()
	if err != nil {
		out.Close()
		return err
	}
	_, err = io.Copy(out, source)
	err = errors.Join(err, out.Sync(), out.Close())
	if err != nil {
		if current, statErr := os.Lstat(dest); statErr == nil && os.SameFile(created, current) {
			_ = os.Remove(dest)
		}
	}
	return err
}
