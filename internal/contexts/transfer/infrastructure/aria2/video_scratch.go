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
type targetScratch struct{ Directory, Token string }

func createTargetScratch(j *mediaJob) (*os.File, error) {
	s := targetScratch{Directory: j.spec.Directory, Token: rand.Text()}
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
	if _, err := os.Stat(s.Directory); err != nil {
		return err
	}
	if err := s.remove(); err != nil {
		return err
	}
	return os.Remove(journal)
}

func (s targetScratch) remove() error {
	dir := filepath.Join(s.Directory, ".skiff-work-"+s.Token)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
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
