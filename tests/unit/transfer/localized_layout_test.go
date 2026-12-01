package transfer_test

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"

	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/presentation"
	"skiff/internal/contexts/transfer/presentation/i18n"
)

// Use the renderer's shaped glyphs, including the fallback font for this locale.
// The allowance belongs to the icon, gap, padding or adjoining counter.
func assertCaptionFits(t *testing.T, locale, caption string, font ui.Font, bounds ui.Rect, allowance float32, lines int) {
	t.Helper()
	font.Lang = locale
	room := bounds.W - allowance
	var wrapWidth float32
	if lines > 1 && room > 0 {
		wrapWidth = room
	}
	layout := ui.ShapeText(caption, font, wrapWidth)
	w, h := layout.Size()
	if room <= 0 || w > room+.5 || h > bounds.H+.5 || len(layout.Lines()) > lines {
		t.Errorf("%s %q needs %.1f × %.1f pt, has %.1f × %.1f pt in %v (up to %d lines)", locale, caption, w, h, room, bounds.H, bounds, lines)
	}
}

var localizedWindowSizes = [][2]int{{800, 560}, {1026, 718}, {1440, 900}}

func TestRenderLocalizedTaskFooter(t *testing.T) {
	type state struct {
		name, statusKey, actionKey, hoverKey string
		task                                 application.TaskDTO
	}
	states := []state{
		{"active", "task.downloading", "task.pause", "common.pause", application.TaskDTO{Status: "active", CanPause: true}},
		{"paused", "task.paused", "task.resume", "common.resume", application.TaskDTO{Status: "paused", CanResume: true}},
		{"complete", "task.complete", "task.fileDetails", "task.details", application.TaskDTO{Status: "complete"}},
		{"waiting", "task.waiting", "task.pause", "common.pause", application.TaskDTO{Status: "waiting", CanPause: true, CanPrioritize: true}},
		{"next", "task.waiting", "task.pause", "common.pause", application.TaskDTO{Status: "waiting", CanPause: true, NextInQueue: true}},
		{"offline", "task.waitingNetwork", "task.pause", "common.pause", application.TaskDTO{Status: "waiting_network", CanPause: true}},
		{"retry", "task.failed", "task.retry", "task.retry", application.TaskDTO{Status: "error", CanRetry: true, CanRestart: true}},
		{"FTP", "task.failed", "ftp.signIn", "ftp.signIn", application.TaskDTO{Status: "error", NeedsFTPLogin: true, CanRestart: true}},
		{"video", "task.failed", "video.rediscover", "video.rediscover", application.TaskDTO{Status: "error", VideoRecovery: application.VideoRecovery{Page: "https://example.org/v"}}},
		{"subtitles", "task.failed", "video.findCaptionsAgain", "video.findCaptionsAgain", application.TaskDTO{Status: "error", VideoRecovery: application.VideoRecovery{Page: "https://example.org/v", SubtitleTaskID: "sub"}}},
		{"merging", "video.merging", "task.pause", "common.pause", application.TaskDTO{Status: "active", Merging: true, CanPause: true}},
		{"merge retry", "task.failed", "video.retryMerge", "video.retryMerge", application.TaskDTO{Status: "error", Failure: string(application.ErrVideoMerge), CanRetry: true}},
	}
	for _, locale := range i18n.Languages() {
		tr := func(key string) string { return i18n.Text(locale, key) }
		for _, size := range localizedWindowSizes {
			t.Run(fmt.Sprintf("%s/%dx%d", locale, size[0], size[1]), func(t *testing.T) {
				v := presentation.New(nil, presentation.Actions{Reveal: func(string) error { return nil }})
				v.Ready = true
				scene := interactionScene(v, size[0], size[1])
				scene.SetLocale(locale)
				show := func(task application.TaskDTO) {
					task.ID, task.Name, task.Path = "asset", "update.dmg", "/sample/update.dmg"
					task.Total, task.Completed, task.Progress = 100, 50, .5
					v.Snapshot.Tasks = []application.TaskDTO{task}
					scene.Move(0, 0)
					scene.Frame()
				}
				show(application.TaskDTO{Status: "active", CanPause: true})
				activeBounds := sourceBounds(t, scene, ui.RoleButton, tr("task.pause"))
				for _, s := range states {
					t.Run(s.name, func(t *testing.T) {
						task := s.task
						show(task)
						card := sourceBounds(t, scene, ui.RoleGroup, "update.dmg")
						primary := sourceBounds(t, scene, ui.RoleButton, tr(s.actionKey))
						if (s.name == "paused" || s.name == "complete") && primary != activeBounds {
							t.Errorf("primary changed from %v to %v with the same neighboring action", activeBounds, primary)
						}
						previous := primary
						if task.NextInQueue {
							caption := tr("task.priority")
							b := sourceBounds(t, scene, ui.RoleText, caption)
							assertCaptionFits(t, locale, caption, ui.Font{Size: 12}, b, 0, 1)
							if b.X < primary.X+primary.W+4 {
								t.Errorf("%q at %v overlaps the primary action %v", caption, b, primary)
							}
							previous = b
						}
						// In the busiest rows a caption may use two lines inside its own button.
						lines := 1
						if task.CanRestart || task.CanPrioritize {
							lines = 2
						}
						check := func(caption string, b ui.Rect) {
							t.Helper()
							if !scene.HasText(caption) {
								t.Errorf("missing rendered caption %q", caption)
							}
							assertCaptionFits(t, locale, caption, ui.Font{Size: 11, Weight: 550}, b, 14+4+2*6, lines)
						}
						check(tr(s.statusKey), primary)
						for _, item := range []struct {
							shown         bool
							name, caption string
						}{{task.CanPrioritize, "task.prioritize", "task.prioritize"}, {task.CanRestart, "task.restart", "task.restart"}, {true, "task.reveal", "task.location"}} {
							if !item.shown {
								continue
							}
							b := sourceBounds(t, scene, ui.RoleButton, tr(item.name))
							check(tr(item.caption), b)
							if b.X < previous.X+previous.W+4 || b.X+b.W > card.X+card.W-8 || b.Y+b.H > card.Y+card.H {
								t.Errorf("%q collides with %v or card %v: %v", tr(item.caption), previous, card, b)
							}
							previous = b
						}
						scene.Move(primary.X+primary.W/2, primary.Y+primary.H/2)
						check(tr(s.hoverKey), sourceBounds(t, scene, ui.RoleButton, tr(s.actionKey)))
						if b := sourceBounds(t, scene, ui.RoleButton, tr(s.actionKey)); b != primary {
							t.Errorf("hover moved the action from %v to %v", primary, b)
						}
					})
				}
			})
		}
	}
}

func TestRenderLocalizedWorkspaceLabels(t *testing.T) {
	for _, locale := range i18n.Languages() {
		tr := func(key string) string { return i18n.Text(locale, key) }
		for _, size := range localizedWindowSizes {
			t.Run(fmt.Sprintf("%s/%dx%d", locale, size[0], size[1]), func(t *testing.T) {
				v := presentation.New(service(t, &fakeEngine{}, &fakeRepo{}), presentation.Actions{ChosenLocale: func() string { return locale }, SetLocale: func(string) {}})
				for i := range 123 {
					name := fmt.Sprintf("archive-%d.zip", i)
					v.Snapshot.Tasks = append(v.Snapshot.Tasks, application.TaskDTO{ID: name, Name: name, Status: "active", CanPause: true, Total: 100, Completed: 25, Connections: 2, ConnectionLimit: 4, URL: "https://example.org/asset", Path: "/sample/" + name})
				}
				scene := interactionScene(v, size[0], size[1])
				scene.SetLocale(i18n.Source)
				before := sourceBounds(t, scene, ui.RoleButton, i18n.Text(i18n.Source, "workspace.all"))
				scene.SetLocale(locale)
				if after := sourceBounds(t, scene, ui.RoleButton, tr("workspace.all")); after != before {
					t.Errorf("%s moved sidebar with three-digit counts: %v -> %v", locale, before, after)
				}
				counter, _ := ui.ShapeText("123", ui.Font{Lang: locale, Size: 11, Features: "tnum"}, 0).Size()
				for _, key := range []string{"workspace.all", "workspace.active", "task.paused", "task.complete", "task.failed"} {
					extra := float32(22 + 17 + 9)
					if key == "workspace.all" || key == "workspace.active" {
						extra += 9 + counter
					}
					assertCaptionFits(t, locale, tr(key), ui.Font{Size: 13, Weight: 570}, sourceBounds(t, scene, ui.RoleButton, tr(key)), extra, 1)
				}
				assertCaptionFits(t, locale, tr("download.new"), ui.Font{Size: 13, Weight: 600}, sourceBounds(t, scene, ui.RoleButton, tr("download.new")), 16+15+7, 1)
				name := v.Snapshot.Tasks[len(v.Snapshot.Tasks)-1].Name
				chooseSource(t, scene, i18n.Format(locale, "task.openDetails", i18n.Args{"name": name}))
				for _, key := range []string{"task.source", "task.location", "common.connection"} {
					assertCaptionFits(t, locale, tr(key), ui.Font{Size: 12}, sourceBounds(t, scene, ui.RoleText, tr(key)), 0, 1)
				}
				chooseSource(t, scene, tr("common.settings"))
				for _, key := range []string{"settings.backgroundDownloads", "settings.backgroundDownloadsHint", "settings.concurrency"} {
					font := ui.Font{Size: 14, Weight: 600}
					if key == "settings.backgroundDownloadsHint" {
						font = ui.Font{Size: 12}
					}
					assertCaptionFits(t, locale, tr(key), font, sourceBounds(t, scene, ui.RoleText, tr(key)), 0, 1)
				}
				for _, key := range []string{"common.system", "settings.light", "settings.dark"} {
					assertCaptionFits(t, locale, tr(key), ui.Font{Size: 12, Weight: 570}, sourceBounds(t, scene, ui.RoleRadio, tr(key)), 4, 1)
				}
			})
		}
	}
}

func TestRenderLocalizedFormLabels(t *testing.T) {
	// A regional system locale should lay out the same translated form as an explicit selection.
	for _, locale := range append(i18n.Languages(), "en-GB") {
		tr := func(key string) string { return i18n.Text(locale, key) }
		for _, size := range localizedWindowSizes {
			t.Run(fmt.Sprintf("%s/%dx%d", locale, size[0], size[1]), func(t *testing.T) {
				v := presentation.New(service(t, &fakeEngine{}, &fakeRepo{}), presentation.Actions{})
				scene := interactionScene(v, size[0], size[1])
				scene.SetLocale(locale)
				check := func(role ui.Role, name, caption string, font ui.Font, allowance float32) {
					t.Helper()
					assertCaptionFits(t, locale, tr(caption), font, sourceBounds(t, scene, role, tr(name)), allowance, 1)
				}
				labelFont := ui.Font{Size: 12, Weight: 560}
				tabFont := ui.Font{Size: 12, Weight: 600}
				chooseSource(t, scene, tr("download.new"))
				check(ui.RoleRadio, "download.linkTab", "download.linkTab", labelFont, 4)
				check(ui.RoleMenuButton, "download.recentLinks", "download.recentLinks", ui.Font{Size: 12, Weight: 550}, 15+6+8)
				check(ui.RoleButton, "download.advanced", "download.advancedShort", ui.Font{Size: 12, Weight: 550}, 15+6+4)
				chooseSource(t, scene, tr("download.advanced"))
				for _, item := range [][2]string{{"download.fileAndConnections", "common.file"}, {"headers.title", "headers.title"}, {"network.proxy", "network.proxy"}} {
					check(ui.RoleTab, item[0], item[1], tabFont, 15+5+4)
				}
				for _, key := range []string{"download.fileName", "download.connectionLimit", "download.mirrors"} {
					check(ui.RoleText, key, key, labelFont, 0)
				}
				chooseSource(t, scene, tr("network.proxy"))
				for _, key := range []string{"network.global", "common.system", "network.direct", "network.manual"} {
					check(ui.RoleRadio, key, key, labelFont, 4)
				}
				// Open the same settings routes used from the sidebar.
				scene.Key(0, ui.KeyEscape)
				scene.Key(0, ui.KeyEscape)
				chooseSource(t, scene, tr("common.settings"))
				chooseSource(t, scene, tr("disk.title"))
				for _, key := range []string{"disk.cache", "disk.minimumSegment", "disk.allocation"} {
					check(ui.RoleText, key, key, labelFont, 0)
				}
				scene.Key(0, ui.KeyEscape)
				chooseSource(t, scene, tr("bt.network"))
				for _, key := range []string{"common.connection", "bt.trackerTab", "bt.seeding"} {
					check(ui.RoleTab, key, key, tabFont, 15+5+4)
				}
				chooseSource(t, scene, tr("common.connection"))
				for _, key := range []string{"bt.discovery", "bt.listenPort", "bt.peerLimit"} {
					check(ui.RoleText, key, key, labelFont, 0)
				}
			})
		}
	}
}
