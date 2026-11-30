package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/ja"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	_ "github.com/egoist/mygo/locales/zh-Hant"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"reflect"
	"skiff/internal/contexts/transfer/application"
	"skiff/internal/contexts/transfer/infrastructure/aria2"
	"skiff/internal/contexts/transfer/infrastructure/browserbridge"
	"skiff/internal/contexts/transfer/infrastructure/persistence"
	"skiff/internal/contexts/transfer/presentation"
	"skiff/internal/contexts/transfer/presentation/i18n"
	"skiff/internal/platform/diagnostics"
	"time"
)

func Run(logger *diagnostics.Logger) error {
	dataDir, err := dataDirectory()
	if err != nil {
		return err
	}
	mygo.App.SetName(i18n.Text(i18n.Source, "common.appName"))
	mygo.App.SetPath(mygo.PathUserData, dataDir)
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	var win *mygo.Window
	var view *presentation.View
	var service *application.Service
	var process *aria2.Process
	initialized := make(chan struct{})
	pollCtx, cancelPoll := context.WithCancel(context.Background())
	defer cancelPoll()
	bridge := browserbridge.New(dataDir, func(ctx context.Context, link application.BrowserLink) application.BrowserReceipt {
		select {
		case <-initialized:
			if service != nil {
				return service.AddBrowserLink(ctx, link)
			}
		default:
		}
		return application.BrowserReceipt{ID: link.ID, Status: "failed", Code: string(application.ErrEngineStart)}
	})
	if err := bridge.Restore(); err != nil {
		logger.Unexpected(logger.Start("browser.connection", "restore"), err)
	}
	defer bridge.Close()
	closing, closed := false, false
	showMain := func() {
		if win != nil && !closing && !win.IsDestroyed() {
			if win.IsMinimized() {
				win.Restore()
			}
			win.Show()
			win.Focus()
		}
	}
	mygo.App.OnSecondInstance(func([]string, string) { showMain() })
	mygo.App.OnActivate(func(visible bool) {
		if !visible {
			showMain()
		}
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if closed {
			return
		}
		e.PreventDefault()
		if closing {
			return
		}
		closing = true
		cancelPoll()
		bridge.Close()
		if win != nil {
			win.Hide()
		}
		go func() {
			<-initialized
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			if service != nil {
				operation := logger.Start("transfer.queue", "flush")
				logger.TransferFailure(operation, service.Flush(ctx))
			}
			if process != nil {
				operation := logger.Start("transfer.engine", "close")
				logger.TransferFailure(operation, process.Close(ctx))
			}
			mygo.RunOnMain(func() { closed = true; mygo.App.Quit() })
		}()
	})
	mygo.App.OnWindowAllClosed(func() { mygo.App.Quit() })
	mygo.App.WhenReady(func() {
		downloads, _ := mygo.App.Path(mygo.PathDownloads)
		defaultDirectory := filepath.Join(downloads, "Skiff")
		installRequests := make(chan struct{}, 1)
		actions := presentation.Actions{
			Context:      pollCtx,
			ChosenLocale: mygo.App.ChosenLocale,
			SetLocale:    mygo.App.SetLocale,
			PickSource: func(folder bool, done func(string, error)) {
				go func() {
					paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: i18n.Text(mygo.App.Locale(), "bt.chooseSource"), Directory: folder})
					win.Update(func() {
						if len(paths) > 0 {
							done(paths[0], application.Wrap(application.ErrFileDialog, err))
						} else {
							done("", application.Wrap(application.ErrFileDialog, err))
						}
					})
				}()
			},
			SaveTorrent: func(path string, done func(string, error)) {
				go func() {
					out, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: win, Title: i18n.Text(mygo.App.Locale(), "native.saveTorrent"), DefaultPath: path, CreateDirectories: true, Filters: []mygo.FileFilter{{Name: i18n.Text(mygo.App.Locale(), "native.torrentFilter"), Extensions: []string{"torrent"}}}})
					win.Update(func() { done(out, application.Wrap(application.ErrFileDialog, err)) })
				}()
			},
			PickTorrent: func(done func(string, error)) {
				go func() {
					paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: i18n.Text(mygo.App.Locale(), "bt.open"), Filters: []mygo.FileFilter{{Name: i18n.Text(mygo.App.Locale(), "native.torrentFilter"), Extensions: []string{"torrent"}}}})
					win.Update(func() {
						if err != nil {
							done("", application.Wrap(application.ErrFileDialog, err))
						} else if len(paths) > 0 {
							done(paths[0], nil)
						}
					})
				}()
			},
			DownloadEngine: func() { installRequests <- struct{}{} },
			OpenDirectory: func(path string, done func(error)) {
				go func() {
					var err error
					if path == defaultDirectory {
						err = os.MkdirAll(path, 0755)
					}
					if err == nil {
						var info os.FileInfo
						info, err = os.Stat(path)
						if err == nil && !info.IsDir() {
							err = errors.New("path is not a directory")
						}
					}
					if err == nil {
						err = mygo.Shell.OpenPath(path)
					}
					if err != nil {
						err = application.Wrap(application.ErrFolderOpen, err)
					}
					win.Update(func() { done(err) })
				}()
			},
			Dispatch: func(fn func()) { win.Update(fn) },
			PickDirectory: func(current string, done func(string, error)) {
				go func() {
					paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Title: i18n.Text(mygo.App.Locale(), "native.pickDirectory"), DefaultPath: current, Directory: true, CreateDirectories: true, ButtonLabel: i18n.Text(mygo.App.Locale(), "native.pickFolder")})
					win.Update(func() {
						if err != nil {
							done("", application.Wrap(application.ErrFileDialog, err))
						} else if len(paths) > 0 {
							done(paths[0], nil)
						}
					})
				}()
			},
			Reveal: func(path string) error {
				if _, err := os.Stat(path); err != nil {
					if os.IsNotExist(err) {
						return application.Wrap(application.ErrFileMissing, err)
					}
					return err
				}
				mygo.Shell.ShowItemInFolder(path)
				return nil
			},
		}
		view = presentation.New(nil, actions)
		win = mygo.NewWindow(mygo.WindowOptions{Title: i18n.Text(mygo.App.Locale(), "common.appName"), TitleBarStyle: mygo.TitleBarHiddenInset, Width: 1020, Height: 680, MinWidth: 800, MinHeight: 560, StateKey: "skiff-main", Content: ui.View(view.Render)})
		var tray *mygo.Tray
		setBackground := func(enabled bool) {
			if !enabled {
				if tray != nil {
					tray.Destroy()
					tray = nil
				}
				return
			}
			if tray == nil && !closing && !view.Actions.TrayUnavailable {
				var err error
				tray, err = newBackgroundTray(mygo.App.Locale(), showMain)
				if err != nil {
					view.Actions.TrayUnavailable = true
					logger.Unexpected(logger.Start("desktop.tray", "create"), err)
				}
			}
		}
		view.Actions.BackgroundDownloadsChanged = setBackground
		prefsLoaded, closeRequested := false, false
		win.OnClose(func(e *mygo.CloseEvent) {
			if closed {
				return
			}
			e.PreventDefault()
			if closing {
				return
			}
			if !prefsLoaded {
				closeRequested = true
				return
			}
			view.AfterBackgroundDownloadsSaved(func() {
				if closing {
					return
				}
				if tray != nil {
					win.Hide()
				} else {
					mygo.App.Quit()
				}
			})
		})
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { setBackground(false) })
		setMenu := func(locale string) {
			mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
				{Role: mygo.RoleAppMenu},
				{Label: i18n.Text(locale, "common.file"), Submenu: []*mygo.MenuItem{{Label: i18n.Text(locale, "native.newDownload"), Accelerator: "CmdOrCtrl+N", Click: func(*mygo.MenuItem, *mygo.Window) { showMain(); view.OpenNew(); win.Invalidate() }}, browserMenu(locale, win, bridge, logger)}},
				{Role: mygo.RoleEditMenu}, {Role: mygo.RoleWindowMenu},
			}))
		}
		setMenu(mygo.App.Locale())
		mygo.App.OnLocaleChanged(func(locale string) {
			setMenu(locale)
			if tray != nil && !closing {
				tray.SetMenu(trayMenu(locale, showMain))
			}
		})
		go func() {
			repo := persistence.Repository{Path: filepath.Join(dataDir, "tasks.json")}
			state, err := repo.Load(pollCtx)
			win.Update(func() {
				view.Snapshot.Preferences.BackgroundDownloads = state.Preferences.BackgroundDownloads
				setBackground(state.Preferences.BackgroundDownloads)
				prefsLoaded = true
				if closeRequested && !closing {
					win.Close()
				}
			})
			installation := observedInstallation{EngineInstallation: aria2.NewInstallation(dataDir), logger: logger}
			var binary string
			if err == nil {
				binary, err = application.PrepareEngine(pollCtx, installation, installRequests, func(reason error) {
					win.Update(func() { view.OfferEngineDownload(reason) })
				})
			}
			startup := logger.Start("transfer.engine", "start")
			ctx, cancel := context.WithTimeout(pollCtx, 12*time.Second)
			if err == nil {
				process, err = aria2.StartConfigured(ctx, dataDir, binary, state.Preferences)
			}
			if err == nil {
				service = application.New(process.Client, repo, defaultDirectory, newID, application.WithAttachmentReader(aria2.ReadAttachments), application.WithVideoReader(aria2.ReadVideos))
				err = service.Open(ctx)
				if err != nil {
					// Quit must never flush a partially restored queue.
					service = nil
				}
			}
			cancel()
			close(initialized)
			if err != nil {
				if pollCtx.Err() == nil {
					logger.TransferFailure(startup, err)
					win.Update(func() { view.FinishEngineStartup(nil, view.Snapshot, err) })
				}
				return
			}
			initial := service.Snapshot()
			observed := logger.ObserveTransfer(service)
			logger.Success(startup)
			win.Update(func() { view.FinishEngineStartup(observed, initial, nil) })
			go func() {
				timer := time.NewTicker(time.Minute)
				defer timer.Stop()
				for {
					_ = observed.RefreshBTSubscriptions(pollCtx, false)
					select {
					case <-pollCtx.Done():
						return
					case <-timer.C:
					}
				}
			}()
			go service.RunNetworkRecovery(pollCtx, func(err error) {
				logger.TransferFailure(logger.Start("transfer.engine", "refresh"), err)
			})
			previous := initial
			ticker := time.NewTicker(700 * time.Millisecond)
			defer ticker.Stop()
			hadError := false
			for {
				select {
				case <-pollCtx.Done():
					return
				case <-ticker.C:
				}
				operation := logger.Start("transfer.engine", "refresh")
				ctx, cancel := context.WithTimeout(pollCtx, 5*time.Second)
				err := service.RefreshTransfers(ctx)
				cancel()
				if err != nil {
					if pollCtx.Err() != nil {
						return
					}
					if !hadError {
						logger.TransferFailure(operation, err)
						win.Update(func() { view.EngineError = err })
					}
					hadError = true
					continue
				}
				current := service.Snapshot()
				if !reflect.DeepEqual(previous, current) || hadError {
					recovered := hadError
					win.Update(func() {
						view.Snapshot = current
						if recovered {
							view.EngineError = nil
						}
					})
					previous = current
					hadError = false
				}
			}
		}()
	})
	return mygo.App.Run()
}
func dataDirectory() (string, error) {
	if value := os.Getenv("SKIFF_DATA_DIR"); value != "" {
		return filepath.Abs(value)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Skiff"), nil
}
func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Errorf("generate task ID: %w", err))
	}
	return hex.EncodeToString(b[:])
}
