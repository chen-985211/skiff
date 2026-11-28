//go:build integration

package transfer_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
)

func TestSegmentedSubtitleFailureAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		code application.ErrorCode
	}{{"oversized", application.ErrVideoCaptionSegmentSize}, {"malformed", application.ErrVideoSource}, {"bad gzip", application.ErrVideoSource}, {"missing", application.ErrDownloadNotFound}, {"interrupted", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			var repaired atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/clip.mp4" {
					fmt.Fprint(w, "video")
					return
				}
				if repaired.Load() {
					fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n")
					return
				}
				switch tc.name {
				case "oversized":
					fmt.Fprint(w, strings.Repeat("x", (2<<20)+1))
				case "malformed":
					fmt.Fprint(w, "this is not a caption")
				case "bad gzip":
					w.Header().Set("Content-Encoding", "gzip")
					fmt.Fprint(w, "invalid gzip header and payload")
				case "missing":
					http.NotFound(w, r)
				case "interrupted":
					w.Header().Set("Content-Length", "1000")
					fmt.Fprint(w, "WEBVTT\n")
				}
			}))
			defer srv.Close()
			s := downloadService(t)
			sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"},
				Subtitle: &application.VideoSubtitle{URL: srv.URL + "/captions.m3u8", Language: "en", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{{srv.URL + "/part.vtt"}}}}}
			if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			var id string
			for _, v := range s.Snapshot().Tasks {
				if v.URL == sel.Subtitle.URL {
					id = v.ID
				}
			}
			stop := func(v application.TaskDTO) bool { return v.Status == "error" || v.Status == "waiting_network" }
			for range 2 {
				row := awaitTask(t, s, id, stop)
				if tc.code == "" && row.Status != "waiting_network" || tc.code != "" && (row.Status != "error" || row.Failure != string(tc.code)) {
					t.Fatalf("subtitle failure: status %s, code %q", row.Status, row.Failure)
				}
			}
			repaired.Store(true)
			if tc.code != "" {
				if err := s.Execute(t.Context(), id, application.Retry); err != nil {
					t.Fatal(err)
				}
			}
			done := awaitTask(t, s, id, func(v application.TaskDTO) bool { return v.Status == "complete" })
			b, err := os.ReadFile(done.Path)
			if err != nil || !strings.Contains(string(b), "Hello") {
				t.Fatalf("recovered subtitles %q, %v", b, err)
			}
		})
	}
}

func TestLongSegmentedSubtitleKeepsMakingProgress(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ".vtt") {
			fmt.Fprint(w, "video")
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(7 * time.Second):
			fmt.Fprintf(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\n%s\n", r.URL.Path)
		}
	}))
	defer srv.Close()
	s := downloadService(t)
	var parts []string
	for i := range 5 {
		parts = append(parts, fmt.Sprintf("%s/%d.vtt", srv.URL, i))
	}
	sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/clip.mp4", Extension: "mp4"},
		Subtitle: &application.VideoSubtitle{URL: srv.URL + "/captions.m3u8", Language: "en", Extension: "vtt", Plan: &application.MediaPlan{WebVTT: true, Tracks: [][]string{parts}}}}
	if _, err := s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	id := s.Snapshot().Tasks[1].ID
	row := awaitTaskWithin(t, s, id, 47*time.Second, func(row application.TaskDTO) bool {
		return row.Status == "complete" || row.Status == "error" || row.Status == "waiting_network"
	})
	b, err := os.ReadFile(row.Path)
	if row.Status != "complete" || err != nil || strings.Count(string(b), "WEBVTT") != 1 || strings.Count(string(b), ".vtt\n") != 5 {
		t.Fatalf("long caption result: %s, %q, %v", row.Status, b, err)
	}
}

func TestLegacySubtitleRecoveryDownloadsOnlyFreshCaptions(t *testing.T) {
	t.Parallel()
	var movieRequests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"s\",LANGUAGE=\"en\",NAME=\"English\",URI=\"new.m3u8\"\n#EXT-X-STREAM-INF:BANDWIDTH=100,SUBTITLES=\"s\"\n720.m3u8\n")
	})
	mux.HandleFunc("/720.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\n720.ts\n#EXT-X-ENDLIST\n")
	})
	mux.HandleFunc("/720.ts", func(w http.ResponseWriter, r *http.Request) { movieRequests.Add(1); w.WriteHeader(404) })
	mux.HandleFunc("/new.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:1,\nnew.vtt\n#EXT-X-ENDLIST\n")
	})
	mux.HandleFunc("/new.vtt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nFresh captions\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, client, state := downloadServiceWithClient(t)
	dir := t.TempDir()
	owner := domain.Record{ID: "0000000000000010", URL: srv.URL + "/720.m3u8", PageMedia: true, Status: domain.Complete, Directory: dir, OutputName: "Talk.mp4", Name: "Talk.1.mp4", Path: filepath.Join(dir, "Talk.1.mp4"), Media: &domain.MediaPlan{Manifests: []domain.MediaManifest{{SourceVersion: domain.SourceVersion{Resource: srv.URL + "/master.m3u8"}}}}}
	failed := domain.Record{ID: "0000000000000011", URL: srv.URL + "/old.m3u8", SubtitleFor: owner.URL, PageMedia: true, Directory: dir, OutputName: "Talk.en.vtt", Name: "Talk.en.vtt", Status: domain.Failed, Failure: domain.SourceChanged, Media: &domain.MediaPlan{WebVTT: true}}
	if err := os.WriteFile(owner.Path, []byte("completed movie"), 0600); err != nil {
		t.Fatal(err)
	}
	repo := persistence.Repository{Path: filepath.Join(state, "old-queue.json")}
	if err := repo.Save(t.Context(), application.State{Version: 1, Tasks: []domain.Record{owner, failed}}); err != nil {
		t.Fatal(err)
	}
	const newID = "0000000000000012"
	s := application.New(client, repo, dir, func() string { return newID }, application.WithVideoReader(aria2.ReadVideos))
	if err := s.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	recovery := s.Snapshot().Tasks[1].VideoRecovery
	vs, err := s.FindVideos(t.Context(), recovery.Page, recovery.Network)
	if err != nil || len(vs) != 1 || len(vs[0].Subtitles) != 1 {
		t.Fatal(vs, err)
	}
	if got, err := s.RecoverSubtitles(t.Context(), failed.ID, vs[0].Subtitles, dir, 0, recovery.Network); err != nil || got.Added != 1 {
		t.Fatal(got, err)
	}
	end := awaitTask(t, s, newID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
	data, err := os.ReadFile(end.Path)
	if err != nil || filepath.Base(end.Path) != "Talk.1.en.vtt" || !strings.Contains(string(data), "Fresh captions") {
		t.Fatal(end, err)
	}
	movie, err := os.ReadFile(owner.Path)
	if err != nil || string(movie) != "completed movie" || movieRequests.Load() != 0 || len(s.Snapshot().Tasks) != 3 {
		t.Fatal("companion changed", string(movie), movieRequests.Load(), err)
	}
}

func TestDirectSubtitleRemembersPlayerPageAfterRemovingOwner(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/page" {
			fmt.Fprint(w, "<html><video src='clip.mp4'><track kind='subtitles' label='English' srclang='en' src='english.vtt'></video></html>")
			return
		}
		fmt.Fprint(w, "original")
	}))
	defer srv.Close()
	s, client, state := downloadServiceWithClient(t)
	page := srv.URL + "/page"
	vs, err := s.FindVideos(t.Context(), page, application.NetworkSettings{})
	if err != nil || len(vs) != 1 || len(vs[0].Subtitles) != 1 {
		t.Fatal(vs, err)
	}
	sel := application.VideoSelection{Title: "Clip", Format: vs[0].Formats[0], Subtitle: &vs[0].Subtitles[0]}
	if _, err = s.AddVideos(t.Context(), []application.VideoSelection{sel}, s.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	// Quiesce both real downloads before simulating the saved failure. A late
	// first-GET confirmation from the previous service also writes this queue.
	for _, row := range s.Snapshot().Tasks {
		awaitTask(t, s, row.ID, func(v application.TaskDTO) bool { return v.Status == "complete" })
	}
	if err := s.Execute(t.Context(), s.Snapshot().Tasks[0].ID, application.Remove); err != nil {
		t.Fatal(err)
	}
	repo := persistence.Repository{Path: filepath.Join(state, "tasks.json")}
	saved, err := repo.Load(t.Context())
	if err != nil || len(saved.Tasks) != 1 {
		t.Fatal(err)
	}
	sub := saved.Tasks[0]
	sub.Status, sub.Failure = domain.Failed, domain.SourceChanged
	saved.Tasks = []domain.Record{sub}
	if err = repo.Save(t.Context(), saved); err != nil {
		t.Fatal(err)
	}
	reopened := application.New(client, repo, t.TempDir(), func() string { return "0000000000000003" })
	if err = reopened.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	recovery := reopened.Snapshot().Tasks[0].VideoRecovery
	if recovery.Page != page || recovery.SubtitleTaskID != sub.ID {
		t.Fatalf("direct subtitle rediscovery after reopen: %+v", recovery)
	}
}
