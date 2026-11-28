package aria2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

// Write the validator before publishing the piece. A checkpoint is reusable
// only when the data file exists. Older checkpoints may have no validator.
func savePieceVersion(name string, version domain.SourceVersion) error {
	path := name + ".version"
	if !version.Verified() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	version.Resource = "" // Use the original URL from the saved plan when checking redirects.
	b, err := json.Marshal(version)
	if err != nil {
		return err
	}
	return persistence.WriteAtomic(path, b)
}

func verifyManifest(ctx context.Context, client *http.Client, m domain.MediaManifest) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := openMediaSource(ctx, client, m.Resource)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(resp.Body, (2<<20)+1)); err != nil {
		if connectionInterrupted(err) {
			return err
		}
		return application.Wrap(application.ErrVideoSource, err)
	}
	if m.Changed(responseVersion(resp)) || hex.EncodeToString(hash.Sum(nil)) != m.SHA256 {
		return domain.ErrorCode(domain.SourceChanged)
	}
	return nil
}

func verifyPiece(ctx context.Context, client *http.Client, v domain.SourceVersion) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, v.Resource, nil)
		if err != nil {
			return application.ErrVideoSource
		}
		key, value, _ := strings.Cut(conditionalHeader(v), ": ")
		req.Header.Set(key, value)
		if method == http.MethodGet {
			req.Header.Set("Range", "bytes=0-0")
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusMethodNotAllowed, http.StatusNotImplemented, http.StatusForbidden:
			if method == http.MethodHead {
				continue
			}
		case http.StatusPreconditionFailed:
			// Some servers omit the representation's ETag on HEAD and reject
			// the precondition even though a conditional GET still succeeds.
			if method == http.MethodHead {
				continue
			}
			return domain.ErrorCode(domain.SourceChanged)
		case http.StatusOK, http.StatusPartialContent:
			current := responseVersion(resp)
			if v.Changed(current) {
				return domain.ErrorCode(domain.SourceChanged)
			}
			if v.ETag != "" && current.ETag == "" || v.LastModified != "" && current.LastModified == "" {
				if method == http.MethodHead {
					continue
				}
				return domain.ErrorCode(domain.CheckpointUnverified)
			}
			return nil
		}
		return mediaStatusError(resp.StatusCode)
	}
	return application.ErrVideoSource
}

func (p *mediaPieces) verifyResume(ctx context.Context, client *http.Client, plan *application.MediaPlan, track, part int) error {
	for _, m := range plan.Manifests {
		if err := verifyManifest(ctx, client, m); err != nil {
			return err
		}
	}
	var checks []domain.SourceVersion
	for i, urls := range plan.Tracks[:track+1] {
		if i == track {
			urls = urls[:part]
		}
		for k, address := range urls {
			if err := ctx.Err(); err != nil {
				return err
			}
			b, err := os.ReadFile(p.path(i, k) + ".version")
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return downloadDirectoryError(err)
			}
			var v domain.SourceVersion
			if json.Unmarshal(b, &v) != nil || !v.Verified() {
				return domain.ErrorCode(domain.CheckpointUnverified)
			}
			v.Resource = address
			checks = append(checks, v)
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan domain.SourceVersion, len(checks))
	for _, v := range checks {
		jobs <- v
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(6, len(checks)) {
		workers.Go(func() {
			for v := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := verifyPiece(ctx, client, v); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	workers.Wait()
	return context.Cause(ctx)
}
