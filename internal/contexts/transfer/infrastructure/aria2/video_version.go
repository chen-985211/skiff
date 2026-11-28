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

func verifyManifest(ctx context.Context, client *http.Client, m domain.MediaManifest, transfer io.Writer) error {
	resp, err := openValidationSource(ctx, client, m.Resource)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(hash, transfer), io.LimitReader(resp.Body, (2<<20)+1)); err != nil {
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

// Only time spent waiting for the upstream counts as idle. Forwarding the
// previous read to a heavily rate-limited aria2 transfer can legitimately take longer.
type validationBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	idle   *time.Timer
}

func (b *validationBody) Read(buf []byte) (int, error) {
	b.idle.Reset(mediaValidationIdle)
	n, err := b.ReadCloser.Read(buf)
	b.idle.Stop()
	if err != nil && context.Cause(b.ctx) != nil {
		err = context.Cause(b.ctx)
	}
	return n, err
}

func (b *validationBody) Close() error {
	b.idle.Stop()
	b.cancel(nil)
	return b.ReadCloser.Close()
}

func openValidationSource(ctx context.Context, client *http.Client, address string) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	idle := time.AfterFunc(mediaValidationIdle, func() { cancel(context.DeadlineExceeded) })
	resp, err := openMediaSource(ctx, client, address)
	idle.Stop()
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		cancel(nil)
		return nil, err
	}
	resp.Body = &validationBody{resp.Body, ctx, cancel, idle}
	return resp, nil
}

// Compare actual bytes when metadata cannot establish the cached representation.
func (p cachedPieceCheck) compareContents(ctx context.Context, client *http.Client, transfer io.Writer) error {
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
	resp, err := openValidationSource(ctx, client, p.address)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength >= 0 && resp.ContentLength != info.Size() {
		return domain.ErrorCode(domain.SourceChanged)
	}
	n, err := io.Copy(io.MultiWriter(remote, transfer), io.LimitReader(resp.Body, info.Size()+1))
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

func (p cachedPieceCheck) verify(ctx context.Context, client *http.Client, transfer io.Writer) error {
	v := p.version
	if !v.Verified() || v.Resource == "" {
		return p.compareContents(ctx, client, transfer)
	}
	// A server may disable compression for HEAD or byte ranges. Only the
	// original full GET is authoritative when those cheaper probes disagree.
	probes := [...]struct {
		method string
		ranged bool
	}{{http.MethodHead, false}, {http.MethodGet, true}, {http.MethodGet, false}}
	for _, probe := range probes {
		fullGet := probe.method == http.MethodGet && !probe.ranged
		req, err := http.NewRequestWithContext(ctx, probe.method, p.address, nil)
		if err != nil {
			return application.ErrVideoSource
		}
		key, value, _ := strings.Cut(conditionalHeader(v), ": ")
		req.Header.Set(key, value)
		req.Header.Set("Accept-Encoding", mediaAcceptEncoding)
		if probe.ranged {
			req.Header.Set("Range", "bytes=0-0")
		}
		probeCtx, cancel := context.WithTimeout(ctx, mediaValidationIdle)
		resp, err := client.Do(req.WithContext(probeCtx))
		if err == nil {
			resp.Body.Close()
		}
		cancel()
		if err != nil {
			if !fullGet && ctx.Err() == nil && connectionInterrupted(err) {
				continue
			}
			return err
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			// A CDN may reject HEAD or a range even when a normal GET works.
			// Honour upstream backoff without making additional requests.
			if !fullGet && sourceBackoff(resp) == nil {
				continue
			}
			if resp.StatusCode == http.StatusPreconditionFailed {
				if resp.Request.URL.String() != v.Resource {
					return p.compareContents(ctx, client, transfer)
				}
				return domain.ErrorCode(domain.SourceChanged)
			}
			return mediaStatusError(resp)
		}
		current := responseVersion(resp)
		if current.Resource != v.Resource {
			// Entity tags belong to a resource. Rotating CDN links can still
			// be adopted when the actual bytes match our checkpoint.
			return p.compareContents(ctx, client, transfer)
		}
		changed := v.Changed(current)
		missing := v.ETag != "" && current.ETag == "" || v.LastModified != "" && current.LastModified == ""
		if !changed && !missing {
			return nil
		}
		if fullGet {
			if changed {
				return domain.ErrorCode(domain.SourceChanged)
			}
			return domain.ErrorCode(domain.CheckpointUnverified)
		}
	}
	return application.ErrVideoSource
}

func (p *mediaPieces) verifyResume(ctx context.Context, client *http.Client, plan *application.MediaPlan, track, part int, transfer io.Writer) error {
	for _, m := range plan.Manifests {
		if err := verifyManifest(ctx, client, m, transfer); err != nil {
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
				if err := v.verify(ctx, client, transfer); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	workers.Wait()
	return context.Cause(ctx)
}
