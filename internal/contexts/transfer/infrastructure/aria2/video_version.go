package aria2

import (
	"bytes"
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

type cachedPieceCheck struct {
	address, path string
	version       domain.SourceVersion
}

const mediaValidationIdle = 10 * time.Second

type validationBody struct {
	io.Reader
	idle *time.Timer
}

func (b validationBody) Read(buf []byte) (int, error) {
	n, err := b.Reader.Read(buf)
	if n > 0 {
		b.idle.Reset(mediaValidationIdle)
	}
	return n, err
}

// Compare actual bytes when metadata cannot establish the cached representation.
func (p cachedPieceCheck) compareContents(ctx context.Context, client *http.Client) error {
	file, err := os.Open(p.path)
	if err != nil {
		return downloadDirectoryError(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return downloadDirectoryError(err)
	}
	local, remote := sha256.New(), sha256.New()
	if _, err := io.Copy(local, cancellableReader{file, ctx}); err != nil {
		return downloadDirectoryError(err)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(mediaValidationIdle, func() { cancel(context.DeadlineExceeded) })
	defer idle.Stop()
	resp, err := openMediaSource(ctx, client, p.address)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	idle.Reset(mediaValidationIdle)
	if resp.ContentLength >= 0 && resp.ContentLength != info.Size() {
		return domain.ErrorCode(domain.SourceChanged)
	}
	n, err := io.Copy(remote, io.LimitReader(validationBody{resp.Body, idle}, info.Size()+1))
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		if connectionInterrupted(err) {
			return err
		}
		return application.Wrap(application.ErrVideoSource, err)
	}
	if n != info.Size() || !bytes.Equal(local.Sum(nil), remote.Sum(nil)) {
		return domain.ErrorCode(domain.SourceChanged)
	}
	if err := savePieceVersion(p.path, responseVersion(resp)); err != nil {
		return downloadDirectoryError(err)
	}
	return nil
}

func (p cachedPieceCheck) verify(ctx context.Context, client *http.Client) error {
	v := p.version
	if !v.Verified() || v.Resource == "" {
		return p.compareContents(ctx, client)
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(probeCtx, method, p.address, nil)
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
			if current.Resource != v.Resource {
				// Entity tags belong to a resource. Rotating CDN links can
				// still be adopted when the actual bytes match our checkpoint.
				return p.compareContents(ctx, client)
			}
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
	var checks []cachedPieceCheck
	for i, urls := range plan.Tracks[:track+1] {
		if i == track {
			urls = urls[:part]
		}
		for k, address := range urls {
			if err := ctx.Err(); err != nil {
				return err
			}
			check := cachedPieceCheck{address: address, path: p.path(i, k)}
			b, err := os.ReadFile(check.path + ".version")
			if errors.Is(err, os.ErrNotExist) {
				// A playlist can keep its URLs when their payloads are replaced.
				// Without a validator, compare the bytes even if the manifest matched.
				checks = append(checks, check)
				continue
			}
			if err != nil {
				return downloadDirectoryError(err)
			}
			if json.Unmarshal(b, &check.version) != nil || !check.version.Verified() {
				return domain.ErrorCode(domain.CheckpointUnverified)
			}
			checks = append(checks, check)
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan cachedPieceCheck, len(checks))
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
				if err := v.verify(ctx, client); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	workers.Wait()
	return context.Cause(ctx)
}
