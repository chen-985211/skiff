//go:build darwin && integration && desktop

package transfer_test

import (
	"encoding/json"
	"net"
	"testing"
	"time"
)

type desktopControl struct {
	ID, Parent, Role, Label string
	States                  []string
	Now                     *float64
}

// Only the isolated test driver links MyGo's native UI automation plugin.
func (app *nativeDesktop) ui(t *testing.T, method string, params map[string]any) []desktopControl {
	t.Helper()
	conn, err := net.DialTimeout("unix", app.socket, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(map[string]any{"id": 1, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Result struct{ Nodes []desktopControl }
		Error  *struct{ Message string }
	}
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error != nil {
		t.Fatal(method, reply.Error.Message)
	}
	return reply.Result.Nodes
}

// A named task group scopes controls with the same label on two cards.
func (app *nativeDesktop) control(t *testing.T, group, label string) (desktopControl, bool) {
	t.Helper()
	inside := map[string]bool{}
	for _, node := range app.ui(t, "tree", nil) {
		inside[node.ID] = group == "" || inside[node.Parent] || node.Role == "group" && node.Label == group
		if inside[node.ID] && node.Label == label && node.Role != "text" {
			return node, true
		}
	}
	return desktopControl{}, false
}

func (app *nativeDesktop) press(t *testing.T, group, label string) {
	t.Helper()
	var target desktopControl
	waitDesktop(t, label, func() bool {
		var ok bool
		target, ok = app.control(t, group, label)
		return ok
	})
	app.ui(t, "act", map[string]any{"id": target.ID, "action": "press"})
}
