//go:build integration

package transfer_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

func TestExclusiveCopyPreservesDestinationOnFailure(t *testing.T) {
	for _, scenario := range []struct{ replace, interrupt bool }{{false, true}, {true, true}, {true, false}} {
		replace := scenario.replace
		dest := filepath.Join(t.TempDir(), "output.mp4")
		started, resume := io.Pipe()
		interrupted := errors.New("transfer interrupted")
		done := make(chan error, 1)
		var input io.Reader = started
		if scenario.interrupt {
			input = io.MultiReader(started, iotest.ErrReader(interrupted))
		}
		go func() { done <- persistence.CopyNewFile(dest, input) }()
		// Once the read completes, the copier owns an open destination.
		if _, err := io.Copy(resume, strings.NewReader("partial data")); err != nil {
			t.Fatal(err)
		}
		if replace {
			if err := os.Rename(dest, dest+".moved"); err != nil {
				resume.Close()
				<-done
				// Windows filesystems can reject renaming an open file with ERROR_SHARING_VIOLATION.
				if runtime.GOOS == "windows" && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.Errno(32))) {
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
		wantErr := interrupted
		if !scenario.interrupt {
			wantErr = os.ErrExist
		}
		if err := <-done; !errors.Is(err, wantErr) {
			t.Fatalf("copy result %v, want %v", err, wantErr)
		}
		got, err := os.ReadFile(dest)
		want := "partial data"
		if replace {
			want = "someone else's file"
		}
		if err != nil || string(got) != want {
			t.Fatalf("replacement=%t, output %q, %v", replace, got, err)
		}
	}
}
