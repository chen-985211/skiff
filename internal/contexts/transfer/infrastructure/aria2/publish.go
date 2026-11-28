package aria2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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
	return linkOrCopyNew(ctx, src, dest)
}

func linkOrCopyNew(ctx context.Context, src, dest string) error {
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

func (intent publicationIntent) save(dir, receipt string) error {
	data, err := json.Marshal(intent)
	if err != nil {
		return application.Wrap(application.ErrVideoMerge, err)
	}
	if err := persistence.WriteAtomic(filepath.Join(dir, receipt), data); err != nil {
		return downloadDirectoryError(err)
	}
	return nil
}

func (intent publicationIntent) confirm(j *mediaJob) (string, error) {
	path := filepath.Join(j.spec.Directory, intent.Name)
	flags := os.O_RDONLY
	if runtime.GOOS == "windows" {
		flags = os.O_RDWR
	}
	published, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if err := errors.Join(published.Sync(), published.Close()); err != nil {
		return "", downloadDirectoryError(err)
	}
	if err := persistence.SyncDirectory(j.spec.Directory); err != nil {
		return "", downloadDirectoryError(err)
	}

	if err := intent.save(j.dir, "output"); err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(j.dir, "publishing.json"))
	return path, nil
}

func receiptName(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && name != "."
}

// A missing destination directory can be a disconnected volume. Keep the task's
// pieces until the intended directory is available again.
func (intent publicationIntent) match(ctx context.Context, dir string) (string, error) {
	digest, err := hex.DecodeString(intent.SHA256)
	if !receiptName(intent.Name) || err != nil || len(digest) != sha256.Size || intent.Size < 0 {
		return "", application.ErrVideoMerge
	}
	directory, err := os.Stat(dir)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if !directory.IsDir() {
		return "", application.ErrDirectoryUnavailable
	}
	dest := filepath.Join(dir, intent.Name)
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
	actual, _, err := hashOutput(ctx, dest)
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
	if actual != intent.SHA256 || !os.SameFile(candidate, now) {
		return "", nil
	}
	return dest, nil
}

func readOutputReceipt(j *mediaJob) (*publicationIntent, error) {
	path := filepath.Join(j.dir, "output")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, downloadDirectoryError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, downloadDirectoryError(err)
	}
	var intent publicationIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		// Old receipts have only a name. Reassemble the cached output to verify its bytes.
		if !receiptName(string(data)) {
			return nil, application.ErrVideoMerge
		}
		j.legacyOutput = string(data)
		if _, err := os.Stat(j.spec.Directory); err != nil {
			return nil, downloadDirectoryError(err)
		}
		return nil, nil
	}
	if _, err := os.Stat(j.spec.Directory); err != nil {
		return nil, downloadDirectoryError(err)
	}
	return &intent, nil
}

// Exclusive publication and the queue receipt can live on different volumes.
func recoverPublishedMedia(ctx context.Context, j *mediaJob) (string, error) {
	data, err := os.ReadFile(filepath.Join(j.dir, "publishing.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	var intent publicationIntent
	if json.Unmarshal(data, &intent) != nil {
		return "", application.ErrVideoMerge
	}
	dest, err := intent.match(ctx, j.spec.Directory)
	if err != nil || dest == "" {
		return "", err
	}
	return intent.confirm(j)
}

func publishMediaOutput(ctx context.Context, j *mediaJob, tmp string) (string, error) {
	digest, size, err := hashOutput(ctx, tmp)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	intent := publicationIntent{Size: size, SHA256: digest}
	if j.legacyOutput != "" {
		intent.Name = j.legacyOutput
		if path, err := intent.match(ctx, j.spec.Directory); err != nil {
			return "", err
		} else if path != "" {
			return intent.confirm(j)
		}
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
		taken, err := mediaNameOccupied(out, *j.subtitleSuffixes.Load(), true)
		if err != nil {
			return "", downloadDirectoryError(err)
		}
		if taken {
			continue
		}
		intent.Name = filepath.Base(out)
		if err = intent.save(j.dir, "publishing.json"); err != nil {
			return "", err
		}
		if j.spec.DirectVideo {
			err = j.moveDirectVideo(ctx, tmp, out)
		} else {
			err = publishNewFile(ctx, tmp, out)
		}
		if errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return "", downloadDirectoryError(err)
		}
		return intent.confirm(j)
	}
}

func mediaNameOccupied(path string, suffixes []string, includeMedia bool) (bool, error) {
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	var candidates []string
	if includeMedia {
		candidates = append(candidates, path)
	}
	for _, suffix := range suffixes {
		if !strings.HasPrefix(suffix, ".") || strings.ContainsAny(suffix, "/\\") {
			return false, fs.ErrInvalid
		}
		candidates = append(candidates, stem+suffix)
	}
	for _, name := range candidates {
		for _, file := range []string{name, name + ".aria2"} {
			if _, err := os.Lstat(file); err == nil {
				return true, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
	}
	return false, nil
}
