package aria2

import (
	"context"
	"io"
)

type cancellableReader struct {
	io.ReadCloser
	ctx context.Context
}

func (r cancellableReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.ReadCloser.Read(buf)
}
