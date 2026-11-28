package aria2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"io/fs"
	"os"
	"skiff/internal/contexts/transfer/application"

	"skiff/internal/contexts/transfer/infrastructure/persistence"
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
	return persistence.CopyNewFile(dest, cancellableReader{in, ctx})
}

type publicationIntent struct {
	Name   string
	Size   int64
	SHA256 string
}

func hashOutput(ctx context.Context, path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, cancellableReader{f, ctx})
	return hex.EncodeToString(hash.Sum(nil)), size, err
}

func recordOutput(j *mediaJob, path string) (string, error) {
	if err := persistence.WriteAtomic(filepath.Join(j.dir, "output"), []byte(filepath.Base(path))); err != nil {
		return "", downloadDirectoryError(err)
	}
	_ = os.Remove(filepath.Join(j.dir, "publishing.json"))
	return path, nil
}

// Exclusive publication and the cache receipt can live on different volumes.
// Reconcile a previous attempt before invoking FFmpeg or reassembling captions.
func recoverPublishedMedia(ctx context.Context, j *mediaJob) (string, error) {
	data, err := os.ReadFile(filepath.Join(j.dir, "publishing.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	var intent publicationIntent
	if json.Unmarshal(data, &intent) != nil || !filepath.IsLocal(intent.Name) || filepath.Base(intent.Name) != intent.Name || intent.Name == "." {
		return "", application.ErrVideoMerge
	}
	dest := filepath.Join(j.spec.Directory, intent.Name)
	candidate, err := os.Lstat(dest)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if !candidate.Mode().IsRegular() || candidate.Size() != intent.Size {
		return "", nil
	}
	digest, _, err := hashOutput(ctx, dest)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	now, err := os.Lstat(dest)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if digest != intent.SHA256 || !os.SameFile(candidate, now) {
		return "", nil
	}
	return recordOutput(j, dest)
}

func publishMediaOutput(ctx context.Context, j *mediaJob, tmp string) (string, error) {
	digest, size, err := hashOutput(ctx, tmp)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	base := filepath.Join(j.spec.Directory, j.spec.OutputName)
	ext := filepath.Ext(base)
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		out := base
		if i > 0 {
			out = fmt.Sprintf("%s.%d%s", strings.TrimSuffix(base, ext), i, ext)
		}
		if _, err := os.Lstat(out); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", downloadDirectoryError(err)
		}
		intent, err := json.Marshal(publicationIntent{Name: filepath.Base(out), Size: size, SHA256: digest})
		if err != nil {
			return "", application.Wrap(application.ErrVideoMerge, err)
		}
		if err = persistence.WriteAtomic(filepath.Join(j.dir, "publishing.json"), intent); err != nil {
			return "", downloadDirectoryError(err)
		}
		if err = publishNewFile(ctx, tmp, out); errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return "", downloadDirectoryError(err)
		}
		return recordOutput(j, out)
	}
}
