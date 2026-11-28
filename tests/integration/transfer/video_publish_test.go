//go:build integration

package transfer_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"skiff/internal/contexts/transfer/application"
)

func TestMergedVideoPublishesWithoutOverwriting(t *testing.T) {
	source := t.TempDir()
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-t", "1", "-c:v", "libx264", "-f", "mpegts", filepath.Join(source, "clip.ts"))
	for _, fs := range []string{"native", "exfat"} {
		t.Run(fs, func(t *testing.T) {
			dest := t.TempDir()
			if fs == "exfat" {
				if runtime.GOOS != "darwin" {
					t.Skip("the disk image fixture uses macOS hdiutil")
				}
				image := filepath.Join(t.TempDir(), "disk.dmg")
				if out, err := exec.Command("hdiutil", "create", "-quiet", "-size", "32m", "-fs", "ExFAT", "-volname", "SkiffTest", image).CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
				if out, err := exec.Command("hdiutil", "attach", "-quiet", "-nobrowse", "-mountpoint", dest, image).CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
				t.Cleanup(func() {
					if out, err := exec.Command("hdiutil", "detach", "-quiet", dest).CombinedOutput(); err != nil {
						t.Error(err, string(out))
					}
				})
			}
			release := make(chan struct{})
			files := http.FileServer(http.Dir(source))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-release:
					files.ServeHTTP(w, r)
				case <-r.Context().Done():
				}
			}))
			defer server.Close()
			s := downloadService(t)
			format := application.VideoFormat{URL: server.URL + "/playlist.m3u8", Extension: "mp4", Plan: &application.MediaPlan{Tracks: [][]string{{server.URL + "/clip.ts"}}}}
			_, err := s.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: format}}, dest, 0, application.NetworkSettings{})
			// Occupy the reserved name after enqueue, before the mux output is published.
			original := filepath.Join(dest, "Clip.mp4")
			writeErr := os.WriteFile(original, []byte("keep this file"), 0600)
			close(release)
			if err != nil || writeErr != nil {
				t.Fatal(err, writeErr)
			}
			row := awaitTask(t, s, s.Snapshot().Tasks[0].ID, func(v application.TaskDTO) bool { return v.Status == "complete" || v.Status == "error" })
			if row.Status != "complete" || filepath.Base(row.Path) != "Clip.1.mp4" {
				t.Fatalf("publishing alongside an existing file: %+v", row)
			}
			if names, err := filepath.Glob(filepath.Join(dest, "Clip*.mp4")); err != nil || len(names) != 2 {
				t.Fatalf("unexpected number of published files: %d, %v", len(names), err)
			}
			if got, err := os.ReadFile(original); err != nil || string(got) != "keep this file" {
				t.Fatalf("original contents %q, %v", got, err)
			}
			if stream := mediaTool(t, "ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0", row.Path); strings.TrimSpace(stream) != "video" {
				t.Fatalf("unexpected output streams %q", stream)
			}
		})
	}
}
