package application

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"skiff/internal/contexts/transfer/domain"
)

// VideoRecovery keeps discovery tied to the failed output and its original settings.
type VideoRecovery struct {
	Page                                                       string
	Network                                                    NetworkSettings
	Connections                                                int
	SubtitleTaskID, SubtitleFor, SubtitleURL, SubtitleLanguage string
	subtitleStem, subtitleOwnerID                              string
}

func stemOf(name string) string { return strings.TrimSuffix(name, filepath.Ext(name)) }

func discoveryPage(r domain.Record) string {
	if r.MediaPage != "" {
		return r.MediaPage
	}
	if r.Media != nil {
		if r.Media.SourcePage != "" {
			return r.Media.SourcePage
		}
		if len(r.Media.Manifests) > 0 && r.Media.Manifests[0].Resource != "" {
			return r.Media.Manifests[0].Resource
		}
	}
	return r.URL
}

// Caller holds s.mu. The reserved name distinguishes repeated downloads of the same movie.
func (s *Service) subtitleOwner(r domain.Record, stem string) domain.Record {
	var latest domain.Record
	for _, task := range slices.Backward(s.tasks) {
		owner := task.Record()
		if !owner.PageMedia || owner.SubtitleFor != "" || owner.Media != nil && owner.Media.WebVTT || owner.RemovalPending {
			continue
		}
		if r.SubtitleFor != "" && owner.URL != r.SubtitleFor {
			continue
		}
		if r.SubtitleOwnerID != "" {
			if r.SubtitleOwnerID == owner.ID {
				return owner
			}
			continue
		}
		if owner.Directory != r.Directory {
			continue
		}
		if stem == stemOf(owner.OutputName) || stem == stemOf(owner.Name) {
			return owner
		}
		if latest.ID == "" && r.SubtitleFor != "" {
			latest = owner
		}
	}
	return latest
}

func (s *Service) videoRecovery(t domain.Task) VideoRecovery {
	r := t.Record()
	if r.RemovalPending || r.Status != domain.Failed || (r.Media == nil && r.SubtitleFor == "") || !t.ResumeBlocked() {
		return VideoRecovery{}
	}
	recovery := VideoRecovery{Page: discoveryPage(r), Network: r.Network, Connections: r.RequestedConnections}
	if r.SubtitleFor == "" && (r.Media == nil || !r.Media.WebVTT) {
		return recovery
	}
	name := r.OutputName
	if name == "" {
		name = r.Name
	}
	track := stemOf(name)
	recovery.SubtitleTaskID = r.ID
	recovery.SubtitleURL = r.URL
	recovery.SubtitleLanguage = strings.TrimPrefix(filepath.Ext(track), ".")
	recovery.SubtitleFor = r.SubtitleFor
	recovery.subtitleStem = stemOf(track)
	owner := s.subtitleOwner(r, recovery.subtitleStem)
	if owner.ID != "" {
		if owner.Status != domain.Complete {
			recovery.subtitleOwnerID = owner.ID
		}
		recovery.SubtitleFor = owner.URL
		if r.MediaPage == "" && (r.Media == nil || r.Media.SourcePage == "") {
			recovery.Page = discoveryPage(owner)
		}
		name := owner.Name
		if owner.Status == domain.Complete && owner.Path != "" {
			name = filepath.Base(owner.Path)
		}
		if validOutputName(name) {
			recovery.subtitleStem = stemOf(name)
		}
	}
	if recovery.SubtitleFor == "" {
		recovery.SubtitleFor = r.URL
	}
	if !validOutputName(recovery.subtitleStem) {
		recovery.subtitleStem = "video"
	}
	return recovery
}

func (sub VideoSubtitle) input(stem, owner string) (downloadInput, error) {
	if !IsAttachmentPageURL(sub.URL) || !mediaSuffix.MatchString(sub.Language) || !mediaSuffix.MatchString(sub.Extension) {
		return downloadInput{}, ErrVideoSource
	}
	return downloadInput{url: strings.TrimSpace(sub.URL), name: stem + "." + sub.Language + "." + sub.Extension, stem: stem, group: owner, subtitleFor: owner, plan: sub.Plan, sourcePage: sub.SourcePage}, nil
}

func (s *Service) RecoverSubtitles(ctx context.Context, id string, selected []VideoSubtitle, dir string, limit int, network NetworkSettings) (BatchResult, error) {
	if len(selected) == 0 {
		return BatchResult{}, ErrLinksRequired
	}
	if id == "" {
		return BatchResult{}, ErrCommandUnavailable
	}
	var inputs []downloadInput
	var result BatchResult
	for _, sub := range selected {
		input, err := sub.input("", "")
		if err != nil {
			return BatchResult{}, err
		}
		if len(inputs) == 100 {
			result.Deferred++
			result.Remaining = append(result.Remaining, sub.URL)
			continue
		}
		inputs = append(inputs, input)
	}
	return s.queueDownloads(ctx, inputs, result, dir, AddOptions{subtitleTaskID: id, Network: network, ConnectionLimit: limit})
}

// Bind the submitted tracks under the queue lock, after source inspection.
func (s *Service) bindRecoveredSubtitles(id string, inputs []downloadInput) error {
	for _, task := range s.tasks {
		if task.Record().ID != id {
			continue
		}
		recovery := s.videoRecovery(task)
		if recovery.SubtitleTaskID == "" {
			break
		}
		for i := range inputs {
			in := &inputs[i]
			in.name = recovery.subtitleStem + in.name
			in.subtitleOwnerID = recovery.subtitleOwnerID
			in.subtitleTarget = in.name
			in.stem = recovery.subtitleStem
			in.group, in.subtitleFor = recovery.SubtitleFor, recovery.SubtitleFor
		}
		return nil
	}
	return ErrCommandUnavailable
}

// Bind the public sidecar name only after the movie's completion is durable.
// A removed movie leaves the separately requested subtitle at its reserved name.
func (s *Service) bindSubtitleNames() {
	binder, ok := s.engine.(interface{ BindSubtitleName(string, string) })
	if !ok {
		return
	}
	var pending []int
	owners := make(map[string]domain.Record)
	for i, task := range s.tasks {
		r := task.Record()
		if r.SubtitleOwnerID != "" && r.Status != domain.Complete && !r.RemovalPending {
			pending = append(pending, i)
		}
		if r.PageMedia && r.SubtitleFor == "" {
			owners[r.ID] = r
		}
	}
	for _, i := range pending {
		sub := s.tasks[i].Record()
		name := sub.OutputName
		if owner, exists := owners[sub.SubtitleOwnerID]; exists {
			if owner.Status != domain.Complete || owner.Path == "" {
				continue
			}
			name = stemOf(filepath.Base(owner.Path)) + sub.SubtitleSuffix
		}
		if validOutputName(name) {
			if name != sub.OutputName {
				s.tasks[i].SetOutputName(name)
				s.dirty = true
			}
			binder.BindSubtitleName(sub.ID, name)
		}
	}
}

// Caller holds the queue lock. Only sidecars in the same directory can collide
// with the group currently being named on that volume.
func (s *Service) subtitleSuffixes(ownerID, dir string) []string {
	var suffixes []string
	for _, task := range s.tasks {
		r := task.Record()
		if r.SubtitleOwnerID == ownerID && r.Directory == dir && !r.RemovalPending && !slices.Contains(suffixes, r.SubtitleSuffix) {
			suffixes = append(suffixes, r.SubtitleSuffix)
		}
	}
	return suffixes
}

func (s *Service) updateSubtitleSuffixes(ownerID, dir string) {
	if publisher, ok := s.engine.(interface {
		SetSubtitleSuffixes(string, string, []string)
	}); ok {
		publisher.SetSubtitleSuffixes(ownerID, dir, s.subtitleSuffixes(ownerID, dir))
	}
}
