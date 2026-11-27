package application

import (
	"context"
	"encoding/hex"
	"strings"

	"skiff/internal/contexts/transfer/domain"
)

// ID identifies one explicit browser submission, including retries of a lost receipt.
type BrowserLink struct {
	ID           string `json:"id"`
	URL          string `json:"url"`
	Headers      string `json:"headers,omitempty"`
	HeaderOrigin string `json:"headerOrigin,omitempty"`
	Referer      string `json:"referer,omitempty"`
}
type BrowserReceipt struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Code   string `json:"code,omitempty"`
}

func (s *Service) AddBrowserLink(ctx context.Context, link BrowserLink) BrowserReceipt {
	receipt := BrowserReceipt{ID: link.ID, Status: "failed"}
	_, err := hex.DecodeString(link.ID)
	if len(link.ID) != 32 || err != nil || !IsAttachmentPageURL(link.URL) {
		receipt.Code = string(ErrLinksRequired)
		return receipt
	}
	link.URL = strings.TrimSpace(link.URL)
	opts := AddOptions{browserID: link.ID}
	if strings.TrimSpace(link.Headers) != "" {
		if !IsAttachmentPageURL(link.HeaderOrigin) || !sameOrigin(link.URL, link.HeaderOrigin) {
			receipt.Code = string(ErrMixedHeaderOrigins)
			return receipt
		}
		opts.Headers = link.Headers
	} else if IsAttachmentPageURL(link.Referer) && sameOrigin(link.URL, link.Referer) {
		opts.Headers = "Referer: " + link.Referer
	}
	s.mu.Lock()
	directory := s.downloadDirectory()
	result, found, err := s.browserReplay(ctx, link.ID, link.URL, directory)
	s.mu.Unlock()
	if !found {
		result, err = s.AddWithOptions(ctx, link.URL, directory, opts)
	}
	switch {
	case err != nil:
		receipt.Code = string(CodeOf(err))
	case result.Duplicates > 0:
		receipt.Status = "duplicate"
	case result.Added == 1:
		receipt.Status = "added"
	default:
		receipt.Code = string(ErrLinksRequired)
	}
	return receipt
}

// Called under the queue lock so two deliveries of the same request cannot both enqueue.
func (s *Service) browserReplay(ctx context.Context, id, source, directory string) (BatchResult, bool, error) {
	duplicate, rejected := -1, -1
	var result BatchResult
	for i := range s.tasks {
		t := &s.tasks[i]
		r := t.Record()
		if strings.Contains(r.BrowserDuplicateIDs, id+"\n") {
			if r.URL != source {
				return BatchResult{}, true, ErrLinksRequired
			}
			result.Duplicates = 1
			break
		}
		if r.BrowserRequestID == id {
			if r.URL != source {
				return BatchResult{}, true, ErrLinksRequired
			}
			if !r.BrowserEnqueueFailed || r.Status != domain.Failed {
				result.Added = 1
				break
			}
			rejected = i
		}
		if r.URL == source && queuedInDirectory(r.Status, r.Directory, directory) {
			duplicate = i
		}
	}
	switch {
	case result.Added+result.Duplicates > 0: // Re-delivery of an existing receipt.
	case duplicate >= 0:
		s.tasks[duplicate].RememberBrowserDuplicate(id)
		s.dirty = true
		result.Duplicates = 1
	case rejected >= 0:
		if err := s.execute(ctx, rejected, Retry); err != nil {
			return BatchResult{}, true, err
		}
		result.Added = 1
	default:
		return BatchResult{}, false, nil
	}
	if s.dirty {
		if err := s.persist(ctx); err != nil {
			return BatchResult{}, true, err
		}
	}
	return result, true, nil
}
