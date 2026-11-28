package aria2

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
)

// The temporary file and destination share a directory. Prefer an exclusive
// rename so even large files need no extra free space on exFAT. Older file
// servers may only support hard links or exclusive creation.
func publishNewFile(ctx context.Context, src, dest string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := renameNew(src, dest); err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Link(src, dest); err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, cancellableReader{in, ctx})
	err = errors.Join(err, out.Sync(), out.Close())
	if err != nil {
		_ = os.Remove(dest)
	}
	return err
}
