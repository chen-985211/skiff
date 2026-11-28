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
func (c *Client) ProbeResume(ctx context.Context, s application.TransferSpec, completed, total int64) (application.ResumeProbe, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	address := s.URL
	encoding := "identity"
	if s.Media != nil && len(s.Media.Tracks) > 0 && len(s.Media.Tracks[0]) > 0 {
		pieces := mediaPieces{dir: filepath.Join(c.mediaCache(s.ID), "pieces")}
		var err error
		address, _, err = pieces.next(ctx, s.Media.Tracks)
		if err != nil {
			return application.ResumeProbe{}, err
		}
		if address == "" {
			return application.ResumeProbe{Ready: true}, nil
		}
		encoding = mediaAcceptEncoding
		// Segments are committed whole. Probe the first missing object at its start.
		completed, total = 0, 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return application.ResumeProbe{}, domain.ErrorCode(domain.SourceUnavailable)
	}
	applyHeaders(req, s.Headers)
	req.Header.Set("Accept-Encoding", encoding)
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
			return application.ResumeProbe{}, nil
		}
		if errors.Is(err, application.ErrTooManyRedirects) {
			return application.ResumeProbe{}, application.ErrTooManyRedirects
		}
		return application.ResumeProbe{}, domain.ErrorCode(domain.SourceUnavailable)
	}
	defer resp.Body.Close()
	if wait := sourceBackoff(resp); wait != nil {
		return application.ResumeProbe{RetryAt: wait.retryAt}, nil
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired:
		return application.ResumeProbe{}, application.ErrDownloadAuthorization
	case http.StatusPreconditionFailed:
		return application.ResumeProbe{}, domain.ErrorCode(domain.SourceChanged)
	case http.StatusNotFound, http.StatusGone:
		return application.ResumeProbe{}, application.ErrDownloadNotFound
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
		rangeValue := resp.Header.Get("Content-Range")
		size := resp.ContentLength
		if resp.StatusCode != http.StatusOK {
			_, length, _ := strings.Cut(rangeValue, "/")
			size, _ = strconv.ParseInt(length, 10, 64)
		}
		current := responseVersion(resp)
		if completed > 0 && s.Version.Resource != "" && current.Resource != s.Version.Resource {
			return application.ResumeProbe{}, domain.ErrorCode(domain.SourceChanged)
		}
		if s.Version.Changed(current) || completed > 0 && total > 0 && size > 0 && size != total {
			return application.ResumeProbe{}, domain.ErrorCode(domain.SourceChanged)
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable || completed > 0 && (resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(rangeValue, "bytes "+offset+"-")) {
			return application.ResumeProbe{}, domain.ErrorCode(domain.ResumeUnsupported)
		}
		return application.ResumeProbe{Ready: true}, nil
	default:
		return application.ResumeProbe{}, application.Wrap(domain.ErrorCode(domain.SourceUnavailable), fmt.Errorf("HTTP %d", resp.StatusCode))
	}
}

type temporarySource struct {
	status  int
	retryAt time.Time
}

func (e *temporarySource) Error() string { return http.StatusText(e.status) }
func sourceBackoff(resp *http.Response) *temporarySource {
	switch resp.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &temporarySource{resp.StatusCode, retryAfter(resp.Header.Get("Retry-After"))}
	}
	return nil
}

func retryAfter(value string) time.Time {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return time.Now().Add(time.Duration(seconds) * time.Second)
	}
	date, _ := http.ParseTime(value)
	return date
}

func connectionInterrupted(err error) bool {
	var wire *wireBodyError
	var op *net.OpError
	var dns *net.DNSError
	return errors.As(err, &wire) || errors.As(err, &op) || errors.As(err, &dns) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
