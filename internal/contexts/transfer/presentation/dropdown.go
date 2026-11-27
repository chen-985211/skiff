package presentation

import "github.com/egoist/mygo/ui"

type dropdownStyle uint8

const (
	standardSelect dropdownStyle = iota
	textFieldMenu
	labeledSelect
)

// dropdown owns the trigger and the in-window menu. Its local accent colors
// are used by MyGo for both the highlighted label and its check mark.
func dropdown(c *ui.Context, p palette, label, value string, disabled bool, build func(*ui.Menu), icon ...*ui.SVG) ui.Element {
	return dropdownControl(c, p, label, value, disabled, standardSelect, build, icon...)
}

// An action inside a text field stays quiet at rest and opens toward the field.
func fieldActionMenu(c *ui.Context, p palette, label string, disabled bool, build func(*ui.Menu)) ui.Element {
	return dropdownControl(c, p, label, label, disabled, textFieldMenu, build, icons["search"])
}

func dropdownControl(c *ui.Context, p palette, label, value string, disabled bool, style dropdownStyle, build func(*ui.Menu), icon ...*ui.SVG) ui.Element {
	fieldAction := style == textFieldMenu
	prefs := c.Preferences()
	menu := *c.Theme()
	menu.Surface = p.panel
	menu.Accent = menu.Surface.Mix(menu.Text, .12)
	menu.AccentText = menu.Text
	menu.Border = menu.Surface.Mix(p.border, .48)
	if prefs.HighContrast {
		menu.Border = p.border
	}
	return ui.Themed(c, &menu).Background(ui.Transparent).AlignItems(ui.Stretch).Children(func() {
		trigger := ui.ButtonBase(c).Transition(controlMotion).Label(label).Disabled(disabled).FocusRing(true).Cursor(ui.CursorPointer).
			Row().Height(32).PaddingX(10).Gap(8).AlignItems(ui.Center).Radius(cornerInline)
		if style == labeledSelect {
			trigger.Column().AlignItems(ui.Stretch).Height(48).PaddingX(0).Gap(2).FocusRing(false).Description(value)
		}
		open := ui.Local(trigger, "expanded", func() bool { return false })
		wasOpen := *open
		var menuPanel ui.Element
		var at, self ui.Anchor
		if fieldAction {
			at, self = ui.AnchorTopEnd, ui.AnchorBottomEnd
			trigger.Height(28).Gap(5).PaddingX(8).Radius(cornerSmall)
		}
		trigger.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{
			At: at, Self: self,
			Open: open,
			Panel: func(panel ui.Element) {
				menuPanel = panel
				panel.AttachedOrigin().MinWidth(max(144, trigger.Bounds().W)).Padding(4).Radius(cornerCompact).Background(menu.Surface).Border(1, menu.Border).
					NoShadow().Shadow(0, 3, 12, 0, p.scrim.Alpha(.16)).Transition(dropdownMotion)
			},
			Item: func(item ui.Element) {
				item.Height(30).PaddingX(8).Radius(cornerInline).FontSize(13)
				if item.Highlighted() && !item.IsDisabled() {
					dropdownHighlight(menuPanel, item, menu.Accent)
				}
			},
		})
		if wasOpen && !*open && !disabled {
			trigger.Focus()
		}
		// Let the underlying sheet show through at rest. Keep an opaque
		// alternative when the system requests reduced transparency.
		fill, edge := p.panel.Alpha(.22), p.border.Alpha(.18)
		if prefs.ReduceTransparency || prefs.HighContrast {
			fill = p.panel.Mix(menu.Text, .025)
		}
		if fieldAction {
			fill, edge = ui.Transparent, ui.Transparent
		}
		if prefs.HighContrast {
			edge = p.border
		}
		if trigger.Hovered() {
			fill = p.panel.Mix(menu.Text, .07)
		}
		if trigger.Pressed() || *open {
			fill = menu.Accent
		}
		if trigger.FocusVisible() {
			edge = p.active
		}
		angle := trigger.AnimateTo("chevron", 180*amount(*open), selectionSpring)
		face := trigger
		if style == labeledSelect {
			// The caption and value share one hit target and one keyboard stop.
			trigger.Children(func() {
				ui.Text(c, label).FontSize(11).FixedLineHeight(14).SingleLine().TextColor(p.muted).AccessHidden(true)
				face = ui.Row(c).Transition(controlMotion).FillWidth().Height(32).AlignItems(ui.Center).Gap(8).PaddingX(10).Radius(cornerInline)
			})
		}
		face.Background(fill).Border(1, edge).Children(func() {
			if len(icon) > 0 {
				ui.Icon(c, icon[0]).Size(15, 15).TextColor(p.muted).AccessHidden(true)
			}
			if value != "" {
				caption := ui.Text(c, value).Transition(pageFade).SingleLine().FontSize(13).FontWeight(500).ContentTransition(textChange)
				if fieldAction {
					caption.Shrink(0).TextColor(p.muted).FontSize(12)
				} else {
					caption.Grow(1).MinWidth(0).TruncateMiddle()
				}
			}
			ui.Icon(c, icons["chevron"]).Size(14, 14).Shrink(0).Rotate(angle).TextColor(p.muted)
		})
	})
}

// Paint the moving highlight behind every row. Text, check marks and input
// targets stay in their layout positions even when a key reverses the motion.
func dropdownHighlight(panel, item ui.Element, color ui.Color) {
	row, box := item.LayoutBounds(), panel.LayoutBounds()
	if row.H == 0 || box.H == 0 {
		return // The first layout still has MyGo's row highlight.
	}
	item.Background(ui.Transparent)
	left := row.X - box.X
	top := panel.AnimateTo("highlight-y", row.Y-box.Y, selectionSpring)
	panel.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Clip(r, cornerCompact, func() {
			p.Fill(ui.Rect{X: r.X + left, Y: r.Y + top, W: row.W, H: row.H}, color, cornerInline)
		})
	})
}
