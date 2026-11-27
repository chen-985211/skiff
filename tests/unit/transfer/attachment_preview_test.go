package transfer_test

import (
	"context"
	"fmt"
	"image"
	"path/filepath"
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
	chooseSource(t, tt, "查找网页内容")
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
	chooseSource(t, tt, "查找网页内容")
	chooseSource(t, tt, "查找附件")
	attachmentCompletion(t, done)()
	tt.Frame()
	if !tt.HasText("未找到直链附件。若文件在详情页中，请打开详情页后再查找。") {
		t.Fatal(tt.Texts())
	}
	back := sourceBounds(t, tt, ui.RoleButton, "返回链接")
	panel := sourceBounds(t, tt, ui.RoleDialog, "新建下载")
	if back.X > panel.X+24 || !tt.Focused("返回链接") {
		t.Fatalf("results need a focused leading back button: %v in %v", back, panel)
	}
	if _, exists := tt.AccessByRole(ui.RoleButton, "高级选项"); exists {
		t.Fatal("source toolbar leaked into results")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !v.DialogOpen || !tt.Focused("下载链接") {
		t.Fatal("Escape did not return to the URL field")
	}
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
		chooseSource(t, scene, "查找网页内容")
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

func TestRenderPageResultsReverseWithoutMovingFooter(t *testing.T) {
	done := make(chan func(), 1)
	v := presentation.New(previewVideoAPI{service(t, &fakeEngine{}, &fakeRepo{})}, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.OpenNew()
	v.URLs = "https://example.test/course"
	scene := ui.NewTesterWith(v.Render, 800, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceTransparency: true}})
	scene.Advance(time.Second)
	footer := sourceBounds(t, scene, ui.RoleButton, "开始下载")
	chooseSource(t, scene, "查找网页内容")
	chooseSource(t, scene, "查找视频")
	late := attachmentCompletion(t, done)
	scene.Advance(time.Second)
	if !scene.HasText("正在查找视频…") {
		t.Fatal(scene.Texts())
	}
	chooseSource(t, scene, "取消查找")
	late()
	scene.Advance(time.Second)
	if !scene.Focused("下载链接") {
		t.Fatal("cancel did not keep the URL editable")
	}
	chooseSource(t, scene, "查找网页内容")
	chooseSource(t, scene, "查找视频")
	attachmentCompletion(t, done)()
	scene.Frame()
	scene.Advance(65 * time.Millisecond)
	scene.Frame()
	mid := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
	scene.Key(0, ui.KeyEscape)
	scene.Frame()
	reversed := sourceBounds(t, scene, ui.RoleDialog, "新建下载")
	if mid != reversed {
		t.Fatalf("jump at reversal: %v -> %v", mid, reversed)
	}
	scene.Advance(time.Second)
	if after := sourceBounds(t, scene, ui.RoleButton, "开始下载"); after != footer || !scene.Focused("下载链接") {
		t.Fatalf("lost footer or editor focus: %v -> %v", footer, after)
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
	chooseSource(t, scene, "查找网页内容")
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

func TestRenderAttachmentResultsAlignHeaderFilterFilesAndDestination(t *testing.T) {
	for _, tc := range []struct {
		width  int
		recent bool
	}{{800, false}, {1020, true}} {
		api := attachmentPreviewAPI{Service: service(t, &fakeEngine{}, &fakeRepo{}), result: []application.Attachment{
			{Title: "Course notes", Filename: "notes.pdf", URL: "https://example.test/notes.pdf", Type: "PDF"},
		}}
		done := make(chan func(), 1)
		v := presentation.New(api, presentation.Actions{
			Dispatch: func(f func()) { done <- f }, PickDirectory: func(string, func(string, error)) {},
		})
		v.Snapshot = api.Snapshot()
		v.Snapshot.Directory = filepath.Join(t.TempDir(), "Handouts")
		pickerRole := ui.RoleButton
		if tc.recent {
			v.Snapshot.Preferences.RecentDirectories[0] = v.Snapshot.Directory
			pickerRole = ui.RoleMenuButton
		}
		v.OpenNew()
		v.URLs = "https://example.test/course"
		s := interactionScene(v, tc.width, 600)
		chooseSource(t, s, "查找网页内容")
		chooseSource(t, s, "查找附件")
		attachmentCompletion(t, done)()
		s.Frame()
		chooseSource(t, s, "Course notes")
		s.Move(2, 2)

		back := sourceBounds(t, s, ui.RoleButton, "返回链接")
		axis := int(back.X + back.W/2)
		check := sourceBounds(t, s, ui.RoleCheckBox, "Course notes")
		picker := sourceBounds(t, s, pickerRole, "选择保存目录")
		title := sourceBounds(t, s, ui.RoleText, "网页附件")
		filter := sourceBounds(t, s, ui.RoleMenuButton, "按类型勾选")
		path := sourceBounds(t, s, ui.RoleTextField, "保存目录")
		// A menu button and a checkbox expose a single accessible name each.
		// Measure their visible glyphs on either side of the column gap.
		im := s.Image()
		ink := func(row ui.Rect, left, right int) image.Rectangle {
			cy := int(row.Y + row.H/2)
			var bounds image.Rectangle
			for x := left; x < right; x++ {
				for y := cy - 6; y <= cy+6; y++ {
					// Even a half-covered pixel on the thin filter icon is ink at 1x.
					if im.RGBAAt(x, y).G < 175 {
						bounds = bounds.Union(image.Rect(x, y, x+1, y+1))
					}
				}
			}
			return bounds
		}
		for _, row := range []ui.Rect{filter, check, picker} {
			b := ink(row, int(back.X)+2, int(back.X+back.W)-5)
			if center := (b.Min.X + b.Max.X) / 2; b.Empty() || center < axis-1 || center > axis+1 {
				t.Errorf("width=%d: icon in %v at %v should center at %d", tc.width, row, b, axis)
			}
		}
		for _, row := range []ui.Rect{filter, check, path} {
			b := ink(row, int(back.X+back.W), int(title.X)+10)
			if b.Empty() || b.Min.X < int(title.X)-1 || b.Min.X > int(title.X)+2 {
				t.Errorf("width=%d: text in %v starts at %d, heading at %.1f", tc.width, row, b.Min.X, title.X)
			}
		}
	}
}

func TestAttachmentScrollbarClearsRowTextAndDragsToLastFile(t *testing.T) {
	api := attachmentPreviewAPI{Service: service(t, &fakeEngine{}, &fakeRepo{})}
	for i := range 32 {
		version := fmt.Sprintf("v0.1.%d", i+1)
		api.result = append(api.result, application.Attachment{
			Title: "CleanCode " + version + " Preview", Filename: version, URL: "https://example.test/" + version,
		})
	}
	done := make(chan func(), 1)
	v := presentation.New(api, presentation.Actions{Dispatch: func(f func()) { done <- f }})
	v.Snapshot = api.Snapshot()
	v.Snapshot.Tasks = []application.TaskDTO{{ID: "queued", URL: api.result[1].URL, Directory: v.Snapshot.Directory, Status: "paused"}}
	v.OpenNew()
	v.URLs = "https://example.test/releases"
	scene := interactionScene(v, 800, 560)
	chooseSource(t, scene, "查找网页内容")
	chooseSource(t, scene, "查找附件")
	attachmentCompletion(t, done)()
	scene.Frame()

	list := sourceBounds(t, scene, ui.RoleList, "网页附件")
	right := list.X + list.W
	for _, label := range []string{api.result[0].Filename, "已在队列"} {
		bounds := sourceBounds(t, scene, ui.RoleText, label)
		if gap := right - (bounds.X + bounds.W); gap < 12 {
			t.Errorf("%q leaves %.1f DIP for the 12 DIP scrollbar track", label, gap)
		}
	}
	x := right - 6
	scene.Move(x, list.Y+8)
	scene.Press(x, list.Y+8)
	scene.Move(x, list.Y+list.H-1)
	scene.Release(x, list.Y+list.H-1)
	scene.Frame()
	last := api.result[len(api.result)-1]
	bounds := sourceBounds(t, scene, ui.RoleText, last.Filename)
	if bounds.Y < list.Y || bounds.Y+bounds.H > list.Y+list.H || !scene.HasText("已选 0 / 32") {
		t.Fatalf("drag did not reveal the last file with selection intact: row %v, list %v", bounds, list)
	}
	chooseSource(t, scene, last.Title)
	scene.Scroll(list.X+list.W/2, list.Y+list.H/2, 0, -2000)
	scene.Frame()
	first := sourceBounds(t, scene, ui.RoleText, api.result[0].Filename)
	if first.Y < list.Y || first.Y+first.H > list.Y+list.H || !scene.HasText("已选 1 / 32") {
		t.Fatalf("scrolling back did not preserve the selection: row %v, list %v", first, list)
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
	chooseSource(t, scene, "查找网页内容")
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
		field := sourceBounds(t, scene, ui.RoleTextField, i18n.Text(locale, "download.urls"))
		find := sourceBounds(t, scene, ui.RoleMenuButton, i18n.Text(locale, "page.find"))
		options := sourceBounds(t, scene, ui.RoleButton, i18n.Text(locale, "download.advanced"))
		// The icon, full localized action name and chevron all fit without ellipsis.
		if find.W < 110 {
			t.Fatalf("%s lookup caption was clipped in %v", locale, find)
		}
		if find.Y <= tabs.Y+tabs.H || find.Y <= options.Y+options.H || find.X < field.X || find.X+find.W > field.X+field.W || find.Y+find.H > field.Y+field.H {
			t.Fatalf("%s controls overlap: tabs %v find %v options %v", locale, tabs, find, options)
		}
	}
}
