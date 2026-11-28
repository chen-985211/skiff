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
	if _, err = io.Copy(out, source); err != nil {
		// This portable fallback cannot unlink by handle. A pathname may
		// already belong to another writer, even immediately after Lstat.
		return errors.Join(err, out.Close())
	}
	err = out.Sync()
	// Some filesystems (including exFAT) assign the stable file identity
	// only after allocating the first cluster. Inspect the written handle.
	created, identityErr := out.Stat()
	err = errors.Join(err, identityErr, out.Close())
	if err != nil {
		return err
	}
	current, statErr := os.Lstat(dest)
	if statErr == nil && os.SameFile(created, current) {
		return nil
	}
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	// The copied bytes no longer live at dest. Let the publisher reserve a fresh name.
	return &os.PathError{Op: "publish", Path: dest, Err: os.ErrExist}
}
