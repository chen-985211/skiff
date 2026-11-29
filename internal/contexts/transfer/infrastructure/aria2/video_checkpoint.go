package aria2

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
)

// A response with no declared length can finish without an aria2 control
// file. Save the engine's terminal result before shutdown discards it.
func (c *Client) saveUnpolledDirectVideos(ctx context.Context) error {
	c.media.mu.Lock()
	defer c.media.mu.Unlock()
	pending := make(map[string]*mediaJob)
	for id, j := range c.media.jobs {
		if j.spec.DirectVideo && j.result == nil && !j.checking && j.done == nil {
			pending[id] = j
		}
	}
	if len(pending) == 0 {
		return nil
	}
	var stopped []ariaTask
	if err := c.call(ctx, "aria2.tellStopped", []any{0, 10000, []string{"gid", "status", "files"}}, &stopped); err != nil {
		return err
	}
	for _, task := range stopped {
		j := pending[task.GID]
		if j == nil || task.Status != "complete" || len(task.Files) != 1 {
			continue
		}
		path, err := j.ownedVideoInput()
		if err != nil {
			return downloadDirectoryError(err)
		}
		if path != "" && path == filepath.FromSlash(task.Files[0].Path) {
			if _, err := mediaInputReady(j.dir, true); err != nil {
				return downloadDirectoryError(err)
			}
		}
	}
	return nil
}

// Read only a finished v1 HTTP control file from the verified private attempt.
// aria2 resumes partial and unfamiliar formats itself. The payload's size
// alone cannot distinguish a preallocated file from a complete download.
// https://aria2.github.io/manual/en/html/technical-notes.html#control-file-aria2-format
func completeVideoCheckpoint(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	f, err := os.Open(path + ".aria2")
	if err != nil {
		return false, err
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	var header struct {
		Version                      uint16
		Extension, HashLength, Piece uint32
		Total, Uploaded              uint64
		BitfieldLength               uint32
	}
	if err := binary.Read(reader, binary.BigEndian, &header); err != nil {
		return false, incompleteControl(err)
	}
	if header.Version != 1 || header.Extension != 0 || header.HashLength != 0 || header.Piece == 0 ||
		!info.Mode().IsRegular() || info.Size() <= 0 || uint64(info.Size()) != header.Total {
		return false, nil
	}
	pieces := 1 + (header.Total-1)/uint64(header.Piece)
	if (pieces+7)/8 != uint64(header.BitfieldLength) {
		return false, nil
	}
	for pieces > 0 {
		bits := min(pieces, 8)
		b, err := reader.ReadByte()
		if err != nil {
			return false, incompleteControl(err)
		}
		if b != byte(0xff<<(8-bits)) {
			return false, nil
		}
		pieces -= bits
	}
	var inFlight uint32
	if err := binary.Read(reader, binary.BigEndian, &inFlight); err != nil {
		return false, incompleteControl(err)
	}
	return inFlight == 0, nil
}

func incompleteControl(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return nil
	}
	return err
}
