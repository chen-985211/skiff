package aria2

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"skiff/internal/contexts/transfer/application"
)

// Every non-EOF error at this boundary came from the HTTP transport, including an
// HTTP/2 stream reset. A clean wire EOF may still reveal a malformed gzip trailer.
type wireBodyError struct{ error }

func (e *wireBodyError) Unwrap() error { return e.error }

type wireBody struct{ io.ReadCloser }

func (w wireBody) Read(b []byte) (int, error) {
	n, err := w.ReadCloser.Read(b)
	if err != nil && err != io.EOF {
		err = &wireBodyError{err}
	}
	return n, err
}

type gzipBody struct {
	*gzip.Reader
	wire wireBody
	ctx  context.Context
}

func decodingError(ctx context.Context, err error) error {
	var transportErr *wireBodyError
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.As(err, &transportErr) {
		return err
	}
	return application.Wrap(application.ErrVideoSource, err)
}
func (g gzipBody) Read(b []byte) (int, error) {
	n, err := g.Reader.Read(b)
	if err != nil && err != io.EOF {
		err = decodingError(g.ctx, err)
	}
	return n, err
}
func (g gzipBody) Close() error { return errors.Join(g.Reader.Close(), g.wire.Close()) }
func decodeMediaBody(ctx context.Context, resp *http.Response) error {
	raw := wireBody{resp.Body}
	resp.Body = raw
	if !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		return nil
	}
	reader, err := gzip.NewReader(raw)
	if err != nil {
		return decodingError(ctx, err)
	}
	resp.Body = gzipBody{reader, raw, ctx}
	resp.ContentLength = -1
	resp.Uncompressed = true
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	return nil
}
