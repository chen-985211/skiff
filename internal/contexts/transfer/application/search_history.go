package application

import (
	"context"
	"slices"
)

type PageSearch struct {
	URL   string
	Video bool
}

// Most recently submitted first. A URL keeps its last search mode.
type SearchHistory [5]PageSearch

func (h SearchHistory) index(url string) int {
	return slices.IndexFunc(h[:], func(entry PageSearch) bool { return entry.URL == url })
}

func (s *Service) beginPageSearch(ctx context.Context, search PageSearch, network NetworkSettings) (NetworkSettings, error) {
	if !IsAttachmentPageURL(search.URL) {
		return network, ErrAttachmentPageURL
	}
	if search.Video && s.readVideos == nil || !search.Video && s.readAttachments == nil {
		return network, ErrCommandUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	network = s.effectiveNetwork(network)
	if err := network.Validate(); err != nil {
		return network, err
	}
	if err := ctx.Err(); err != nil {
		return network, err
	}
	if s.searchHistory[0] != search {
		index := s.searchHistory.index(search.URL)
		if index < 0 {
			index = len(s.searchHistory) - 1
		}
		copy(s.searchHistory[1:index+1], s.searchHistory[:index])
		s.searchHistory[0] = search
		// Lookup can proceed while the queue is temporarily unwritable. persist
		// marks a failed save dirty for the normal refresh and shutdown retries.
		_ = s.persist(ctx)
	}
	return network, nil
}

func (s *Service) ForgetPageSearch(ctx context.Context, url string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.searchHistory.index(url)
	if url == "" || i < 0 {
		return nil
	}
	previous := s.searchHistory
	copy(s.searchHistory[i:], s.searchHistory[i+1:])
	s.searchHistory[len(s.searchHistory)-1] = PageSearch{}
	if err := s.persist(ctx); err != nil {
		s.searchHistory = previous
		return err
	}
	return nil
}
