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
	composerSelect
	toolbarMenu
)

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
	menu.Surface = p.panel
	menu.Accent = menu.Surface.Mix(menu.Text, .09)
	menu.AccentText = menu.Text
	menu.SurfaceHover = menu.Accent
	menu.Border = menu.Surface.Mix(p.muted, .24)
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
		case composerSelect:
			trigger.Padding(0, dropdownInset, 0, formGlyphInset-1).Gap(formGlyphTextGap)
			if value == "" {
				trigger.Width(formLeadingWidth).PaddingX(0).Justify(ui.Center)
			}
		case toolbarMenu:
			at, self = ui.AnchorBottomEnd, ui.AnchorTopEnd
			trigger.PaddingX(4).Gap(6).Radius(cornerSmall).Justify(ui.Center)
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
				// Removing a focused history row can leave the open menu without a key target.
				if style == toolbarMenu && wasOpen && !panel.FocusWithin() {
					panel.Focus()
				}
				panel.AttachedOrigin().MinWidth(max(144, trigger.Bounds().W)).Padding(4).Radius(cornerSmall).Background(menu.Surface).Border(1, menu.Border).
					NoShadow().Transition(dropdownMotion)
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
		var tone float32
		switch {
		case trigger.Pressed() || *open:
			tone = .08
		case trigger.Hovered():
			tone = .05
		}
		if style == standardSelect || style == composerSelect {
			// The resting fill and corner match the selected Link / BT tab.
			trigger.Radius(cornerSmall).Background(p.panel.Mix(menu.Text, tone))
		} else {
			trigger.Background(menu.Text.Alpha(tone))
		}
		edge := ui.Transparent
		if prefs.HighContrast || (prefs.ReduceTransparency && !fieldAction) {
			edge = menu.Border
		}
		if trigger.FocusVisible() {
			edge = p.active
		}
		angle := trigger.AnimateTo("chevron", 180*amount(*open), selectionSpring)
		trigger.Border(1, edge).Children(func() {
			if len(icon) > 0 {
				glyph := ui.Icon(c, icon[0]).Size(dropdownIconSize, dropdownIconSize).Shrink(0).TextColor(p.muted).AccessHidden(true)
				if style == composerSelect {
					glyph.Size(formGlyphSize, formGlyphSize)
				}
			}
			if value != "" {
				caption := ui.Text(c, value).Transition(pageFade).SingleLine().FontSize(dropdownFontSize).FontWeight(dropdownFontWeight).ContentTransition(textChange)
				if style == toolbarMenu {
					caption.Shrink(0).TextColor(p.muted).FontSize(12).FontWeight(550)
				} else if fieldAction {
					caption.Shrink(0).TextColor(p.muted).FontSize(12)
				} else {
					caption.Grow(1).MinWidth(0).TruncateMiddle().TextColor(menu.Text)
				}
			}
			if style == toolbarMenu {
				return
			}
			disclosure := ui.Icon(c, icons["chevron"]).Size(dropdownChevronSize, dropdownChevronSize).Shrink(0).Rotate(angle).TextColor(p.muted).AccessHidden(true)
			if style == composerSelect && value == "" {
				disclosure.Absolute().Right(0).Bottom(3).Size(10, 10)
			}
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
		p.Clip(r, cornerSmall, func() {
			p.Fill(ui.Rect{X: r.X + left, Y: r.Y + top, W: row.W, H: row.H}, color, cornerInline)
		})
	})
}
