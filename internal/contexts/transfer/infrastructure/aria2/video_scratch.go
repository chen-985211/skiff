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
	id, err := fileIdentity(j.spec.Directory)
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

func readTargetScratch(cache string) (targetScratch, error) {
	var s targetScratch
	data, err := os.ReadFile(filepath.Join(cache, "scratch.json"))
	if err != nil {
		return s, err
	}
	if json.Unmarshal(data, &s) != nil || !filepath.IsAbs(s.Directory) || !receiptName(s.Token) || strings.ContainsAny(s.Token, "/\\\\") {
		return s, fs.ErrInvalid
	}
	return s, nil
}

func cleanTargetScratch(cache string, extras ...string) error {
	s, err := readTargetScratch(cache)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.remove(extras); err != nil {
		return err
	}
	return os.Remove(filepath.Join(cache, "scratch.json"))
}

func (s targetScratch) remove(extras []string) error {
	id, err := fileIdentity(s.Directory)
	if err != nil {
		return err
	}
	unavailable := &os.PathError{Op: "locate original scratch directory", Path: s.Directory, Err: fs.ErrNotExist}
	if s.DirectoryID != "" && id != s.DirectoryID {
		return unavailable
	}
	dir := filepath.Join(s.Directory, ".skiff-work-"+s.Token)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if s.DirectoryID == "" {
			// A legacy journal cannot distinguish a missing spool from an empty mount point.
			return unavailable
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	owner, err := root.ReadFile("owner")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(owner) != s.Token {
		return nil
	}
	for _, name := range append(extras, "payload") {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := root.Remove("owner"); err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || len(entries) > 0 {
		return err
	}
	// Windows cannot remove the directory while our root handle is open.
	if err := root.Close(); err != nil {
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
