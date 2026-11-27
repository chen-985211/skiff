package transfer_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

type attachmentPreviewAPI struct {
	*application.Service
	result []application.Attachment
}

func (a attachmentPreviewAPI) FindAttachments(context.Context, string, application.NetworkSettings) ([]application.Attachment, error) {
	return a.result, nil
}

func TestAttachmentEmptyStateAndStaleLookup(t *testing.T) {
	api := attachmentPreviewAPI{Service: service(t, &fakeEngine{}, &fakeRepo{})}
	done := make(chan func(), 1)
	v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.OpenNew()
	v.URLs = "https://example.org/lessons"
	tt := interactionScene(v, 800, 560)
	chooseSource(t, tt, "查找附件")
	first := attachmentCompletion(t, done)
	tt.Key(0, ui.KeyEscape)
	v.OpenNew()
	tt.Frame()
	first()
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleTextField, "下载链接"); !ok {
		t.Fatal("late result replaced the reopened draft")
	}
	chooseSource(t, tt, "查找附件")
	attachmentCompletion(t, done)()
	tt.Frame()
	if !tt.HasText("未找到直链附件。若文件在详情页中，请打开详情页后再查找。") {
		t.Fatal(tt.Texts())
	}
	chooseSource(t, tt, "返回链接")
	if v.URLs != "https://example.org/lessons" {
		t.Fatal("lost page URL")
	}
}

func TestRenderAttachmentPreviewTransition(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		api := attachmentPreviewAPI{Service: service(t, &fakeEngine{}, &fakeRepo{}), result: []application.Attachment{{Title: "第一讲", Filename: "one.pdf", URL: "https://example.org/one.pdf", Type: "PDF", Occurrences: 1}}}
		done := make(chan func(), 1)
		v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
		v.OpenNew()
		v.URLs = "https://example.org/course"
		scene := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced, ReduceTransparency: true}})
		scene.Advance(time.Second)
		start := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
		chooseSource(t, scene, "查找附件")
		attachmentCompletion(t, done)()
		scene.Frame()
		scene.Advance(65 * time.Millisecond)
		mid := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
		scene.Advance(time.Second)
		end := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
		if reduced && mid.H != end.H || !reduced && !(start.H < mid.H && mid.H < end.H) {
			t.Fatalf("unexpected opening heights reduced=%t: %v %v %v", reduced, start, mid, end)
		}
		chooseSource(t, scene, "返回链接")
		scene.Advance(65 * time.Millisecond)
		closing := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
		scene.Advance(time.Second)
		restored := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
		if reduced && closing.H != restored.H || !reduced && !(restored.H < closing.H && closing.H < end.H) {
			t.Fatalf("unexpected closing heights reduced=%t: %v %v %v", reduced, end, closing, restored)
		}
	}
}

func TestSelectingAttachmentTypesPreservesOtherChecks(t *testing.T) {
	api := attachmentPreviewAPI{Service: service(t, &fakeEngine{}, &fakeRepo{}), result: []application.Attachment{
		{Title: "Notes", Filename: "one.pdf", URL: "https://example.org/one.pdf", Type: "PDF", Occurrences: 1},
		{Title: "Assets", Filename: "extra.zip", URL: "https://example.org/extra.zip", Type: "ZIP", Occurrences: 1},
	}}
	done := make(chan func(), 1)
	v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.OpenNew()
	v.URLs = "https://example.org/lessons"
	scene := interactionScene(v, 800, 560)
	chooseSource(t, scene, "查找附件")
	attachmentCompletion(t, done)()
	scene.Frame()
	chooseSource(t, scene, "Notes")
	chooseSource(t, scene, "按类型勾选")
	chooseSource(t, scene, "ZIP")
	if !scene.HasText("已选 2 / 2") {
		t.Fatal(scene.Texts())
	}
	chooseSource(t, scene, "按类型勾选")
	chooseSource(t, scene, "PDF")
	if !scene.HasText("已选 1 / 2") {
		t.Fatal(scene.Texts())
	}
}

func attachmentCompletion(t *testing.T, done <-chan func()) func() {
	t.Helper()
	select {
	case f := <-done:
		return f
	case <-time.After(3 * time.Second):
		t.Fatal("attachment action did not finish")
		return nil
	}
}

func TestAttachmentSelectionKeepsDeferredFileAndItsName(t *testing.T) {
	api := attachmentPreviewAPI{Service: service(t, &fakeEngine{}, &fakeRepo{})}
	for i := range 101 {
		name := fmt.Sprintf("notes-%03d.pdf", i)
		api.result = append(api.result, application.Attachment{Title: name, Filename: name, Type: "PDF", URL: fmt.Sprintf("https://example.test/file?id=%d", i), HasDownloadName: true, Occurrences: 1})
	}
	api.result[100].Occurrences = 2
	done := make(chan func(), 1)
	v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.Snapshot = api.Snapshot()
	v.OpenNew()
	v.URLs = "https://example.test/course"
	scene := interactionScene(v, 800, 560)
	chooseSource(t, scene, "查找附件")
	attachmentCompletion(t, done)()
	scene.Frame()
	chooseSource(t, scene, "按类型勾选")
	chooseSource(t, scene, "PDF")
	chooseSource(t, scene, "开始下载")
	attachmentCompletion(t, done)()
	scene.Frame()
	if !v.DialogOpen || len(v.Snapshot.Tasks) != 100 || !scene.HasText("已选 1 / 101") || !scene.HasText("新增 100 · 重复 0 · 无效 0 · 待下批 1") {
		t.Fatal(scene.Texts())
	}
	chooseSource(t, scene, "开始下载")
	attachmentCompletion(t, done)()
	scene.Frame()
	if v.DialogOpen || len(v.Snapshot.Tasks) != 101 || v.Snapshot.Tasks[100].Name != "notes-100.pdf" || !scene.HasText("新增 1 · 重复 1 · 无效 0") {
		t.Fatal(scene.Texts())
	}
}

func TestAttachmentToolbarFitsSupportedLanguages(t *testing.T) {
	for _, locale := range []string{"zh-CN", "en", "zh-Hant", "ja"} {
		v := presentation.New(service(t, &fakeEngine{}, &fakeRepo{}), presentation.Actions{})
		v.OpenNew()
		v.URLs = "https://example.test/course"
		scene := interactionScene(v, 800, 560)
		scene.SetLocale(locale)
		tabs := sourceBounds(t, scene, ui.RoleRadioGroup, i18n.Text(locale, "download.type"))
		find := sourceBounds(t, scene, ui.RoleButton, i18n.Text(locale, "attachments.find"))
		options := sourceBounds(t, scene, ui.RoleButton, i18n.Text(locale, "download.advanced"))
		if tabs.X+tabs.W > find.X || find.X+find.W > options.X {
			t.Fatalf("%s controls overlap: tabs %v find %v options %v", locale, tabs, find, options)
		}
	}
}
