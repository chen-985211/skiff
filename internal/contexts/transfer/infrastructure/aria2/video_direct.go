package aria2

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

const directInputJournal = "direct-input.json"

// aria2 writes direct videos at the requested destination, including pre-existing
// resumable downloads. Only a late sidecar collision requires a second name.
type directVideoInput struct {
	Directory, Name, FileID, DirectoryID string
	Size, Modified                       int64
}

func identifyVideo(dir, name string) (directVideoInput, error) {
	if !filepath.IsAbs(dir) || !receiptName(name) {
		return directVideoInput{}, fs.ErrInvalid
	}
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return directVideoInput{}, err
	}
	if !info.Mode().IsRegular() {
		return directVideoInput{}, fs.ErrInvalid
	}
	id, err := fileIdentity(path)
	if err != nil {
		return directVideoInput{}, err
	}
	volume, err := fileIdentity(dir)
	if err != nil {
		return directVideoInput{}, err
	}
	return directVideoInput{Directory: dir, Name: name, FileID: id, DirectoryID: volume, Size: info.Size(), Modified: info.ModTime().UnixNano()}, nil
}

func loadDirectInput(dir string) (directVideoInput, error) {
	var input directVideoInput
	data, err := os.ReadFile(filepath.Join(dir, directInputJournal))
	if err != nil {
		return input, err
	}
	if err := json.Unmarshal(data, &input); err != nil {
		return input, err
	}
	if !filepath.IsAbs(input.Directory) || !receiptName(input.Name) || input.FileID == "" || input.DirectoryID == "" {
		return input, fs.ErrInvalid
	}
	return input, nil
}

// Pass ordinary transfers straight through, preserving their actual public
// checkpoint paths. Journal the engine's completed file before choosing a new name.
func (j *mediaJob) observeDirectVideo(o application.Observation) (bool, error) {
	if _, err := os.Stat(filepath.Join(j.dir, directInputJournal)); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, downloadDirectoryError(err)
	}
	if o.Status != "complete" {
		return true, nil
	}
	if filepath.Dir(o.Path) != j.spec.Directory {
		return false, application.ErrDirectoryUnavailable
	}
	taken, err := mediaNameOccupied(o.Path, *j.subtitleSuffixes.Load(), false)
	if err != nil {
		return false, downloadDirectoryError(err)
	}
	if !taken {
		j.result = mediaComplete(o.ID, o.Path)
		return false, nil
	}
	input, err := identifyVideo(j.spec.Directory, filepath.Base(o.Path))
	if err != nil {
		return false, downloadDirectoryError(err)
	}
	data, err := json.Marshal(input)
	if err == nil {
		err = persistence.WriteAtomic(filepath.Join(j.dir, directInputJournal), data)
	}
	if err != nil {
		return false, downloadDirectoryError(err)
	}
	return false, nil
}

// A missing or changed input on the original volume can be downloaded again.
// An offline volume leaves the journal in place for a later retry.
func (j *mediaJob) originalDirectVideo() (string, error) {
	input, err := loadDirectInput(j.dir)
	if err != nil {
		return "", err
	}
	volume, err := fileIdentity(j.spec.Directory)
	if err != nil {
		return "", err
	}
	if input.Directory != j.spec.Directory || input.DirectoryID != volume {
		return "", fs.ErrInvalid
	}
	owned, err := j.ownedVideoInput()
	if err != nil {
		return "", err
	}
	if owned != "" {
		file, err := os.Lstat(owned)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err == nil && file.Mode().IsRegular() && file.Size() == input.Size {
			id, err := fileIdentity(owned)
			if err != nil {
				return "", err
			}
			if id == input.FileID {
				return owned, nil
			}
		}
	}
	current, err := identifyVideo(input.Directory, input.Name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) || err == nil && input != current {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(input.Directory, input.Name), nil
}

func publishDirectVideo(ctx context.Context, j *mediaJob) (string, error) {
	src, err := j.originalDirectVideo()
	if err != nil {
		return "", downloadDirectoryError(err)
	}
	if src == "" {
		if err := clearDirectPublication(j.dir); err != nil {
			return "", downloadDirectoryError(err)
		}
		return "", application.ErrDirectoryUnavailable
	}
	return publishMediaOutput(ctx, j, src)
}

func (j *mediaJob) moveDirectVideo(ctx context.Context, src, dest string) error {
	original, err := j.originalDirectVideo()
	if err != nil {
		return err
	}
	if original != src {
		return fs.ErrInvalid
	}
	// Reuse the completed aria2 file on the destination filesystem. No public
	// pathname is unlinked during queue acknowledgement or task removal.
	if err := renameNew(src, dest); err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	owned, err := j.ensureVideoInput()
	if err != nil {
		return err
	}
	if src != owned {
		// An ordinary rename is safe inside the task's private directory.
		// A later hard-link or copy fallback can leave only a private duplicate.
		if err := os.Rename(src, owned); err != nil {
			return err
		}
		if err := errors.Join(persistence.SyncDirectory(filepath.Dir(owned)), persistence.SyncDirectory(filepath.Dir(src))); err != nil {
			return err
		}
	}
	return publishNewFile(ctx, owned, dest)
}

// Called only after the receipt verifier proved the public output is absent
// or changed. Release a stale stopped GID before re-enqueuing missing bytes.
func (c *Client) recoverDirectInput(ctx context.Context, j *mediaJob) error {
	src, err := j.originalDirectVideo()
	if err != nil {
		return downloadDirectoryError(err)
	}
	if src != "" {
		return nil
	}
	if err := c.call(ctx, "aria2.removeDownloadResult", []any{j.spec.ID}, nil); err != nil && !missingGID(err, j.spec.ID) {
		return err
	}
	if err := clearDirectPublication(j.dir); err != nil {
		return downloadDirectoryError(err)
	}
	return nil
}
