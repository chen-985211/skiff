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
