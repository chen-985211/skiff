package aria2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"skiff/internal/contexts/transfer/application"
)

// Completed files are immutable checkpoints. A cancelled or truncated response
// leaves only its temporary file, never an entry that a retry can mistake for a piece.
type mediaPieces struct {
	dir   string
	mu    sync.Mutex
	bytes atomic.Int64
}

// Take ownership once per task in this engine session. Subsequent routes
// share the writer lock and never reap a temporary file that is still open.
func (g *mediaJobs) openPieces(cache string) (*mediaPieces, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.pieces[cache]; p != nil {
		return p, nil
	}
	dir := filepath.Join(cache, "pieces")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Type().IsRegular() && strings.HasPrefix(f.Name(), ".part-") {
			if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
				return nil, err
			}
		}
	}
	p := &mediaPieces{dir: dir}
	if g.pieces == nil {
		g.pieces = make(map[string]*mediaPieces)
	}
	g.pieces[cache] = p
	return p, nil
}

func (p *mediaPieces) path(track, part int) string {
	return filepath.Join(p.dir, fmt.Sprintf("%d-%d", track, part))
}

func (p *mediaPieces) next(ctx context.Context, tracks [][]string) (string, int64, error) {
	var size int64
	for i, track := range tracks {
		for k, address := range track {
			if err := ctx.Err(); err != nil {
				return "", size, err
			}
			stat, err := os.Stat(p.path(i, k))
			if errors.Is(err, os.ErrNotExist) {
				return address, size, nil
			}
			if err != nil {
				return "", size, downloadDirectoryError(err)
			}
			size += stat.Size()
		}
	}
	return "", size, nil
}

type mediaProgressWriter struct {
	out   io.Writer
	total *atomic.Int64
}

func (w mediaProgressWriter) Write(b []byte) (int, error) {
	n, err := w.out.Write(b)
	w.total.Add(int64(n))
	return n, err
}

func (p *mediaPieces) serve(w http.ResponseWriter, r *http.Request, s application.TransferSpec) error {
	w.Header().Set("Content-Type", "application/octet-stream")
	if r.Method == http.MethodHead {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	client := sourceClient(s)
	var size int64
	reused := false
	checked := false
	for i, track := range s.Media.Tracks {
		captions := captionTrack{legacyLayout: s.Media.WebVTT && s.Media.CaptionHeaders == nil}
		for k, address := range track {
			if err := r.Context().Err(); err != nil {
				return err
			}
			name := p.path(i, k)
			stat, err := os.Stat(name)
			if err == nil {
				size += stat.Size()
				if captions.legacyLayout {
					if size > maxCaptionTrack {
						return application.ErrVideoSource
					}
					data, err := readCaptionPiece(name)
					if err != nil {
						return err
					}
					if err := captions.appendTo(nil, data, false); err != nil {
						return err
					}
				}
				reused = true
				continue
			}
			if !errors.Is(err, os.ErrNotExist) {
				return downloadDirectoryError(err)
			}
			if reused && !checked {
				if err := p.verifyWhileConnected(w, r.Context(), client, s.Media, i, k); err != nil {
					return err
				}
				checked = true
			}
			p.bytes.Store(size)
			var n int64
			if s.Media.WebVTT {
				index, init := slices.BinarySearch(s.Media.CaptionHeaders, k)
				if !captions.legacyLayout {
					captions.shared = index > 0
				}
				n, err = p.fetchCaption(r.Context(), client, address, name, w, size, &captions, init)
			} else {
				n, err = p.fetch(r.Context(), client, address, name, w)
			}
			if err != nil {
				p.bytes.Store(size)
				return err
			}
			size += n
		}
	}
	p.bytes.Store(size)
	// Even when every piece is cached, finish aria2's private stream normally.
	_, err := w.Write([]byte{0})
	return err
}

// Both revalidation bytes and keepalives belong to the existing aria2 job.
type validationStream struct {
	mu sync.Mutex
	w  http.ResponseWriter
}

func (s *validationStream) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}

func (s *validationStream) pulse() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.w.Write([]byte{0}); err != nil {
		return err
	}
	return http.NewResponseController(s.w).Flush()
}

// aria2's idle timeout also applies to loopback streams. While validating
// cached pieces, pulse only the private stream; muxing reads the piece files.
func (p *mediaPieces) verifyWhileConnected(w http.ResponseWriter, ctx context.Context, client *http.Client, plan *application.MediaPlan, track, part int) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	stream := &validationStream{w: w}
	go func() { done <- p.verifyResume(ctx, client, plan, track, part, stream) }()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			if err := stream.pulse(); err != nil {
				cancel()
				<-done
				return err
			}
		}
	}
}

const mediaAcceptEncoding = "gzip"

func openMediaSource(ctx context.Context, client *http.Client, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, application.ErrVideoSource
	}
	// Request gzip explicitly so the transport exposes wire errors before decoding.
	req.Header.Set("Accept-Encoding", mediaAcceptEncoding)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		if err := decodeMediaBody(ctx, resp); err != nil {
			resp.Body.Close()
			return nil, err
		}
		return resp, nil
	}
	resp.Body.Close()
	return nil, mediaStatusError(resp)
}

func mediaStatusError(resp *http.Response) error {
	if wait := sourceBackoff(resp); wait != nil {
		return wait
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired:
		return application.ErrDownloadAuthorization
	case http.StatusNotFound, http.StatusGone:
		return application.ErrDownloadNotFound
	default:
		return application.ErrVideoSource
	}
}

func (p *mediaPieces) fetch(ctx context.Context, client *http.Client, address, name string, w io.Writer) (int64, error) {
	resp, err := openMediaSource(ctx, client, address)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	f, err := os.CreateTemp(p.dir, ".part-*")
	if err != nil {
		return 0, downloadDirectoryError(err)
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(mediaProgressWriter{io.MultiWriter(w, f), &p.bytes}, resp.Body)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		var disk *os.PathError
		if errors.As(err, &disk) {
			return 0, downloadDirectoryError(err)
		}
		return 0, err
	}
	if closeErr != nil {
		return 0, downloadDirectoryError(closeErr)
	}
	if err := savePieceVersion(name, responseVersion(resp)); err != nil {
		return 0, downloadDirectoryError(err)
	}
	if err = os.Rename(f.Name(), name); err != nil {
		return 0, downloadDirectoryError(err)
	}
	return n, nil
}

func (p *mediaPieces) copyTrack(ctx context.Context, dst io.Writer, track, count int) error {
	for k := 0; k < count; k++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := os.Open(p.path(track, k))
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, cancellableReader{f, ctx})
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
