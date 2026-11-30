//go:build darwin && integration && desktop

package transfer_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

type desktopWindowState struct {
	Windows, ID       int
	Visible, Tray, OK bool
}

type nativeDesktop struct {
	input  io.WriteCloser
	output *json.Decoder
	cmd    *exec.Cmd
	exited chan struct{}
	log    string
	socket string
}

func waitDesktop(t *testing.T, description string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", description)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func launchDesktop(t *testing.T, exe, state, socketDir string) *nativeDesktop {
	t.Helper()
	engine, err := aria2.FindBinary()
	if err != nil {
		t.Fatal(err)
	}
	logfile, err := os.CreateTemp(t.TempDir(), "desktop-*.log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logfile.Close() })
	cmd := exec.Command(exe)
	socket := filepath.Join(socketDir, "ui.sock")
	cmd.Env = append(os.Environ(), "SKIFF_DATA_DIR="+state, "SKIFF_ARIA2_BINARY="+engine, "XDG_RUNTIME_DIR="+socketDir, "MYGO_LOCALE=en", "MYGO_AUTOMATION="+socket)
	cmd.Stderr = logfile
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	app := &nativeDesktop{input: input, output: json.NewDecoder(output), cmd: cmd, exited: make(chan struct{}), log: logfile.Name(), socket: socket}
	go func() { _ = cmd.Wait(); close(app.exited) }()
	t.Cleanup(func() {
		input.Close()
		select {
		case <-app.exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-app.exited
		}
	})
	waitDesktop(t, "queue and native engine startup", func() bool {
		b, _ := os.ReadFile(app.log)
		select {
		case <-app.exited:
			t.Fatalf("desktop exited during startup: %s", b)
		default:
		}
		return bytes.Contains(b, []byte(`"scope":"transfer.engine","operation":"start","outcome":"success"`))
	})
	return app
}

func (app *nativeDesktop) action(t *testing.T, command string) desktopWindowState {
	t.Helper()
	if _, err := fmt.Fprintln(app.input, command); err != nil {
		t.Fatal(command, err)
	}
	var result desktopWindowState
	reply := make(chan error, 1)
	go func() { reply <- app.output.Decode(&result) }()
	select {
	case err := <-reply:
		if err != nil || !result.OK {
			t.Fatalf("native %s: %+v, %v", command, result, err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("native action did not return:", command)
	}
	return result
}

func (app *nativeDesktop) waitExit(t *testing.T) {
	t.Helper()
	select {
	case <-app.exited:
	case <-time.After(12 * time.Second):
		t.Fatal("desktop did not quit")
	}
	log, _ := os.ReadFile(app.log)
	if !app.cmd.ProcessState.Success() || bytes.Contains(log, []byte(`"operation":"close","outcome":"failure"`)) {
		t.Fatalf("unclean desktop or engine exit: %s", log)
	}
}

func TestDesktopBackgroundDownloads(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "skiff-desktop-test")
	if out, err := exec.Command("go", "build", "-o", exe, "./testdata/desktop").CombinedOutput(); err != nil {
		t.Fatalf("build desktop driver: %v: %s", err, out)
	}
	// Keep the single-instance socket below macOS's path limit and separate from user sessions.
	socketDir, err := os.MkdirTemp("/tmp", "skiff-background-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(socketDir) })
	data := bytes.Repeat([]byte("Skiff desktop\n"), 1<<20)
	var sent atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/active.bin" {
			w = countingWriter{w, &sent}
		}
		http.ServeContent(slowWriter{w, r.Context()}, r, "file", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(server.Close)
	state, dir := t.TempDir(), t.TempDir()
	repo := persistence.Repository{Path: filepath.Join(state, "tasks.json")}
	const active = "0000000000000001"
	const paused = "0000000000000002"
	queue := application.State{Version: 1, Directory: dir}
	for _, item := range []struct{ id, name string }{{active, "active.bin"}, {paused, "paused.bin"}} {
		queue.Tasks = append(queue.Tasks, domain.Record{ID: item.id, Name: item.name, URL: server.URL + "/" + item.name, Directory: dir, Status: domain.Paused, ConnectionLimit: 1, DownloadLimit: 768 << 10})
	}
	if err := repo.Save(t.Context(), queue); err != nil {
		t.Fatal(err)
	}
	app := launchDesktop(t, exe, state, socketDir)
	first := app.action(t, "window")
	if first.Tray {
		t.Fatal("background downloads are off by default; the menu bar should be free")
	}
	app.press(t, "", "Settings")
	app.press(t, "", "Keep downloading when the window closes")
	waitDesktop(t, "committed background preference", func() bool {
		s, err := repo.Load(t.Context())
		return err == nil && s.Preferences.BackgroundDownloads
	})
	app.press(t, "", "All Tasks")
	rpc := testAria2RPC(t, state)
	read := func(id string) (string, int64) {
		t.Helper()
		var out struct{ Status, CompletedLength string }
		rpc("tellStatus", &out, id, []string{"status", "completedLength"})
		n, err := strconv.ParseInt(out.CompletedLength, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return out.Status, n
	}
	app.press(t, "", "Resume 2 tasks")
	waitDesktop(t, "both tasks receiving bytes", func() bool { _, a := read(active); _, p := read(paused); return min(a, p) >= 256<<10 })
	app.press(t, "paused.bin", "Pause download")
	waitDesktop(t, "manual pause", func() bool { s, _ := read(paused); return s == "paused" })
	_, stopped := read(paused)
	_, before := read(active)
	var engine struct{ SessionID string }
	rpc("getSessionInfo", &engine)
	app.action(t, "close")
	hidden := app.action(t, "window")
	if !first.Visible || hidden.Visible || !hidden.Tray || hidden.Windows != 1 || hidden.ID != first.ID {
		t.Fatalf("closing must hide the existing window: before %+v after %+v", first, hidden)
	}
	atClose := sent.Load()
	waitDesktop(t, "server sending while hidden", func() bool { return sent.Load()-atClose >= 768<<10 })
	for range 2 {
		app.action(t, "show")
		window := app.action(t, "window")
		if !window.Visible || window.ID != first.ID || window.Windows != 1 {
			t.Fatalf("tray did not restore the same single window: %+v", window)
		}
	}
	_, after := read(active)
	if s, p := read(paused); after <= before || s != "paused" || p != stopped {
		t.Fatalf("background transfer %d -> %d; paused transfer %s, %d -> %d", before, after, s, stopped, p)
	}
	waitDesktop(t, "new progress and manual pause in the reopened window", func() bool {
		progress, ok := app.control(t, "active.bin", "Download progress")
		_, resumable := app.control(t, "paused.bin", "Resume download")
		return ok && progress.Now != nil && *progress.Now*float64(len(data)) > float64(before) && resumable
	})
	var reopened struct{ SessionID string }
	rpc("getSessionInfo", &reopened)
	pids, err := exec.Command("pgrep", "-P", strconv.Itoa(app.cmd.Process.Pid), "-x", "aria2c").Output()
	engines := strings.Fields(string(pids))
	if err != nil || len(engines) != 1 || engine.SessionID == "" || engine != reopened {
		t.Fatalf("expected one unchanged aria2 process: %v %v", engines, err)
	}
	pid, _ := strconv.Atoi(engines[0])
	app.action(t, "close")
	app.action(t, "quit")
	app.waitExit(t)
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatalf("engine %d survived Quit: %v", pid, err)
	}
	saved, err := repo.Load(t.Context())
	if err != nil || len(saved.Tasks) != 2 {
		t.Fatalf("expected both tasks after quit, got %d: %v", len(saved.Tasks), err)
	}
	if saved.Tasks[0].Completed < after || saved.Tasks[1].Status != domain.Paused || saved.Tasks[1].Completed != stopped {
		t.Fatalf("saved active %d (last seen %d), paused %s %d (last seen %d)", saved.Tasks[0].Completed, after, saved.Tasks[1].Status, saved.Tasks[1].Completed, stopped)
	}
	next := launchDesktop(t, exe, state, socketDir)
	if w := next.action(t, "window"); !w.Visible || !w.Tray {
		t.Fatalf("relaunch should restore the main window and menu bar preference: %+v", w)
	}
	rpc = testAria2RPC(t, state)
	restored, err := repo.Load(t.Context())
	if err != nil || len(restored.Tasks) != 2 || restored.Tasks[0].ID != active || restored.Tasks[0].Completed < saved.Tasks[0].Completed || restored.Tasks[1].ID != paused || restored.Tasks[1].Completed != stopped {
		t.Fatalf("previous download progress missing after restart: %+v, %v", restored.Tasks, err)
	}
	// A freshly enqueued paused aria2 GID reports zero until it opens the file.
	// Check the progress actually displayed to the user against the saved bytes.
	for _, task := range restored.Tasks {
		s, _ := read(task.ID)
		if s != "paused" {
			t.Fatal("restored task should stay paused:", task.Name, s)
		}
		waitDesktop(t, "restored progress on "+task.Name, func() bool {
			progress, ok := next.control(t, task.Name, "Download progress")
			return ok && progress.Now != nil && math.Abs(*progress.Now-float64(task.Completed)/float64(task.Total)) < .0001
		})
	}
	next.press(t, "", "Settings")
	const switchLabel = "Keep downloading when the window closes"
	waitDesktop(t, "enabled background switch after launch", func() bool {
		control, ok := next.control(t, "", switchLabel)
		return ok && slices.Contains(control.States, "checked")
	})
	next.press(t, "", switchLabel)
	waitDesktop(t, "switch off in the settings window", func() bool {
		control, ok := next.control(t, "", switchLabel)
		return ok && !slices.Contains(control.States, "checked")
	})
	next.action(t, "close")
	next.waitExit(t)
	saved, err = repo.Load(t.Context())
	if err != nil || saved.Preferences.BackgroundDownloads {
		t.Fatalf("the disabled preference was not saved on close: %v", err)
	}
	t.Logf("same window %d and engine %d; active %d -> %d bytes; paused at %d; persisted %d bytes", first.ID, pid, before, after, stopped, restored.Tasks[0].Completed)
}
