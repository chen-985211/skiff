package aria2

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"strings"
)

// A mux may exceed the free space on the cache volume. Keep it beside its
// destination and durably record ownership before the first output byte.
type targetScratch struct{ Directory, DirectoryID, Token string }

func createTargetScratch(j *mediaJob) (*os.File, error) {
	id, err := directoryIdentity(j.spec.Directory)
	if err != nil {
		return nil, err
	}
	s := targetScratch{Directory: j.spec.Directory, DirectoryID: id, Token: rand.Text()}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if err := persistence.WriteAtomic(filepath.Join(j.dir, "scratch.json"), data); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.Directory, ".skiff-work-"+s.Token)
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	if err := persistence.WriteAtomic(filepath.Join(dir, "owner"), []byte(s.Token)); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, "payload"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func cleanTargetScratch(cache string) error {
	journal := filepath.Join(cache, "scratch.json")
	data, err := os.ReadFile(journal)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var s targetScratch
	if json.Unmarshal(data, &s) != nil || !filepath.IsAbs(s.Directory) || !receiptName(s.Token) || strings.ContainsAny(s.Token, "/\\") {
		return fs.ErrInvalid
	}
	if err := s.remove(); err != nil {
		return err
	}
	return os.Remove(journal)
}

func (s targetScratch) remove() error {
	id, err := directoryIdentity(s.Directory)
	if err != nil {
		return err
	}
	var changed error
	if id != s.DirectoryID {
		changed = &os.PathError{Op: "locate original scratch directory", Path: s.Directory, Err: fs.ErrNotExist}
	}
	dir := filepath.Join(s.Directory, ".skiff-work-"+s.Token)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// An empty mount point does not prove the original spool is gone.
		return changed
	}
	// Older journals identify an existing scratch directory solely by its token.
	if s.DirectoryID == "" {
		changed = nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return changed
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	owner, err := root.ReadFile("owner")
	if errors.Is(err, fs.ErrNotExist) {
		return changed
	}
	if err != nil {
		return err
	}
	if string(owner) != s.Token {
		return changed
	}
	if err := root.Remove("payload"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.Remove("owner"); err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || len(entries) > 0 {
		return err
	}
	now, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !os.SameFile(info, now) {
		return nil
	}
	return os.Remove(dir)
}
