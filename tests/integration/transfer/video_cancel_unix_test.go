//go:build integration && unix

package transfer_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"skiff/internal/contexts/transfer/application"
)

func TestCancelWhilePreparingCachedVideoTrack(t *testing.T) {
	sample := filepath.Join(t.TempDir(), "sample.ts")
	mediaTool(t, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=128x96:rate=4", "-t", "1", "-c:v", "libx264", "-f", "mpegts", sample)
	for _, cmd := range []application.Command{application.Pause, application.Remove} {
		t.Run(string(cmd), func(t *testing.T) {
			svc, _, state := downloadServiceWithClient(t)
			const id = "0000000000000001"
			cache := filepath.Join(state, "media", id)
			if err := os.MkdirAll(filepath.Join(cache, "pieces"), 0700); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(cache, "ready")
			if err := os.WriteFile(ready, nil, 0600); err != nil {
				t.Fatal(err)
			}
			// A paced local reader makes the copy observable without allocating a huge file.
			piece := filepath.Join(cache, "pieces", "0-0")
			if err := unix.Mkfifo(piece, 0600); err != nil {
				t.Fatal(err)
			}
			stream, err := os.OpenFile(piece, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if _, err := stream.Write([]byte("first chunk")); err != nil {
				t.Fatal(err)
			}
			const source = "http://127.0.0.1/clip.m3u8"
			selection := application.VideoSelection{Title: "Clip", Format: application.VideoFormat{URL: source, Extension: "mp4", Plan: &application.MediaPlan{Tracks: [][]string{{source}}}}}
			if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{selection}, svc.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
				t.Fatal(err)
			}
			awaitTask(t, svc, id, func(v application.TaskDTO) bool {
				files, _ := filepath.Glob(filepath.Join(cache, "merge-*", "0"))
				if len(files) == 1 {
					info, err := os.Stat(files[0])
					return v.Merging && err == nil && info.Size() > 0
				}
				return false
			})
			done := make(chan error, 1)
			go func() { done <- svc.Execute(t.Context(), id, cmd) }()
			timeout := time.NewTimer(2 * time.Second)
			defer timeout.Stop()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
		copying:
			for {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
					break copying
				case <-tick.C:
					if _, err := stream.Write([]byte("another chunk")); err != nil {
						t.Fatal(err)
					}
				case <-timeout.C:
					stream.Close()
					<-done
					t.Fatal("command waited for the entire track instead of interrupting the copy")
				}
			}
			stream.Close()
			if cmd == application.Remove {
				if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) || len(svc.Snapshot().Tasks) != 0 {
					t.Fatal("removed transfer retained its cache or queue entry", err)
				}
				return
			}
			if _, err := os.Stat(ready); err != nil || svc.Snapshot().Tasks[0].Status != "paused" {
				t.Fatal("pause lost the ready checkpoint", err)
			}
			if err := os.Remove(piece); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(sample)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(piece, body, 0600); err != nil {
				t.Fatal(err)
			}
			if err := svc.Execute(t.Context(), id, application.Resume); err != nil {
				t.Fatal(err)
			}
			row := awaitTask(t, svc, id, func(v application.TaskDTO) bool { return v.Status == "complete" })
			mediaTool(t, "ffprobe", "-v", "error", row.Path)
		})
	}
}

func TestRemovalWaitsForInFlightPieceWriter(t *testing.T) {
	t.Parallel()
	svc, _, state := downloadServiceWithClient(t)
	const id = "0000000000000001"
	pieces := filepath.Join(state, "media", id, "pieces")
	if err := os.MkdirAll(pieces, 0700); err != nil {
		t.Fatal(err)
	}
	// Pause the route inside its current piece operation while it reads a cached part.
	fifo := filepath.Join(pieces, "0-0")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	const address = "http://127.0.0.1/clip"
	f := application.VideoFormat{URL: address + ".m3u8", Extension: "mp4", Plan: &application.MediaPlan{Tracks: [][]string{{address + "1.ts", address + "2.ts"}}}}
	if _, err := svc.AddVideos(t.Context(), []application.VideoSelection{{Title: "Clip", Format: f}}, svc.Snapshot().Directory, 0, application.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	var writer *os.File
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
		var err error
		writer, err = os.OpenFile(fifo, os.O_WRONLY|unix.O_NONBLOCK, 0)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.ENXIO) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if writer == nil {
		t.Fatal("route did not start its piece operation")
	}
	defer writer.Close()
	done := make(chan error, 1)
	go func() { done <- svc.Execute(t.Context(), id, application.Remove) }()
	// The engine cannot finish deleting while the old route still owns its files.
	select {
	case err := <-done:
		t.Fatalf("deletion returned with an in-flight piece writer: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	writer.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("removal did not finish after releasing the writer")
	}
	if _, err := os.Stat(filepath.Dir(pieces)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cache survived completed removal", err)
	}
}

func TestCopiedScratchOnReplacementDirectoryCannotAcknowledgeOriginal(t *testing.T) {
	t.Parallel()
	_, client, state := downloadServiceWithClient(t)
	const id, token = "000000000000001e", "copied-owner-token"
	cache := filepath.Join(state, "media", id)
	dir := filepath.Join(t.TempDir(), "destination")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	makeCopy := func() {
		work := filepath.Join(dir, ".skiff-work-"+token)
		if err := os.MkdirAll(work, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "owner"), []byte(token), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "payload"), []byte("unfinished"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	makeCopy()
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]string{"Directory": dir, "Token": token, "DirectoryID": fmt.Sprintf("%x:%x", st.Dev, st.Ino)})
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(cache, "scratch.json")
	if err := os.WriteFile(journal, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-original"); err != nil {
		t.Fatal(err)
	}
	makeCopy()
	if err := client.DiscardMedia(id); err == nil {
		t.Error("used backup's marker to acknowledge original")
	}
	if _, err := os.Stat(journal); err != nil {
		t.Error("lost ownership journal", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".skiff-work-"+token, "payload")); err != nil {
		t.Error("changed replacement directory", err)
	}
	if err := os.Rename(dir, dir+"-copy"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+"-original", dir); err != nil {
		t.Fatal(err)
	}
	if err := client.DiscardMedia(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".skiff-work-"+token)); !os.IsNotExist(err) {
		t.Fatal("left original scratch", err)
	}
}
