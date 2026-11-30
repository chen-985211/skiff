//go:build darwin

// A native acceptance driver. Commands arrive on the test process's stdin.
package main

/*
#cgo LDFLAGS: -framework AppKit
#include <stdint.h>
void closeMain(uintptr_t handle);
int chooseStatusItem(int quit);
int hasStatusItem(void);
*/
import "C"

import (
	"bufio"
	"encoding/json"
	"os"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/plugins/automation"

	"skiff/internal/platform/desktop"
	"skiff/internal/platform/diagnostics"
)

func main() {
	mygo.App.WhenReady(func() { go drive() })
	if err := desktop.Run(diagnostics.Stderr()); err != nil {
		panic(err)
	}
}

func drive() {
	in, out := bufio.NewScanner(os.Stdin), json.NewEncoder(os.Stdout)
	for in.Scan() {
		command := in.Text()
		mygo.RunOnMain(func() {
			windows := mygo.Windows()
			result := struct {
				Windows, ID       int
				Visible, Tray, OK bool
			}{Windows: len(windows)}
			if len(windows) == 1 {
				w := windows[0]
				result.ID, result.Visible = w.ID(), w.IsVisible()
				switch command {
				case "window":
					result.OK = true
					result.Tray = C.hasStatusItem() != 0
				case "close":
					C.closeMain(C.uintptr_t(w.NativeHandle()))
					result.OK = true
				case "show":
					result.OK = C.chooseStatusItem(0) != 0
				case "quit":
					result.OK = C.chooseStatusItem(1) != 0
				}
			}
			_ = out.Encode(result)
		})
	}
	mygo.App.Quit()
}
