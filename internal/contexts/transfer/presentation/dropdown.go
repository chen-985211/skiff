package presentation

import (
	"math"

	"github.com/egoist/mygo/ui"
)

type dropdownStyle uint8

const (
	dropdownHeight      = 32
	dropdownInset       = 10
	dropdownFontSize    = 13
	dropdownFontWeight  = 500
	dropdownIconSize    = 15
	dropdownChevronSize = 14
	groupedDropdownGap  = 6
)

const (
	standardSelect dropdownStyle = iota
	textFieldMenu
	groupedSelect
)

// A grouped row and a standalone trigger use the same resting surface.
func dropdownSurface(c *ui.Context, e ui.Element, p palette) ui.Element {
	fill := p.selectFace
	if prefs := c.Preferences(); !prefs.ReduceTransparency && !prefs.HighContrast {
		fill = fill.Alpha(.78)
		e.InsetShadow(0, 1, 1, 0, p.rim.Alpha(.10))
	}
	return e.Radius(cornerCompact).Background(fill)
}

func groupedDropdownWidth(c *ui.Context, text string, withIcon bool) float32 {
	w, _ := c.MeasureText(0, ui.Span{Text: text, Size: dropdownFontSize, Weight: dropdownFontWeight})
	width := float32(math.Ceil(float64(w))) + 2*(dropdownInset+1) + groupedDropdownGap + dropdownChevronSize
	if withIcon {
		width += dropdownIconSize + groupedDropdownGap
	}
	return width
}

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
	menu.Surface = p.panel.Mix(p.selectFace, .40)
	menu.Accent = menu.Surface.Mix(p.active, .22)
	menu.AccentText = menu.Text
	menu.Border = menu.Surface.Mix(p.muted, .22)
	if prefs.HighContrast {
		menu.Border = p.border
	}
	return ui.Themed(c, &menu).Background(ui.Transparent).AlignItems(ui.Stretch).Children(func() {
		trigger := ui.ButtonBase(c).Transition(controlMotion).Label(label).Disabled(disabled).FocusRing(true).Cursor(ui.CursorPointer).
			Row().Height(dropdownHeight).PaddingX(dropdownInset).Gap(8).AlignItems(ui.Center).Radius(cornerInline).Background(ui.Transparent)
		open := ui.Local(trigger, "expanded", func() bool { return false })
		wasOpen := *open
		var menuPanel ui.Element
		var at, self ui.Anchor
		switch style {
		case standardSelect:
			dropdownSurface(c, trigger, p)
		case groupedSelect:
			trigger.Gap(groupedDropdownGap).Value(value).Tooltip(value)
		case textFieldMenu:
			at, self = ui.AnchorTopEnd, ui.AnchorBottomEnd
			trigger.Height(28).Gap(5).PaddingX(8).Radius(cornerSmall)
		}
		trigger.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{
			At: at, Self: self,
			Open: open,
			Panel: func(panel ui.Element) {
				menuPanel = panel
				panel.AttachedOrigin().MinWidth(max(144, trigger.Bounds().W)).Padding(4).Radius(cornerCompact).Background(menu.Surface).Border(1, menu.Border).
					NoShadow().Shadow(0, 4, 14, 0, p.scrim.Alpha(.22)).Transition(dropdownMotion)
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
		edge := ui.Transparent
		if prefs.HighContrast {
			edge = p.border
		}
		switch {
		case trigger.Pressed() || *open:
			trigger.Background(p.selectFace.Mix(p.active, .26))
		case trigger.Hovered():
			trigger.Background(p.selectFace.Mix(p.active, .14))
		}
		if trigger.FocusVisible() {
			edge = p.active
		}
		angle := trigger.AnimateTo("chevron", 180*amount(*open), selectionSpring)
		trigger.Border(1, edge).Children(func() {
			if len(icon) > 0 {
				ui.Icon(c, icon[0]).Size(dropdownIconSize, dropdownIconSize).Shrink(0).TextColor(p.muted).AccessHidden(true)
			}
			if value != "" {
				caption := ui.Text(c, value).Transition(pageFade).SingleLine().FontSize(dropdownFontSize).FontWeight(dropdownFontWeight).ContentTransition(textChange)
				if fieldAction {
					caption.Shrink(0).TextColor(p.muted).FontSize(12)
				} else {
					caption.Grow(1).MinWidth(0).TruncateMiddle()
				}
			}
			ui.Icon(c, icons["chevron"]).Size(dropdownChevronSize, dropdownChevronSize).Shrink(0).Rotate(angle).TextColor(p.muted)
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
