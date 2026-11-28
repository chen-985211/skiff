//go:build integration

package transfer_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveRecoversOnlyOwnedMuxScratch(t *testing.T) {
	t.Parallel()
	_, client, state := downloadServiceWithClient(t)
	const id = "00000000000000af"
	dir := t.TempDir()
	cache := filepath.Join(state, "media", id)
	for _, mode := range []string{"owned", "unrelated marker", "unrelated contents", "directory swapped"} {
		t.Run(mode, func(t *testing.T) {
			token := "an-owned-random-token"
			work := filepath.Join(dir, ".skiff-work-"+token)
			if err := os.MkdirAll(cache, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(work) })
			data, _ := json.Marshal(map[string]string{"Directory": dir, "Token": token})
			if err := os.WriteFile(filepath.Join(cache, "scratch.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			marker := token
			if mode == "unrelated marker" {
				marker = "other owner"
			}
			if err := os.WriteFile(filepath.Join(work, "owner"), []byte(marker), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(work, "payload"), []byte("unfinished mux"), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "unrelated contents" {
				if err := os.WriteFile(filepath.Join(work, "note"), []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "directory swapped" {
				if err := os.Rename(dir, dir+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := client.DiscardMedia(id); err == nil {
					t.Error("acknowledged cleanup on another directory")
				}
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(dir+"-original", dir); err != nil {
					t.Fatal(err)
				}
			}
			if err := client.DiscardMedia(id); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "owned", "directory swapped":
				if _, err := os.Stat(work); !os.IsNotExist(err) {
					t.Fatal("left the old destination spool", err)
				}
			case "unrelated marker":
				if _, err := os.Stat(filepath.Join(work, "payload")); err != nil {
					t.Fatal("removed another owner's file", err)
				}
			case "unrelated contents":
				if got, err := os.ReadFile(filepath.Join(work, "note")); err != nil || string(got) != "keep" {
					t.Fatal("removed user's note", err)
				}
				if _, err := os.Stat(filepath.Join(work, "payload")); !os.IsNotExist(err) {
					t.Fatal("left the old mux", err)
				}
			}
		})
	}
}
