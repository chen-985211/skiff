package application

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"

	"skiff/internal/contexts/transfer/domain"
)

// Attachment describes one direct link. Occurrences includes repeated anchors
// for the same URL so batch feedback can account for all selected links.
type Attachment struct {
	URL, Title, Filename, Type string
	Occurrences                int
	HasDownloadName            bool
}

type AttachmentReader func(context.Context, string, NetworkSettings) ([]Attachment, error)

func WithAttachmentReader(read AttachmentReader) ServiceOption {
	return func(s *Service) { s.readAttachments = read }
}

func IsAttachmentPageURL(text string) bool {
	text = strings.TrimSpace(text)
	u, err := url.Parse(text)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(text, " \t\r\n")
}

func (s *Service) FindAttachments(ctx context.Context, source string, network NetworkSettings) ([]Attachment, error) {
	if !IsAttachmentPageURL(source) {
		return nil, ErrAttachmentPageURL
	}
	if s.readAttachments == nil {
		return nil, ErrCommandUnavailable
	}
	s.mu.Lock()
	network = s.effectiveNetwork(network)
	s.mu.Unlock()
	if err := network.Validate(); err != nil {
		return nil, err
	}
	return s.readAttachments(ctx, strings.TrimSpace(source), network)
}

// Attachments may come from multiple origins. Only connection and network
// settings are shared; request headers and mirrors are specific to a source.
func (s *Service) AddAttachments(ctx context.Context, files []Attachment, directory string, limit int, network NetworkSettings) (BatchResult, error) {
	links := make([]string, 0, len(files))
	names := make(map[string]string)
	for _, file := range files {
		if !IsAttachmentPageURL(file.URL) {
			return BatchResult{}, ErrAttachmentPageURL
		}
		links = append(links, file.URL)
		if file.HasDownloadName && validOutputName(file.Filename) {
			names[file.URL] = file.Filename
		}
	}
	result, err := s.addWithNames(ctx, strings.Join(links, "\n"), directory, AddOptions{ConnectionLimit: limit, Network: network}, names)
	if err != nil && result.Added == 0 {
		return result, err
	}
	remaining := make(map[string]bool, len(result.Remaining))
	for _, link := range result.Remaining {
		remaining[link] = true
	}
	for _, file := range files {
		if !remaining[file.URL] {
			result.Duplicates += max(0, file.Occurrences-1)
		}
	}
	return result, err
}

// Called with s.mu held.
func (s *Service) effectiveNetwork(network NetworkSettings) NetworkSettings {
	if network.Mode == "" {
		return s.preferences.Network
	}
	if network.DNS == "" {
		network.DNS = s.preferences.Network.DNS
	}
	return network
}

func queuedInDirectory(status domain.Status, taskDirectory, directory string) bool {
	return status != domain.Complete && status != domain.Failed && filepath.Clean(taskDirectory) == directory
}

func (s Snapshot) QueuedURLs(directory string) map[string]bool {
	directory = filepath.Clean(strings.TrimSpace(directory))
	queued := make(map[string]bool)
	for _, t := range s.Tasks {
		if queuedInDirectory(domain.Status(t.Status), t.Directory, directory) {
			queued[t.URL] = true
		}
	}
	return queued
}
