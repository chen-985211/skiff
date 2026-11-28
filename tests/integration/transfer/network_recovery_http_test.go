//go:build integration

package transfer_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"skiff/internal/contexts/transfer/application"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDataResponse503RecoversAtServerDeadline(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "part.ts")
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-t", "0.5", "-c:v", "libx264", "-f", "mpegts", file)
	media, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"file", "video", "subtitle"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var start atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/owner.mp4" {
					fmt.Fprint(w, "companion")
					return
				}
				if r.Method == http.MethodGet && r.Header.Get("Range") != "bytes=0-0" && start.CompareAndSwap(0, time.Now().UnixNano()) {
					w.Header().Set("Retry-After", "3")
					w.WriteHeader(503)
					return
				}
				if at := start.Load(); at != 0 && time.Since(time.Unix(0, at)) < 3*time.Second {
					t.Error("retried before the advertised deadline")
				}
				body := media
				if kind == "subtitle" {
					body = []byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n")
				}
				http.ServeContent(w, r, "payload", time.Time{}, bytes.NewReader(body))
			}))
			defer srv.Close()
			svc := downloadService(t)
			dir := svc.Snapshot().Directory
			if kind == "file" {
				_, err := svc.Add(t.Context(), srv.URL+"/file.bin", dir)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				plan := &application.MediaPlan{Tracks: [][]string{{srv.URL + "/piece"}}, WebVTT: kind == "subtitle"}
				sel := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: srv.URL + "/video.m3u8", Plan: plan, Extension: "mp4"}}
				if kind == "subtitle" {
					sel.Format = application.VideoFormat{URL: srv.URL + "/owner.mp4", Extension: "mp4"}
					sel.Subtitle = &application.VideoSubtitle{URL: srv.URL + "/subs.m3u8", Language: "en", Extension: "vtt", Plan: plan}
				}
				if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{sel}, dir, 0, application.NetworkSettings{}); err != nil {
					t.Fatal(err)
				}
			}
			tasks := svc.Snapshot().Tasks
			id := tasks[len(tasks)-1].ID
			mid := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "waiting_network" || v.Status == "error" })
			if mid.Status != "waiting_network" {
				t.Fatalf("data response ended the task: %s", mid.Failure)
			}
			end := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			b, err := os.ReadFile(end.Path)
			if err != nil || end.Status != "complete" || len(b) == 0 || kind == "file" && !bytes.Equal(b, media) || kind == "subtitle" && !strings.Contains(string(b), "Hello") {
				t.Fatal(end, err)
			}
		})
	}
}
