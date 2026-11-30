package transfer_test

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
)

func TestFlushingQueueSavesBytesReceivedSinceLastPoll(t *testing.T) {
	engine, repo := &fakeEngine{}, &fakeRepo{}
	s := service(t, engine, repo)
	if _, err := s.Add(t.Context(), "http://localhost/file.bin", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	id := s.Snapshot().Tasks[0].ID
	engine.observed = []application.Observation{{ID: id, Status: "active", Total: 1000, Completed: 476}}
	if err := s.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := repo.state.Tasks[0].Completed; got != 476 {
		t.Fatalf("saved %d bytes on quit, engine had received 476", got)
	}
	engine.observeErr = errors.New("engine disconnected")
	saves := repo.saves
	if err := s.Flush(t.Context()); !errors.Is(err, engine.observeErr) || repo.saves != saves+1 || repo.state.Tasks[0].Completed != 476 {
		t.Fatalf("expected the known queue to be saved when the last poll failed: %v", err)
	}
}

func TestBackgroundDownloadsSettingPersistsAndRollsBack(t *testing.T) {
	const label = "关窗后继续下载"
	repo := &fakeRepo{}
	s := service(t, &fakeEngine{}, repo)
	done := make(chan func(), 1)
	v := presentation.New(s, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.Snapshot = s.Snapshot()
	tt := interactionScene(v, 1020, 680)
	chooseSource(t, tt, "设置")
	check := func(want bool) {
		t.Helper()
		item, ok := tt.AccessByRole(ui.RoleSwitch, label)
		if !ok || item.Disabled || item.Checked != want {
			t.Fatalf("expected available background switch checked=%t, got %+v", want, item)
		}
	}
	finish := func() {
		t.Helper()
		select {
		case f := <-done:
			f()
			tt.Frame()
		case <-time.After(3 * time.Second):
			t.Fatal("background preference did not finish saving")
		}
	}
	check(false)
	chooseSource(t, tt, label)
	check(true)
	if v.Busy {
		t.Fatal("saving a background preference blocked the rest of the window")
	}
	finish()
	s = service(t, &fakeEngine{}, repo)
	v = presentation.New(s, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.Snapshot = s.Snapshot()
	tt = interactionScene(v, 1020, 680)
	chooseSource(t, tt, "设置")
	check(true)
	repo.saveErr = errors.New("disk full")
	var closeCalled, keepRunning bool
	v.Actions.BackgroundDownloadsChanged = func(enabled bool) { keepRunning = enabled }
	chooseSource(t, tt, label)
	check(false)
	v.AfterBackgroundDownloadsSaved(func() { closeCalled = true })
	if closeCalled {
		t.Fatal("closing used an uncommitted preference")
	}
	finish()
	check(true)
	if !closeCalled || !keepRunning || !tt.HasText("保存任务失败") {
		t.Fatal("closing after a failed save should use the last saved preference and show the error")
	}
	repo.saveErr = nil
	chooseSource(t, tt, label)
	finish()
	check(false)
}

func TestClosingDuringBackgroundDownloadsSaveUsesLastClick(t *testing.T) {
	s := service(t, &fakeEngine{}, &fakeRepo{})
	done := make(chan func(), 1)
	var applied []bool
	v := presentation.New(s, presentation.Actions{
		Dispatch:                   func(f func()) { done <- f },
		BackgroundDownloadsChanged: func(on bool) { applied = append(applied, on) },
	})
	tt := interactionScene(v, 1020, 680)
	chooseSource(t, tt, "设置")
	chooseSource(t, tt, "关窗后继续下载")
	chooseSource(t, tt, "关窗后继续下载")
	closed := 0
	v.AfterBackgroundDownloadsSaved(func() { closed++ })
	v.AfterBackgroundDownloadsSaved(func() { closed++ })
	for i := range 2 {
		if closed != 0 || len(applied) != 0 {
			t.Fatalf("close ran before save %d completed", i+1)
		}
		select {
		case f := <-done:
			f()
		case <-time.After(3 * time.Second):
			t.Fatal("background preference did not settle")
		}
	}
	if closed != 1 || len(applied) != 1 || applied[0] || s.Snapshot().Preferences.BackgroundDownloads {
		t.Fatalf("expected a single close with the switch off, got %d closes and %v choices", closed, applied)
	}
}

func TestUnavailableTrayExplainsWhyBackgroundDownloadsAreDisabled(t *testing.T) {
	s := service(t, &fakeEngine{}, &fakeRepo{})
	if err := s.SetBackgroundDownloads(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	v := presentation.New(s, presentation.Actions{TrayUnavailable: true})
	v.Snapshot = s.Snapshot()
	tt := interactionScene(v, 1020, 680)
	chooseSource(t, tt, "设置")
	sw, ok := tt.AccessByRole(ui.RoleSwitch, "关窗后继续下载")
	if !ok || !sw.Disabled || sw.Checked || !tt.HasText(sw.Description) || sw.Description == "" {
		t.Fatalf("expected an unavailable switch with a visible explanation: %+v", sw)
	}
}

func TestRenderBackgroundDownloadsSwitchMotion(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprintf("reduced=%t", reduced), func(t *testing.T) {
			v := presentation.New(service(t, &fakeEngine{}, &fakeRepo{}), presentation.Actions{})
			tt := ui.NewTesterWith(v.Render, 900, 600, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
			chooseSource(t, tt, "设置")
			tt.Advance(time.Second)
			bounds := sourceBounds(t, tt, ui.RoleSwitch, "关窗后继续下载")
			sample := func() []byte {
				img := tt.Image()
				y := int(bounds.Y + bounds.H/2)
				row := img.PixOffset(int(bounds.X)+2, y)
				end := img.PixOffset(int(bounds.X+bounds.W)-2, y)
				return bytes.Clone(img.Pix[row:end])
			}
			start := sample()
			v.Snapshot.Preferences.BackgroundDownloads = true
			tt.Frame()
			tt.Advance(55 * time.Millisecond)
			mid := sample()
			tt.Advance(time.Second)
			end := sample()
			if bytes.Equal(start, end) || bytes.Equal(start, mid) || bytes.Equal(mid, end) != reduced {
				t.Fatal("the rendered switch did not respect the motion preference")
			}
		})
	}
}
