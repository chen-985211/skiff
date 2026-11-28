package aria2

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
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
