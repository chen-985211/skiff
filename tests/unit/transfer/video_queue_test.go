package transfer_test

import (
	"fmt"
	"testing"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
)

func TestLegacyQueuedSubtitleBelongsToItsNamedVideo(t *testing.T) {
	dir := t.TempDir()
	const movie, shared = "https://example.test/one.mp4", "https://example.test/shared.vtt"
	r := &fakeRepo{state: application.State{Tasks: []domain.Record{
		{ID: "prior-video", PageMedia: true, URL: movie, Name: "Intro.1.mp4", OutputName: "Intro.1.mp4", Directory: dir, Status: domain.Paused},
		{ID: "prior-caption", PageMedia: true, URL: shared, Name: "Intro.1.en.vtt", OutputName: "Intro.1.en.vtt", Directory: dir, Status: domain.Paused},
	}}}
	svc := service(t, &fakeEngine{}, r)
	sub := &application.VideoSubtitle{URL: shared, Language: "en", Extension: "vtt"}
	selections := []application.VideoSelection{
		{Title: "Intro", Format: application.VideoFormat{URL: movie, Extension: "mp4"}, Subtitle: sub},
		{Title: "Second", Format: application.VideoFormat{URL: "https://example.test/two.mp4", Extension: "mp4"}, Subtitle: sub},
	}
	result, err := svc.AddVideos(t.Context(), selections, dir, 0, application.NetworkSettings{})
	if err != nil || result.Added != 2 || result.Duplicates != 2 || r.state.Tasks[len(r.state.Tasks)-1].OutputName != "Second.en.vtt" {
		t.Fatalf("older queue: %+v, %v", result, err)
	}
}

func TestSharedSubtitleBatchDefersWholeVideo(t *testing.T) {
	svc := service(t, &fakeEngine{}, &fakeRepo{})
	var selected []application.VideoSelection
	for i := range 51 {
		selected = append(selected, application.VideoSelection{Title: fmt.Sprintf("Clip %d", i), Format: application.VideoFormat{URL: fmt.Sprintf("https://example.test/%d", i), Extension: "mp4"},
			Subtitle: &application.VideoSubtitle{URL: "https://example.test/shared.vtt", Language: "en", Extension: "vtt"}})
	}
	result, err := svc.AddVideos(t.Context(), selected, svc.Snapshot().Directory, 0, application.NetworkSettings{})
	if err != nil || result.Added != 100 || result.Duplicates != 0 || result.Deferred != 1 || len(result.Remaining) != 1 || result.Remaining[0] != selected[50].Format.URL {
		t.Fatalf("video batch: %+v, %v", result, err)
	}
}

func TestRediscoveredDASHMatchesLegacyQueuedTracks(t *testing.T) {
	dir := t.TempDir()
	const mpd = "https://example.test/movie.mpd"
	old := mpd + "#skiff-rendition-0-0"
	track := func(u string) *application.MediaPlan {
		return &application.MediaPlan{Tracks: [][]string{{mpd + "/init", mpd + u}}}
	}
	state := &fakeRepo{state: application.State{Tasks: []domain.Record{
		{ID: "queued", URL: old, Name: "Film.mp4", OutputName: "Film.mp4", Media: track("/720"), PageMedia: true, Directory: dir, Status: domain.Paused},
	}}}
	svc := service(t, &fakeEngine{}, state)
	result, err := svc.AddVideos(t.Context(), []application.VideoSelection{
		{Title: "Film", Format: application.VideoFormat{URL: mpd + "#skiff-dash-low", Extension: "mp4", Plan: track("/720")}, Subtitle: &application.VideoSubtitle{URL: "https://example.test/en.vtt", Language: "en", Extension: "vtt"}},
		{Title: "Film", Format: application.VideoFormat{URL: mpd + "#skiff-dash-high", Extension: "mp4", Plan: track("/1080")}},
	}, " "+dir+"/. ", 0, application.NetworkSettings{})
	if err != nil || result.Duplicates != 1 || result.Added != 2 || state.state.Tasks[1].SubtitleFor != old {
		t.Fatalf("legacy rendition and companion: %+v, %v", result, err)
	}
}

func TestSubtitleRecoveryBindsToItsOwnCopyOfVideo(t *testing.T) {
	dir := t.TempDir()
	owner := domain.Record{ID: "original", PageMedia: true, URL: "https://example.test/file.m3u8", Status: domain.Complete, Directory: dir, Name: "Talk.mp4", OutputName: "Talk.mp4"}
	other := owner
	other.ID, other.Name, other.OutputName, other.Status = "second", "Talk.2.mp4", "Talk.2.mp4", domain.Paused
	sub := domain.Record{ID: "failed", URL: "https://example.test/old.m3u8", Media: &domain.MediaPlan{WebVTT: true}, SubtitleFor: owner.URL, PageMedia: true, Name: "Talk.en.vtt", Directory: dir, Status: domain.Failed, Failure: domain.SourceChanged}
	otherCaption := sub
	otherCaption.ID, otherCaption.URL, otherCaption.Name, otherCaption.OutputName, otherCaption.Status = "second-sub", "https://example.test/fresh.vtt", "Talk.2.en.vtt", "Talk.2.en.vtt", domain.Paused
	repo := &fakeRepo{state: application.State{Tasks: []domain.Record{owner, sub, other, otherCaption}}}
	f := &fakeEngine{}
	svc := service(t, f, repo)
	if got, err := svc.RecoverSubtitles(t.Context(), sub.ID, []application.VideoSubtitle{{URL: "https://example.test/fresh.vtt", Language: "en", Extension: "vtt"}}, dir, 0, application.NetworkSettings{}); err != nil || got.Added != 1 {
		t.Fatal(got, err)
	}
	if got := f.enqueued[len(f.enqueued)-1].OutputName; got != "Talk.en.vtt" {
		t.Fatalf("attached recovery to another active copy: %s", got)
	}
}
