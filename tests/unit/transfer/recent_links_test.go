package transfer_test

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/domain"
	"skiff/internal/contexts/transfer/presentation"
)

func TestRecentLinksMenuFillsOrAppendsWithoutStarting(t *testing.T) {
	repo := &fakeRepo{state: application.State{Tasks: []domain.Record{
		{ID: "old", Name: "旧文件.zip", URL: "https://old.test/get?file=1", Status: domain.Complete},
		{ID: "new", Name: "新文件.pdf", URL: "https://new.test/file.pdf?signature=test", Status: domain.Complete},
		{ID: "bt", Name: "种子", URL: "magnet:?xt=test", TorrentHash: "abc", Status: domain.Complete},
	}}}
	engine := &fakeEngine{}
	s := service(t, engine, repo)
	v := presentation.New(s, presentation.Actions{})
	v.Snapshot = s.Snapshot()
	v.OpenNew()
	tt := interactionScene(v, 800, 560)
	recent := sourceBounds(t, tt, ui.RoleMenuButton, "最近链接")
	advanced := sourceBounds(t, tt, ui.RoleButton, "高级选项")
	if recent.Y != advanced.Y || recent.X+recent.W > advanced.X || advanced.X-(recent.X+recent.W) > 12 {
		t.Fatalf("recent links %v should sit immediately left of advanced %v", recent, advanced)
	}
	chooseSource(t, tt, "最近链接")
	panel := sourceBounds(t, tt, ui.RoleMenu, "")
	if panel.Y < recent.Y+recent.H-1 {
		t.Fatalf("menu should open below the trigger: %v / %v", panel, recent)
	}
	old, ok := tt.AccessByRole(ui.RoleMenuItem, "旧文件.zip")
	newest, found := tt.AccessByRole(ui.RoleMenuItem, "新文件.pdf")
	if !ok || !found || newest.Bounds.Y >= old.Bounds.Y || !strings.Contains(newest.Description, "new.test") {
		t.Fatalf("missing filenames, domains or newest-first order: %+v / %+v", newest, old)
	}
	if _, ok := tt.AccessByRole(ui.RoleMenuItem, "种子"); ok {
		t.Fatal("magnet in link history")
	}
	tt.Key(0, ui.KeyHome)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if v.URLs != "https://new.test/file.pdf?signature=test" || !tt.Focused("下载链接") {
		t.Fatalf("keyboard choice did not fill the focused editor: %q", v.URLs)
	}
	for _, ending := range []string{"", "\n"} {
		v.URLs = "https://draft.test/a" + ending
		tt.Frame()
		chooseSource(t, tt, "最近链接")
		chooseSource(t, tt, "旧文件.zip")
		if v.URLs != "https://draft.test/a\nhttps://old.test/get?file=1" || !v.DialogOpen || v.Busy || len(engine.enqueued) != 0 {
			t.Fatalf("choice should only append to the draft: %q", v.URLs)
		}
	}
	chooseSource(t, tt, "高级选项")
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "最近链接"); ok {
		t.Fatal("history is active in advanced options")
	}
	chooseSource(t, tt, "返回链接")
	chooseSource(t, tt, "BT")
	if _, ok := tt.AccessByRole(ui.RoleMenuButton, "最近链接"); ok {
		t.Fatal("history is active on the BT tab")
	}
}

func TestRecentLinksRetainFiveDistinctCommittedSources(t *testing.T) {
	repo := &fakeRepo{}
	s := service(t, &fakeEngine{}, repo)
	dir := t.TempDir()
	for i := range 6 {
		if _, err := s.Add(t.Context(), fmt.Sprintf("https://files.test/%d.zip", i), dir); err != nil {
			t.Fatal(err)
		}
	}
	const reused = "https://files.test/2.zip"
	if _, err := s.AddWithOptions(t.Context(), reused, t.TempDir(), application.AddOptions{OutputName: "renamed.zip"}); err != nil {
		t.Fatal(err)
	}
	for _, task := range s.Snapshot().Tasks {
		if err := s.Execute(t.Context(), task.ID, application.Remove); err != nil {
			t.Fatal(err)
		}
	}
	repo.saveErr = errors.New("disk error")
	if n, err := s.Add(t.Context(), "https://files.test/uncommitted", dir); n != 0 || err == nil {
		t.Fatal("expected a failed queue write")
	}
	repo.saveErr = nil
	if err := s.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := presentation.New(service(t, &fakeEngine{}, repo), presentation.Actions{})
	v.Snapshot = v.API.Snapshot()
	v.OpenNew()
	tt := interactionScene(v, 800, 560)
	chooseSource(t, tt, "最近链接")
	var names []string
	for _, node := range tt.AccessAll() {
		if node.Role == ui.RoleMenuItem {
			names = append(names, node.Name)
		}
	}
	if got := strings.Join(names, ","); got != "renamed.zip,5.zip,4.zip,3.zip,1.zip" {
		t.Fatalf("saved history after removing tasks and reopening: %s", got)
	}
}

func TestRecentLinksUseReportedFilenameAndKeepSameNamedSourcesDistinct(t *testing.T) {
	engine := &fakeEngine{}
	s := service(t, engine, &fakeRepo{})
	first, second := "https://one.test/get?id=1", "https://two.test/get?id=2"
	if _, err := s.Add(t.Context(), first+"\n"+second, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, task := range s.Snapshot().Tasks {
		engine.observed = append(engine.observed, application.Observation{ID: task.ID, Status: "complete", Name: "release.zip"})
	}
	if err := s.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := presentation.New(s, presentation.Actions{})
	v.Snapshot = s.Snapshot()
	v.OpenNew()
	tt := interactionScene(v, 800, 560)
	chooseSource(t, tt, "最近链接")
	tt.Key(0, ui.KeyHome)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	chooseSource(t, tt, "最近链接")
	tt.Key(0, ui.KeyEnd)
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if v.URLs != second+"\n"+first || v.Snapshot.RecentLinks[0].Name != "release.zip" {
		t.Fatalf("same filename should still select distinct original links: %q, %+v", v.URLs, v.Snapshot.RecentLinks)
	}
}

func TestRecentLinksEmptyStateAndDismiss(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.OpenNew()
	tt := interactionScene(v, 800, 560)
	chooseSource(t, tt, "最近链接")
	if item, ok := tt.AccessByRole(ui.RoleMenuItem, "暂无最近链接"); !ok || !item.Disabled {
		t.Fatal("empty history should explain itself")
	}
	tt.Key(0, ui.KeyEscape)
	if !v.DialogOpen || v.URLs != "" || !tt.Focused("最近链接") {
		t.Fatal("dismissing history should return to the same form and trigger")
	}
}

func TestRenderRecentLinksMenuTransition(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		v := presentation.New(nil, presentation.Actions{})
		v.Ready = true
		v.OpenNew()
		tt := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
		tt.Advance(time.Second)
		trigger := sourceBounds(t, tt, ui.RoleMenuButton, "最近链接")
		r := image.Rect(int(trigger.X+trigger.W)-110, int(trigger.Y+trigger.H)+5, int(trigger.X+trigger.W)-4, int(trigger.Y+trigger.H)+30)
		idle := renderedRegion(tt, r)
		chooseSource(t, tt, "最近链接")
		tt.Advance(45 * time.Millisecond)
		mid := renderedRegion(tt, r)
		midBounds := sourceBounds(t, tt, ui.RoleMenu, "")
		tt.Advance(time.Second)
		end := renderedRegion(tt, r)
		// MyGo preserves a fade in both modes; reduced motion removes translation and scale.
		if bytes.Equal(idle, end) || bytes.Equal(mid, end) || bytes.Equal(idle, mid) ||
			(reduced && midBounds != sourceBounds(t, tt, ui.RoleMenu, "")) {
			t.Errorf("menu rendering did not respect reduced motion = %v", reduced)
		}
	}
}
