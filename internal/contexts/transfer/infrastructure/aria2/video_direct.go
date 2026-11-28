package aria2

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

// Older direct videos recorded a public input here. A private working file
// prevents another program from substituting a file at the intended public name.
const directInputJournal = "direct-input.json"

func (j *mediaJob) directPublicationIntent() (*publicationIntent, error) {
	data, err := os.ReadFile(filepath.Join(j.dir, "publishing.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, downloadDirectoryError(err)
	}
	var intent publicationIntent
	if json.Unmarshal(data, &intent) != nil {
		return nil, application.ErrVideoMerge
	}
	return &intent, nil
}

func (c *Client) prepareDirectVideo(ctx context.Context, j *mediaJob) (bool, error) {
	path, err := j.ownedVideoInput()
	if err != nil {
		return false, downloadDirectoryError(err)
	}
	if _, err := os.Stat(filepath.Join(j.dir, "ready")); err == nil {
		if path != "" {
			if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() {
				return false, nil
			} else if e != nil && !errors.Is(e, fs.ErrNotExist) {
				return false, downloadDirectoryError(e)
			}
		}
		// A pre-upgrade public input has no private proof of ownership.
		if err := clearDirectPublication(j.dir); err != nil {
			return false, downloadDirectoryError(err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, downloadDirectoryError(err)
	}
	path, err = j.ensureVideoInput()
	if err != nil {
		return false, downloadDirectoryError(err)
	}
	// Without the marker the files can be from an interrupted import. With
	// continue=false aria2 needs both a payload and its control file to resume.
	marker := filepath.Join(j.videoInputCache(), "initialized")
	_, err = os.Stat(marker)
	initialized := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, downloadDirectoryError(err)
	}
	var resume bool
	if initialized {
		resume, err = hasVideoCheckpoint(path)
		if err != nil {
			return false, downloadDirectoryError(err)
		}
		if resume {
			complete, err := completeVideoCheckpoint(path)
			if err != nil {
				return false, downloadDirectoryError(err)
			}
			if complete {
				if _, err := mediaInputReady(j.dir, true); err != nil {
					return false, downloadDirectoryError(err)
				}
				return false, nil
			}
		}
	}
	if !resume {
		if err := resetVideoInput(path); err != nil {
			return false, downloadDirectoryError(err)
		}
		j.emptyInput = true
	}
	if !initialized {
		if err := persistence.WriteAtomic(marker, nil); err != nil {
			return false, downloadDirectoryError(err)
		}
	}
	s := j.spec
	s.Directory, s.OutputName = filepath.Dir(path), filepath.Base(path)
	return true, c.enqueueFile(ctx, s)
}

func resetVideoInput(path string) error {
	for _, file := range []string{path, path + ".aria2"} {
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func publishDirectVideo(ctx context.Context, j *mediaJob) (string, error) {
	path, err := j.ownedVideoInput()
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if path == "" {
		return "", application.ErrDirectoryUnavailable
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if !info.Mode().IsRegular() {
		return "", application.ErrDirectoryUnavailable
	}
	return publishMediaOutput(ctx, j, path)
}

// A successful fallback may retain a private hard link, so compare its bytes
// to the receipt before using it to replace a missing or changed public output.
func (c *Client) recoverDirectInput(ctx context.Context, j *mediaJob, receipt publicationIntent) error {
	src, err := j.ownedVideoInput()
	if err != nil {
		return downloadDirectoryError(err)
	}
	if src != "" {
		digest, size, err := hashOutput(ctx, src)
		if err == nil && size == receipt.Size && digest == receipt.SHA256 {
			return nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return downloadDirectoryError(err)
		}
		if err := resetVideoInput(src); err != nil {
			return downloadDirectoryError(err)
		}
	}
	if err := c.call(ctx, "aria2.removeDownloadResult", []any{j.spec.ID}, nil); err != nil && !missingGID(err, j.spec.ID) {
		return err
	}
	if err := clearDirectPublication(j.dir); err != nil {
		return downloadDirectoryError(err)
	}
	return nil
}

func (j *mediaJob) needsLegacyVideoInput() (bool, error) {
	// An HTTP validator identifies the remote version, not the bytes in a public
	// checkpoint. Only import when aria2 can verify the complete private result.
	if j.spec.LegacyVideoPath == "" || j.spec.Digest == "" {
		return false, nil
	}
	if _, err := os.Stat(filepath.Join(j.videoInputCache(), "initialized")); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return hasVideoCheckpoint(j.spec.LegacyVideoPath)
}

func hasVideoCheckpoint(path string) (bool, error) {
	for _, file := range []string{path, path + ".aria2"} {
		info, err := os.Lstat(file)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return false, nil
		}
	}
	return true, nil
}

// Copy a confirmed pre-upgrade checkpoint in the bounded background worker.
// The user's original partial and control file are never moved or modified.
func (j *mediaJob) importLegacyVideo(ctx context.Context) error {
	dst, err := j.ensureVideoInput()
	if err != nil {
		return downloadDirectoryError(err)
	}
	if err := resetVideoInput(dst); err != nil {
		return downloadDirectoryError(err)
	}
	for _, suffix := range []string{"", ".aria2"} {
		src, err := os.Open(j.spec.LegacyVideoPath + suffix)
		if err != nil {
			return downloadDirectoryError(err)
		}
		out, err := os.OpenFile(dst+suffix, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			src.Close()
			return downloadDirectoryError(err)
		}
		_, err = io.Copy(out, cancellableReader{src, ctx})
		if err = errors.Join(err, src.Close(), out.Sync(), out.Close()); err != nil {
			return downloadDirectoryError(err)
		}
	}
	if err := persistence.SyncDirectory(filepath.Dir(dst)); err != nil {
		return downloadDirectoryError(err)
	}
	if err := persistence.WriteAtomic(filepath.Join(j.videoInputCache(), "initialized"), nil); err != nil {
		return downloadDirectoryError(err)
	}
	return nil
}
