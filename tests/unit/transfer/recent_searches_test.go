package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
)

func TestSearchHistoryReopensOriginalPageAndRemovesOneEntry(t *testing.T) {
	const course = "https://school.test/continuing-education/courses/engineering/resources/lectures?semester=fall"
	const catalog = "https://media.test/catalog"
	const file = "https://cdn.test/lesson.pdf"
	var attachments, videos []string
	repo := &fakeRepo{}
	s := application.New(&fakeEngine{}, repo, t.TempDir(), func() string { return "task" },
		application.WithAttachmentReader(func(_ context.Context, source string, _ application.NetworkSettings) ([]application.Attachment, error) {
			attachments = append(attachments, source)
			return []application.Attachment{{URL: file, Title: "讲义", Filename: "lesson.pdf"}}, nil
		}),
		application.WithVideoReader(func(_ context.Context, source string, _ application.NetworkSettings) ([]application.PageVideo, error) {
			videos = append(videos, source)
			return nil, nil
		}))
	if err := s.Open(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(t.Context(), file, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	done := make(chan func(), 1)
	v := presentation.New(s, presentation.Actions{Dispatch: func(fn func()) { done <- fn }})
	v.Snapshot = s.Snapshot()
	v.OpenNew()
	tt := interactionScene(v, 800, 560)
	lookup := func(source, action string) {
		v.URLs = source
		tt.Frame()
		chooseSource(t, tt, "查找网页内容")
		chooseSource(t, tt, action)
		attachmentCompletion(t, done)()
		tt.Frame()
		chooseSource(t, tt, "返回链接")
	}
	lookup(course, "查找附件")
	lookup(catalog, "查找视频")
	v.URLs = "https://unsubmitted.test/"
	tt.Frame()
	field := sourceBounds(t, tt, ui.RoleTextField, "下载链接")
	chooseSource(t, tt, "最近查找")
	for _, excluded := range []string{"lesson.pdf", file, v.URLs} {
		if _, shown := tt.AccessByRole(ui.RoleMenuItem, excluded); shown {
			t.Fatalf("unexpected history item %s", excluded)
		}
	}
	entry, ok := tt.AccessByRole(ui.RoleMenuItem, course)
	if !ok || !strings.Contains(entry.Description, "查找附件") || !strings.Contains(entry.Description, "Delete") {
		t.Error("history row should announce the action and the removal key")
	}
	menu := sourceBounds(t, tt, ui.RoleMenu, "")
	if menu.X < field.X-1 {
		t.Errorf("long URL made history extend past the editor: %v / %v", menu, field)
	}
	first := sourceBounds(t, tt, ui.RoleMenuItem, catalog)
	second := sourceBounds(t, tt, ui.RoleMenuItem, course)
	if first.Y >= second.Y {
		t.Fatal("expected most recent search first")
	}
	chooseSource(t, tt, course)
	attachmentCompletion(t, done)()
	tt.Frame()
	if !tt.HasText("讲义") || v.URLs != course || len(attachments) != 2 || attachments[1] != course || len(s.Snapshot().Tasks) != 1 {
		t.Fatalf("expected a fresh attachment lookup for the original page, got %v, %q", attachments, v.URLs)
	}
	chooseSource(t, tt, "返回链接")
	chooseSource(t, tt, "最近查找")
	chooseSource(t, tt, "移除 "+course)
	attachmentCompletion(t, done)()
	tt.Frame()
	if _, found := tt.AccessByRole(ui.RoleMenuItem, course); found || len(attachments) != 2 || v.URLs != course || v.Busy {
		t.Fatal("delete touched the draft or re-ran the lookup")
	}
	if _, found := tt.AccessByRole(ui.RoleMenuItem, catalog); !found {
		t.Fatal("removing one search dismissed the menu or removed the other search")
	}
	tt.Key(0, ui.KeyHome)
	tt.Key(0, ui.KeyEnter)
	attachmentCompletion(t, done)()
	tt.Frame()
	if len(videos) != 2 || videos[1] != catalog || len(s.Snapshot().Tasks) != 1 {
		t.Fatal("expected a fresh video search without starting a download")
	}
	chooseSource(t, tt, "返回链接")
	chooseSource(t, tt, "最近查找")
	tt.Key(0, ui.KeyHome)
	tt.Key(0, ui.KeyDelete)
	attachmentCompletion(t, done)()
	tt.Frame()
	if _, found := tt.AccessByRole(ui.RoleMenuItem, "暂无最近查找"); !found || len(videos) != 2 {
		t.Fatal("keyboard deletion should leave an empty menu")
	}

}

func TestRecentSearchesEmptyStateAndDismiss(t *testing.T) {
	v := presentation.New(nil, presentation.Actions{})
	v.Ready = true
	v.OpenNew()
	tt := interactionScene(v, 800, 560)
	chooseSource(t, tt, "最近查找")
	if item, ok := tt.AccessByRole(ui.RoleMenuItem, "暂无最近查找"); !ok || !item.Disabled {
		t.Fatal("empty history should explain itself")
	}
	tt.Key(0, ui.KeyEscape)
	if !v.DialogOpen || v.URLs != "" || !tt.Focused("最近查找") {
		t.Fatal("dismissing history should return to the same form and trigger")
	}
}

func TestRenderRecentSearchesMenuTransition(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		v := presentation.New(nil, presentation.Actions{})
		v.Ready = true
		v.OpenNew()
		tt := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
		tt.Advance(time.Second)
		trigger := sourceBounds(t, tt, ui.RoleMenuButton, "最近查找")
		r := image.Rect(int(trigger.X+trigger.W)-110, int(trigger.Y+trigger.H)+5, int(trigger.X+trigger.W)-4, int(trigger.Y+trigger.H)+30)
		idle := renderedRegion(tt, r)
		chooseSource(t, tt, "最近查找")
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

func TestRecentSearchRemovalFailureCanRetryInPlace(t *testing.T) {
	const page = "https://course.test/chapter"
	repo := &fakeRepo{state: application.State{SearchHistory: application.SearchHistory{{URL: page}}}}
	s := service(t, &fakeEngine{}, repo)
	done := make(chan func(), 1)
	v := presentation.New(s, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.Snapshot = s.Snapshot()
	v.OpenNew()
	v.FormError = application.ErrInvalidDirectory
	tt := interactionScene(v, 800, 560)
	chooseSource(t, tt, "最近查找")
	repo.saveErr = errors.New("disk full")
	chooseSource(t, tt, "移除 "+page)
	attachmentCompletion(t, done)()
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleMenuItem, "未能移除记录，请重试"); !ok || v.FormError != application.ErrInvalidDirectory {
		t.Fatal("failed removal should report an error in history and preserve the form")
	}
	repo.saveErr = nil
	chooseSource(t, tt, "移除 "+page)
	attachmentCompletion(t, done)()
	tt.Frame()
	if tt.HasText("未能移除记录，请重试") || !tt.HasText("暂无最近查找") || v.FormError != application.ErrInvalidDirectory {
		t.Fatal("successful retry did not clear the history error in place")
	}
}
