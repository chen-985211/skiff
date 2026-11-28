package aria2

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Each fresh start owns a separate directory on the selected output volume.
func (j *mediaJob) videoInputCache() string {
	return filepath.Join(j.dir, "video-inputs", fmt.Sprintf("%x", sha256.Sum256([]byte(j.spec.DirectAttempt))))
}

func (j *mediaJob) ownedVideoInput() (string, error) {
	s, err := readTargetScratch(j.videoInputCache())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id, err := fileIdentity(j.spec.Directory)
	if err != nil {
		return "", err
	}
	if s.Directory != j.spec.Directory || s.DirectoryID != id {
		return "", fs.ErrInvalid
	}
	work := filepath.Join(s.Directory, ".skiff-work-"+s.Token)
	info, err := os.Lstat(work)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fs.ErrInvalid
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return "", err
	}
	defer root.Close()
	owner, err := root.ReadFile("owner")
	if errors.Is(err, fs.ErrNotExist) {
		// Creation may have stopped between mkdir and the owner write. Allocate
		// a new directory and leave this unverified directory and its contents alone.
		if _, initErr := os.Stat(filepath.Join(j.videoInputCache(), "initialized")); errors.Is(initErr, fs.ErrNotExist) {
			return "", nil
		} else if initErr != nil {
			return "", initErr
		}
	}
	if err != nil {
		return "", err
	}
	if string(owner) != s.Token {
		return "", fs.ErrInvalid
	}
	return filepath.Join(work, "payload"), nil
}

func (j *mediaJob) ensureVideoInput() (string, error) {
	path, err := j.ownedVideoInput()
	if err != nil || path != "" {
		return path, err
	}
	if err := os.MkdirAll(j.spec.Directory, 0755); err != nil {
		return "", err
	}
	cache := j.videoInputCache()
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", err
	}
	f, err := createTargetScratch(&mediaJob{spec: j.spec, dir: cache})
	if err != nil {
		return "", err
	}
	return f.Name(), f.Close()
}

func cleanVideoInputs(cache string) error {
	parent := filepath.Join(cache, "video-inputs")
	attempts, err := os.ReadDir(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, attempt := range attempts {
		if !attempt.IsDir() {
			return fs.ErrInvalid
		}
		if err := cleanTargetScratch(filepath.Join(parent, attempt.Name()), "payload.aria2"); err != nil {
			return err
		}
	}
	return os.RemoveAll(parent)
}
