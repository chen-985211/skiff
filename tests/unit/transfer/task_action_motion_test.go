package transfer_test

import (
	"context"
	"fmt"
	"image/color"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/presentation"
)

type pendingRetryAPI struct {
	*application.Service
	started, release chan struct{}
}

func (a *pendingRetryAPI) Execute(ctx context.Context, id string, command application.Command) error {
	if command == application.Retry {
		close(a.started)
		select {
		case <-a.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return a.Service.Execute(ctx, id, command)
}

func TestRenderPendingRetryKeepsOtherTaskActionsAvailable(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprintf("reduced_motion=%t", reduced), func(t *testing.T) {
			directory := t.TempDir()
			repo := &fakeRepo{state: application.State{Version: 1, Tasks: []domain.Record{
				{ID: "slow", URL: "https://example.org/slow.zip", Name: "slow.zip", Directory: directory, Status: domain.Failed},
			}}}
			svc := service(t, &fakeEngine{}, repo)
			if _, err := svc.Add(t.Context(), "https://example.org/other.zip", directory); err != nil {
				t.Fatal(err)
			}
			api := &pendingRetryAPI{Service: svc, started: make(chan struct{}), release: make(chan struct{})}
			dispatch := make(chan func(), 2)
			view := presentation.New(api, presentation.Actions{Context: t.Context(), Dispatch: func(fn func()) { dispatch <- fn }})
			view.Snapshot = svc.Snapshot()
			scene := ui.NewTesterWith(view.Render, 1040, 680, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
			scene.SetLocale("zh-CN")
			scene.Advance(time.Second)
			button := func(name string) ui.AccessInfo {
				t.Helper()
				item, ok := scene.AccessByRole(ui.RoleButton, name)
				if !ok {
					t.Fatalf("button %q is missing", name)
				}
				return item
			}
			pause := button("暂停下载")
			retry := button("重试下载")
			pixels := func(r ui.Rect) []color.RGBA {
				img := scene.Image()
				var sample []color.RGBA
				for y := int(r.Y); y < int(r.Y+r.H); y++ {
					for x := int(r.X); x < int(r.X+r.W); x++ {
						sample = append(sample, img.RGBAAt(x, y))
					}
				}
				return sample
			}
			before := pixels(pause.Bounds)
			if err := scene.Click("重试下载"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-api.started:
			case <-time.After(3 * time.Second):
				t.Fatal("retry did not start")
			}
			for _, duration := range []time.Duration{0, 72 * time.Millisecond, time.Second} {
				scene.Advance(duration)
				if current := button("重试下载"); current.Bounds != retry.Bounds || !current.Disabled {
					t.Fatalf("pending retry moved or could submit twice: %+v", current)
				}
				if current := button("暂停下载"); current.Bounds != pause.Bounds || current.Disabled || !slices.Equal(before, pixels(pause.Bounds)) {
					t.Fatalf("unrelated pause changed while waiting for retry: %+v", current)
				}
			}
			if err := scene.Click("暂停下载"); err != nil {
				t.Fatal(err)
			}
			update := func() func() {
				t.Helper()
				select {
				case fn := <-dispatch:
					return fn
				case <-time.After(3 * time.Second):
					t.Fatal("task did not finish")
					return nil
				}
			}
			paused := update()
			close(api.release)
			update()()
			// The earlier pause snapshot arrives after the retry snapshot.
			paused()
			scene.Frame()
			if got := view.Snapshot.Tasks; got[0].Status != "waiting" || got[1].Status != "paused" {
				t.Fatalf("a late callback replaced newer task state: %+v", got)
			}
			if button("继续下载").Disabled {
				t.Fatal("paused task did not become interactive")
			}
		})
	}
}
