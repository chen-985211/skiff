package aria2

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

// Replace the immutable list read by the publisher when it chooses a group name.
func (c *Client) SetSubtitleSuffixes(id, dir string, suffixes []string) {
	c.media.mu.Lock()
	defer c.media.mu.Unlock()
	if owner := c.media.jobs[id]; owner != nil && owner.spec.Directory == dir {
		owner.subtitleSuffixes.Store(&suffixes)
	}
}

// Owner downloads and sidecars can run concurrently; only publication needs
// the movie's final stem. A receipt check already in flight gets the next poll.
func (c *Client) BindSubtitleName(id, name string) {
	c.media.mu.Lock()
	defer c.media.mu.Unlock()
	if j := c.media.jobs[id]; j != nil && j.awaitingName && !j.checking {
		j.spec.OutputName = name
		j.awaitingName = false
	}
}

// The queue records the new attempt before touching the engine. Invalidate
// previous publication metadata before acknowledging that attempt in the cache.
// Repeating after a crash leaves the separately named partial inputs intact.
func selectDirectAttempt(cache, attempt string) error {
	if attempt == "" {
		return nil
	}
	marker := filepath.Join(cache, "direct-attempt")
	current, err := os.ReadFile(marker)
	if err == nil && string(current) == attempt {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := clearDirectPublication(cache); err != nil {
		return err
	}
	return persistence.WriteAtomic(marker, []byte(attempt))
}

func clearDirectPublication(cache string) error {
	for _, name := range []string{"ready", "output", "publishing.json", "acknowledged", directInputJournal} {
		if err := os.Remove(filepath.Join(cache, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func directCaptionPath(cache, attempt string) string {
	if attempt == "" {
		return filepath.Join(cache, "subtitle-source")
	}
	return filepath.Join(cache, "subtitle-restarts", fmt.Sprintf("%x", sha256.Sum256([]byte(attempt))))
}

func publishDirectSubtitle(ctx context.Context, j *mediaJob) (string, error) {
	src, err := os.Open(directCaptionPath(j.dir, j.spec.DirectAttempt))
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	defer src.Close()
	if err := os.MkdirAll(j.spec.Directory, 0755); err != nil {
		return "", downloadDirectoryError(err)
	}
	tmp, err := createTargetScratch(j)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	defer cleanTargetScratch(j.dir)
	_, err = io.Copy(tmp, cancellableReader{src, ctx})
	if err := errors.Join(err, tmp.Close()); err != nil {
		return "", downloadDirectoryError(err)
	}
	return publishMediaOutput(ctx, j, tmp.Name())
}

// Releases predating direct-attempt already used a distinct input for each
// restarted caption. A receipt is eligible only if that exact input completed.
func legacySubtitleReceipt(j *mediaJob) (*publicationIntent, error) {
	if j.spec.DirectAttempt == "" || j.spec.SubtitleOwnerID == "" || j.spec.Media != nil {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(j.dir, "direct-attempt")); !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	src := directCaptionPath(j.dir, j.spec.DirectAttempt)
	if _, err := os.Stat(src + ".aria2"); !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	file, err := os.Lstat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !file.Mode().IsRegular() {
		return nil, nil
	}
	for _, key := range []string{"output", "publishing.json"} {
		data, err := os.ReadFile(filepath.Join(j.dir, key))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var receipt publicationIntent
		if json.Unmarshal(data, &receipt) == nil && receiptName(receipt.Name) && receipt.Size == file.Size() {
			return &receipt, nil
		}
	}
	return nil, nil
}

// Hashing stays inside the bounded receipt worker. Equal lengths or matching
// public names alone cannot identify which attempt produced a subtitle.
func (j *mediaJob) adoptSubtitleReceipt(ctx context.Context, receipt publicationIntent) (string, error) {
	digest, size, err := hashOutput(ctx, directCaptionPath(j.dir, j.spec.DirectAttempt))
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if digest != receipt.SHA256 || size != receipt.Size {
		if err := selectDirectAttempt(j.dir, j.spec.DirectAttempt); err != nil {
			return "", downloadDirectoryError(err)
		}
		return "", nil
	}
	if _, err := mediaInputReady(j.dir, true); err != nil {
		return "", downloadDirectoryError(err)
	}
	if err := persistence.WriteAtomic(filepath.Join(j.dir, "direct-attempt"), []byte(j.spec.DirectAttempt)); err != nil {
		return "", downloadDirectoryError(err)
	}
	path, err := receipt.match(ctx, j.spec.Directory)
	if err != nil || path == "" {
		return path, err
	}
	return receipt.confirm(j)
}
