//go:build integration

package transfer_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

func TestExclusiveCopyCleansOnlyItsOwnPartialFile(t *testing.T) {
	for _, replace := range []bool{false, true} {
		dest := filepath.Join(t.TempDir(), "output.mp4")
		started, resume := io.Pipe()
		interrupted := errors.New("transfer interrupted")
		done := make(chan error, 1)
		go func() { done <- persistence.CopyNewFile(dest, io.MultiReader(started, iotest.ErrReader(interrupted))) }()
		// Once the read completes, the copier owns an open destination.
		if _, err := io.Copy(resume, strings.NewReader("partial data")); err != nil {
			t.Fatal(err)
		}
		if replace {
			if err := os.Rename(dest, dest+".moved"); err != nil {
				resume.Close()
				<-done
				if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
					t.Skip("the filesystem prevents replacing an open destination")
				}
				t.Fatal(err)
			}
			if err := os.WriteFile(dest, []byte("someone else's file"), 0600); err != nil {
				resume.Close()
				<-done
				t.Fatal(err)
			}
		}
		resume.Close()
		if err := <-done; !errors.Is(err, interrupted) {
			t.Fatal(err)
		}
		got, err := os.ReadFile(dest)
		if replace && (err != nil || string(got) != "someone else's file") || !replace && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("replacement=%t, output %q, %v", replace, got, err)
		}
	}
}
