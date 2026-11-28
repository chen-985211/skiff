package aria2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
)

// Probe the original request path (including redirects, headers, proxy and DNS)
// without writing to the partial file. aria2's checkpoint selects the actual
// missing pieces, which need not form a contiguous suffix.
func (c *Client) ProbeResume(ctx context.Context, s application.TransferSpec, completed, total int64) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	address := s.URL
	if s.Media != nil && len(s.Media.Tracks) > 0 && len(s.Media.Tracks[0]) > 0 {
		address = s.Media.Tracks[0][0]
		if !s.Media.WebVTT {
			pieces := mediaPieces{dir: filepath.Join(c.mediaCache(s.ID), "pieces")}
			var err error
			address, _, err = pieces.next(ctx, s.Media.Tracks)
			if err != nil {
				return false, err
			}
			if address == "" {
				return true, nil
			}
		}
		// Segments are committed whole. Probe the first missing object at its start.
		completed, total = 0, 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false, domain.ErrorCode(domain.SourceUnavailable)
	}
	applyHeaders(req, s.Headers)
	req.Header.Set("Accept-Encoding", "identity")
	offset := strconv.FormatInt(max(0, completed-1), 10)
	if completed > 0 {
		req.Header.Set("Range", "bytes="+offset+"-"+offset)
	}
	if key, value, ok := strings.Cut(conditionalHeader(s.Version), ": "); ok {
		req.Header.Set(key, value)
	}
	resp, err := sourceClient(s).Do(req)
	if err != nil {
		if connectionInterrupted(err) {
			return false, nil
		}
		if errors.Is(err, application.ErrTooManyRedirects) {
			return false, application.ErrTooManyRedirects
		}
		return false, domain.ErrorCode(domain.SourceUnavailable)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired:
		return false, application.ErrDownloadAuthorization
	case http.StatusPreconditionFailed:
		return false, domain.ErrorCode(domain.SourceChanged)
	case http.StatusNotFound, http.StatusGone:
		return false, application.ErrDownloadNotFound
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
		rangeValue := resp.Header.Get("Content-Range")
		size := resp.ContentLength
		if resp.StatusCode != http.StatusOK {
			_, length, _ := strings.Cut(rangeValue, "/")
			size, _ = strconv.ParseInt(length, 10, 64)
		}
		current := responseVersion(resp)
		if completed > 0 && s.Version.Resource != "" && current.Resource != s.Version.Resource {
			return false, domain.ErrorCode(domain.SourceChanged)
		}
		if s.Version.Changed(current) || completed > 0 && total > 0 && size > 0 && size != total {
			return false, domain.ErrorCode(domain.SourceChanged)
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable || completed > 0 && (resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(rangeValue, "bytes "+offset+"-")) {
			return false, domain.ErrorCode(domain.ResumeUnsupported)
		}
		return true, nil
	default:
		return false, application.Wrap(domain.ErrorCode(domain.SourceUnavailable), fmt.Errorf("HTTP %d", resp.StatusCode))
	}
}

func connectionInterrupted(err error) bool {
	var op *net.OpError
	var dns *net.DNSError
	return errors.As(err, &op) || errors.As(err, &dns) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
