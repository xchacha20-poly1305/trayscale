package ui

import (
	"math"
	"strings"
	"sync"
	"unicode"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gdk"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/graphene"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"codeberg.org/puregotk/puregotk/v4/pango"
	"deedles.dev/trayscale/internal/ghosttyvt"
	"deedles.dev/trayscale/internal/gobj"
	"deedles.dev/trayscale/internal/gutil"
	"deedles.dev/trayscale/internal/locale"
)

const (
	defaultTerminalFont        = "Monospace 11"
	defaultTerminalColorScheme = "system"
	defaultTerminalTerm        = "xterm-256color"
	defaultScrollbackBytes     = 10 * 1024 * 1024
	defaultScrollbackLines     = 10000
	defaultCols                = 80
	defaultRows                = 24
	minFontSizePt              = 6
	maxFontSizePt              = 48
)

var terminalWidgetClass = gobj.Widget[TerminalWidget](gobj.WidgetSpec{
	Name:   "TrayscaleTerminalWidget",
	Parent: gtk.WidgetGLibType,
})

// liveTerminals tracks open TerminalWidgets so a single shared listener
// on AdwStyleManager:dark updates all "system"-themed terminals without
// retaining per-widget handlers on the singleton StyleManager.
var (
	liveTerminalsMu sync.Mutex
	liveTerminals   = make(map[*TerminalWidget]struct{})
	styleWatchOnce  sync.Once
)

func registerLiveTerminal(w *TerminalWidget) {
	styleWatchOnce.Do(func() {
		sm := adw.StyleManagerGetDefault()
		if sm == nil {
			return
		}
		// Kept for the process lifetime; never unreffed.
		gutil.ConnectNotify(sm, "dark", func() {
			liveTerminalsMu.Lock()
			widgets := make([]*TerminalWidget, 0, len(liveTerminals))
			for tw := range liveTerminals {
				widgets = append(widgets, tw)
			}
			liveTerminalsMu.Unlock()

			for _, tw := range widgets {
				if tw.colorScheme == "system" {
					tw.applyColorScheme()
				}
			}
		})
	})

	liveTerminalsMu.Lock()
	liveTerminals[w] = struct{}{}
	liveTerminalsMu.Unlock()
}

func unregisterLiveTerminal(w *TerminalWidget) {
	liveTerminalsMu.Lock()
	delete(liveTerminals, w)
	liveTerminalsMu.Unlock()
}

type terminalTheme struct {
	FG      ghosttyvt.ColorRGB
	BG      ghosttyvt.ColorRGB
	Cursor  ghosttyvt.ColorRGB
	SelBG   gdk.RGBA
	Palette [256]ghosttyvt.ColorRGB
}

func rgb(r, g, b uint8) ghosttyvt.ColorRGB {
	return ghosttyvt.ColorRGB{R: r, G: g, B: b}
}

func resolveTheme(scheme string) terminalTheme {
	pal, err := ghosttyvt.DefaultPalette()
	if err != nil {
		pal = fallbackAnsiPalette()
	}

	effective := scheme
	if effective == "" || effective == "system" {
		sm := adw.StyleManagerGetDefault()
		dark := true
		if sm != nil {
			dark = sm.GetDark()
			sm.Unref()
		}
		if dark {
			effective = "adwaita-dark"
		} else {
			effective = "adwaita-light"
		}
	}

	switch effective {
	case "adwaita-light":
		applyAnsi16(&pal, [16]ghosttyvt.ColorRGB{
			rgb(0x1e, 0x1e, 0x1e), rgb(0xc0, 0x1c, 0x28), rgb(0x26, 0xa2, 0x69), rgb(0xa2, 0x73, 0x4c),
			rgb(0x12, 0x48, 0x8b), rgb(0xa3, 0x47, 0xba), rgb(0x2a, 0xa1, 0xb3), rgb(0xd0, 0xcf, 0xcc),
			rgb(0x5e, 0x5c, 0x64), rgb(0xf6, 0x61, 0x51), rgb(0x33, 0xd1, 0x7a), rgb(0xe9, 0xad, 0x0c),
			rgb(0x2a, 0x7b, 0xde), rgb(0xc0, 0x61, 0xcb), rgb(0x33, 0xc7, 0xde), rgb(0xff, 0xff, 0xff),
		})
		return terminalTheme{
			FG:      rgb(0x24, 0x1f, 0x31),
			BG:      rgb(0xff, 0xff, 0xff),
			Cursor:  rgb(0x24, 0x1f, 0x31),
			SelBG:   gdk.RGBA{Red: 0.21, Green: 0.52, Blue: 0.89, Alpha: 0.30},
			Palette: pal,
		}

	case "solarized-dark":
		applyAnsi16(&pal, [16]ghosttyvt.ColorRGB{
			rgb(0x07, 0x36, 0x42), rgb(0xdc, 0x32, 0x2f), rgb(0x85, 0x99, 0x00), rgb(0xb5, 0x89, 0x00),
			rgb(0x26, 0x8b, 0xd2), rgb(0xd3, 0x36, 0x82), rgb(0x2a, 0xa1, 0x98), rgb(0xee, 0xe8, 0xd5),
			rgb(0x00, 0x2b, 0x36), rgb(0xcb, 0x4b, 0x16), rgb(0x58, 0x6e, 0x75), rgb(0x65, 0x7b, 0x83),
			rgb(0x83, 0x94, 0x96), rgb(0x6c, 0x71, 0xc4), rgb(0x93, 0xa1, 0xa1), rgb(0xfd, 0xf6, 0xe3),
		})
		return terminalTheme{
			FG:      rgb(0x83, 0x94, 0x96),
			BG:      rgb(0x00, 0x2b, 0x36),
			Cursor:  rgb(0x93, 0xa1, 0xa1),
			SelBG:   gdk.RGBA{Red: 0.15, Green: 0.55, Blue: 0.82, Alpha: 0.35},
			Palette: pal,
		}

	case "nord":
		applyAnsi16(&pal, [16]ghosttyvt.ColorRGB{
			rgb(0x3b, 0x42, 0x52), rgb(0xbf, 0x61, 0x6a), rgb(0xa3, 0xbe, 0x8c), rgb(0xeb, 0xcb, 0x8b),
			rgb(0x81, 0xa1, 0xc1), rgb(0xb4, 0x8e, 0xad), rgb(0x88, 0xc0, 0xd0), rgb(0xe5, 0xe9, 0xf0),
			rgb(0x4c, 0x56, 0x6a), rgb(0xbf, 0x61, 0x6a), rgb(0xa3, 0xbe, 0x8c), rgb(0xeb, 0xcb, 0x8b),
			rgb(0x81, 0xa1, 0xc1), rgb(0xb4, 0x8e, 0xad), rgb(0x8f, 0xbc, 0xbb), rgb(0xec, 0xef, 0xf4),
		})
		return terminalTheme{
			FG:      rgb(0xd8, 0xde, 0xe9),
			BG:      rgb(0x2e, 0x34, 0x40),
			Cursor:  rgb(0xd8, 0xde, 0xe9),
			SelBG:   gdk.RGBA{Red: 0.53, Green: 0.75, Blue: 0.82, Alpha: 0.32},
			Palette: pal,
		}

	default: // "adwaita-dark"
		applyAnsi16(&pal, [16]ghosttyvt.ColorRGB{
			rgb(0x24, 0x1f, 0x31), rgb(0xc0, 0x1c, 0x28), rgb(0x26, 0xa2, 0x69), rgb(0xa2, 0x73, 0x4c),
			rgb(0x12, 0x48, 0x8b), rgb(0xa3, 0x47, 0xba), rgb(0x2a, 0xa1, 0xb3), rgb(0xd0, 0xcf, 0xcc),
			rgb(0x5e, 0x5c, 0x64), rgb(0xf6, 0x61, 0x51), rgb(0x33, 0xd1, 0x7a), rgb(0xe9, 0xad, 0x0c),
			rgb(0x2a, 0x7b, 0xde), rgb(0xc0, 0x61, 0xcb), rgb(0x33, 0xc7, 0xde), rgb(0xff, 0xff, 0xff),
		})
		return terminalTheme{
			FG:      rgb(0xff, 0xff, 0xff),
			BG:      rgb(0x1e, 0x1e, 0x1e),
			Cursor:  rgb(0xff, 0xff, 0xff),
			SelBG:   gdk.RGBA{Red: 0.21, Green: 0.52, Blue: 0.89, Alpha: 0.38},
			Palette: pal,
		}
	}
}

func applyAnsi16(pal *[256]ghosttyvt.ColorRGB, ansi [16]ghosttyvt.ColorRGB) {
	copy(pal[:16], ansi[:])
}

func fallbackAnsiPalette() [256]ghosttyvt.ColorRGB {
	var pal [256]ghosttyvt.ColorRGB
	return pal
}

// TerminalWidget is a custom GTK4 widget that renders a libghostty-vt
// terminal and handles keyboard, IME, mouse, clipboard, and scrollback.
type TerminalWidget struct {
	gobj.Base

	term     *ghosttyvt.Terminal
	disposed bool

	baseFontStr string
	fontDesc    *pango.FontDescription
	cellW       int32
	cellH       int32
	cellAscent  int32

	allocW int32
	allocH int32
	cols   uint16
	rows   uint16

	colorScheme string
	theme       terminalTheme

	vadj        *gtk.Adjustment
	updatingAdj bool

	imContext     *gtk.IMMulticontext
	preeditText   string
	preeditAttrs  *pango.AttrList
	preeditCursor int32

	contextMenu *gtk.PopoverMenu
	menuActions *gio.SimpleActionGroup
	copyAction  *gio.SimpleAction

	focused          bool
	selecting        bool
	anyButtonPressed bool
	lastMouseX       float64
	lastMouseY       float64
	scrollAccumY     float64

	OnWritePTY     func([]byte)
	OnTitleChanged func(string)
	OnResize       func(cols, rows uint16)
	OnNewTab       func()
	OnCloseTab     func()
}

// NewTerminalWidget creates a new TerminalWidget backed by libghostty-vt.
func NewTerminalWidget(fontName, colorScheme, termName string) (*TerminalWidget, error) {
	w := terminalWidgetClass.New()
	if err := w.init(fontName, colorScheme, termName); err != nil {
		w.Widget().Unref()
		return nil, err
	}
	return w, nil
}

func (w *TerminalWidget) init(fontName, colorScheme, termName string) error {
	w.cols = defaultCols
	w.rows = defaultRows

	if termName == "" {
		termName = defaultTerminalTerm
	}

	term, err := ghosttyvt.NewTerminal(defaultCols, defaultRows, ghosttyvt.TerminalOptions{
		ScrollbackMaxBytes: defaultScrollbackBytes,
		ScrollbackMaxLines: defaultScrollbackLines,
		TerminfoName:       termName,
		OnWritePTY: func(data []byte) {
			if w.OnWritePTY != nil && !w.disposed {
				w.OnWritePTY(data)
			}
		},
		OnTitleChanged: func(title string) {
			if w.OnTitleChanged != nil && !w.disposed {
				w.OnTitleChanged(title)
			}
		},
		OnBell: func() {
			if w.disposed {
				return
			}
			display := w.Widget().GetDisplay()
			if display != nil {
				display.Beep()
				display.Unref()
			}
		},
	})
	if err != nil {
		return err
	}
	w.term = term

	widget := w.Widget()
	widget.SetFocusable(true)
	widget.SetFocusOnClick(true)
	widget.SetHexpand(true)
	widget.SetVexpand(true)
	widget.SetCursorFromName("text")

	// NewAdjustment calls IncreaseRef (g_object_ref_sink), giving us 1 strong ref.
	w.vadj = gtk.NewAdjustment(0, 0, 1, 1, 10, 1)

	gutil.Connect(w.vadj, w.vadj.ConnectValueChanged, func(gtk.Adjustment) {
		if w.updatingAdj || w.disposed || w.term == nil {
			return
		}
		row := uint64(max(0, int64(math.Round(w.vadj.GetValue()))))
		w.term.ScrollViewportRow(row)
		w.Widget().QueueDraw()
	})

	w.initIMContext()
	w.initControllers()
	w.initContextMenu()

	w.SetFont(fontName)
	w.SetColorScheme(colorScheme)
	registerLiveTerminal(w)

	return nil
}

func (w *TerminalWidget) initIMContext() {
	w.imContext = gtk.NewIMMulticontext()
	im := &w.imContext.IMContext
	im.SetUsePreedit(true)

	// Attach client widget only while realized so IM modules (e.g. fcitx/ibus)
	// that retain a strong ref on client_widget don't form a cycle before realize
	// or across unrealize/teardown.
	widget := w.Widget()
	gutil.Connect(widget, widget.ConnectRealize, func(gtk.Widget) {
		if !w.disposed && w.imContext != nil {
			im.SetClientWidget(w.Widget())
		}
	})
	gutil.Connect(widget, widget.ConnectUnrealize, func(gtk.Widget) {
		if w.imContext != nil {
			im.SetClientWidget(&gtk.Widget{})
		}
	})

	gutil.Connect(im, im.ConnectCommit, func(_ gtk.IMContext, str string) {
		if w.disposed || str == "" {
			return
		}
		w.sendPTY([]byte(str))
	})

	gutil.Connect(im, im.ConnectPreeditChanged, func(_ gtk.IMContext) {
		if w.disposed {
			return
		}
		w.clearPreedit()
		str, attrs, pos := gutil.IMContextPreeditString(im)
		w.preeditText = str
		w.preeditAttrs = attrs
		w.preeditCursor = pos
		w.Widget().QueueDraw()
	})

	gutil.Connect(im, im.ConnectPreeditEnd, func(_ gtk.IMContext) {
		if w.disposed {
			return
		}
		w.clearPreedit()
		w.Widget().QueueDraw()
	})
}

func (w *TerminalWidget) clearPreedit() {
	w.preeditText = ""
	w.preeditCursor = 0
	if w.preeditAttrs != nil {
		w.preeditAttrs.Unref()
		w.preeditAttrs = nil
	}
}

func (w *TerminalWidget) initControllers() {
	widget := w.Widget()

	// Keyboard
	keyCtrl := gtk.NewEventControllerKey()
	gutil.Connect(keyCtrl, keyCtrl.ConnectKeyPressed, func(_ gtk.EventControllerKey, keyval, keycode uint32, state gdk.ModifierType) bool {
		return w.handleKeyPressed(keyCtrl, keyval, keycode, state)
	})
	gutil.Connect(keyCtrl, keyCtrl.ConnectKeyReleased, func(_ gtk.EventControllerKey, keyval, keycode uint32, state gdk.ModifierType) {
		w.handleKeyReleased(keyCtrl, keyval, keycode, state)
	})
	widget.AddController(&keyCtrl.EventController)

	// Focus
	focusCtrl := gtk.NewEventControllerFocus()
	gutil.Connect(focusCtrl, focusCtrl.ConnectEnter, func(gtk.EventControllerFocus) {
		w.focused = true
		if w.imContext != nil {
			w.imContext.FocusIn()
		}
		if w.term != nil && w.term.FocusReportingActive() {
			if encoded, err := w.term.EncodeFocus(true); err == nil && len(encoded) > 0 {
				w.sendPTYRaw(encoded)
			}
		}
		w.Widget().QueueDraw()
	})
	gutil.Connect(focusCtrl, focusCtrl.ConnectLeave, func(gtk.EventControllerFocus) {
		w.focused = false
		if w.imContext != nil {
			w.imContext.FocusOut()
		}
		if w.term != nil && w.term.FocusReportingActive() {
			if encoded, err := w.term.EncodeFocus(false); err == nil && len(encoded) > 0 {
				w.sendPTYRaw(encoded)
			}
		}
		w.Widget().QueueDraw()
	})
	widget.AddController(&focusCtrl.EventController)

	// Scroll
	scrollCtrl := gtk.NewEventControllerScroll(gtk.EventControllerScrollVerticalValue | gtk.EventControllerScrollDiscreteValue)
	gutil.Connect(scrollCtrl, scrollCtrl.ConnectScroll, func(_ gtk.EventControllerScroll, _, dy float64) bool {
		return w.handleScroll(scrollCtrl, dy)
	})
	widget.AddController(&scrollCtrl.EventController)

	// Clicks (all buttons)
	clickCtrl := gtk.NewGestureClick()
	clickCtrl.SetButton(0)
	gutil.Connect(clickCtrl, clickCtrl.ConnectPressed, func(_ gtk.GestureClick, _ int32, x, y float64) {
		w.handleMousePress(clickCtrl, x, y)
	})
	gutil.Connect(clickCtrl, clickCtrl.ConnectReleased, func(_ gtk.GestureClick, _ int32, x, y float64) {
		w.handleMouseRelease(clickCtrl, x, y)
	})
	widget.AddController(&clickCtrl.EventController)

	// Pointer motion / selection drag
	motionCtrl := gtk.NewEventControllerMotion()
	gutil.Connect(motionCtrl, motionCtrl.ConnectMotion, func(_ gtk.EventControllerMotion, x, y float64) {
		w.handleMouseMotion(motionCtrl, x, y)
	})
	widget.AddController(&motionCtrl.EventController)
}

func (w *TerminalWidget) initContextMenu() {
	menu := gio.NewMenu()
	menu.Append(locale.Get("Copy"), "term.copy")
	menu.Append(locale.Get("Paste"), "term.paste")
	menu.Append(locale.Get("Select All"), "term.select-all")
	menu.Append(locale.Get("Reset Terminal"), "term.reset")

	w.menuActions = gio.NewSimpleActionGroup()

	w.copyAction = gio.NewSimpleAction("copy", nil)
	w.copyAction.Ref()
	addPageAction(w.menuActions, w.copyAction, func(*glib.Variant) {
		w.Copy()
	})
	addPageAction(w.menuActions, gio.NewSimpleAction("paste", nil), func(*glib.Variant) {
		w.Paste()
	})
	addPageAction(w.menuActions, gio.NewSimpleAction("select-all", nil), func(*glib.Variant) {
		w.SelectAll()
	})
	addPageAction(w.menuActions, gio.NewSimpleAction("reset", nil), func(*glib.Variant) {
		w.Reset()
	})

	w.Widget().InsertActionGroup("term", w.menuActions)

	w.contextMenu = gtk.NewPopoverMenuFromModel(&menu.MenuModel)
	menu.Unref()
	w.contextMenu.SetHasArrow(false)
	w.contextMenu.SetParent(w.Widget())
}

// Dispose releases native terminal and GObject resources.
func (w *TerminalWidget) Dispose() {
	if w.disposed {
		return
	}
	w.disposed = true
	unregisterLiveTerminal(w)

	if w.contextMenu != nil {
		w.contextMenu.Unparent()
		w.contextMenu.Unref()
		w.contextMenu = nil
	}
	if w.copyAction != nil {
		w.copyAction.Unref()
		w.copyAction = nil
	}
	if w.menuActions != nil {
		w.menuActions.Unref()
		w.menuActions = nil
	}
	w.clearPreedit()
	if w.imContext != nil {
		w.imContext.SetClientWidget(&gtk.Widget{})
		w.imContext.Unref()
		w.imContext = nil
	}
	if w.vadj != nil {
		w.vadj.Unref()
		w.vadj = nil
	}
	if w.fontDesc != nil {
		w.fontDesc.Free()
		w.fontDesc = nil
	}
	if w.term != nil {
		w.term.Close()
		w.term = nil
	}
}

// Adjustment returns the vertical scrollback GtkAdjustment, borrowed from w.
func (w *TerminalWidget) Adjustment() *gtk.Adjustment {
	return w.vadj
}

// ColsRows returns the current terminal grid dimensions.
func (w *TerminalWidget) ColsRows() (uint16, uint16) {
	return w.cols, w.rows
}

// Title returns the terminal's current title.
func (w *TerminalWidget) Title() string {
	if w.term == nil {
		return ""
	}
	return w.term.Title()
}

// Feed writes VT-encoded bytes from the remote PTY into the terminal emulator.
func (w *TerminalWidget) Feed(data []byte) {
	if w.disposed || w.term == nil || len(data) == 0 {
		return
	}
	w.term.Write(data)
	w.syncScrollbar()
	w.Widget().QueueDraw()
}

// Reset performs a full terminal reset.
func (w *TerminalWidget) Reset() {
	if w.disposed || w.term == nil {
		return
	}
	w.term.Reset()
	w.syncScrollbar()
	w.Widget().QueueDraw()
}

// SelectAll selects all content in the terminal buffer.
func (w *TerminalWidget) SelectAll() {
	if w.disposed || w.term == nil {
		return
	}
	_ = w.term.SelectAll()
	w.Widget().QueueDraw()
}

// SetFont updates the terminal font description string (e.g. "Monospace 11").
func (w *TerminalWidget) SetFont(fontStr string) {
	if strings.TrimSpace(fontStr) == "" {
		fontStr = defaultTerminalFont
	}
	desc := pango.FontDescriptionFromString(fontStr)
	if desc == nil || desc.GetFamily() == "" {
		if desc != nil {
			desc.Free()
		}
		fontStr = defaultTerminalFont
		desc = pango.FontDescriptionFromString(fontStr)
	}
	if desc.GetSize() <= 0 {
		desc.SetSize(11 * pango.SCALE)
	}

	w.baseFontStr = fontStr
	if w.fontDesc != nil {
		w.fontDesc.Free()
	}
	w.fontDesc = desc
	w.applyFontChange()
}

func (w *TerminalWidget) applyFontChange() {
	w.measureCellMetrics()
	if w.allocW > 0 && w.allocH > 0 {
		w.updateGridSize(w.allocW, w.allocH)
	}
	w.Widget().QueueResize()
	w.Widget().QueueDraw()
}

// ZoomIn increases the terminal font size by 1 pt.
func (w *TerminalWidget) ZoomIn() {
	w.stepFontSize(1)
}

// ZoomOut decreases the terminal font size by 1 pt.
func (w *TerminalWidget) ZoomOut() {
	w.stepFontSize(-1)
}

// ZoomReset restores the configured base font size.
func (w *TerminalWidget) ZoomReset() {
	w.SetFont(w.baseFontStr)
}

func (w *TerminalWidget) stepFontSize(deltaPt int32) {
	if w.fontDesc == nil {
		return
	}
	cur := w.fontDesc.GetSize()
	if cur <= 0 {
		cur = 11 * pango.SCALE
	}
	nextPt := (cur / pango.SCALE) + deltaPt
	nextPt = max(minFontSizePt, min(maxFontSizePt, nextPt))
	if w.fontDesc.GetSizeIsAbsolute() {
		w.fontDesc.SetAbsoluteSize(float64(nextPt * pango.SCALE))
	} else {
		w.fontDesc.SetSize(nextPt * pango.SCALE)
	}
	w.applyFontChange()
}

func (w *TerminalWidget) measureCellMetrics() {
	w.cellW = 8
	w.cellH = 16
	w.cellAscent = 12

	if w.fontDesc == nil {
		return
	}
	widget := w.Widget()
	ctx := widget.GetPangoContext()
	if ctx != nil {
		metrics := ctx.GetMetrics(w.fontDesc, nil)
		if metrics != nil {
			ascent := (metrics.GetAscent() + pango.SCALE/2) / pango.SCALE
			height := (metrics.GetHeight() + pango.SCALE/2) / pango.SCALE
			if ascent > 0 {
				w.cellAscent = ascent
			}
			if height > 0 {
				w.cellH = height
			}
			metrics.Unref()
		}
		ctx.Unref()
	}

	const sample = "0123456789"
	layout := widget.CreatePangoLayout(sample)
	if layout != nil {
		layout.SetFontDescription(w.fontDesc)
		var pw, ph int32
		layout.GetSize(&pw, &ph)
		cw := (pw + int32(len(sample)*int(pango.SCALE)/2)) / (int32(len(sample)) * pango.SCALE)
		ch := (ph + pango.SCALE/2) / pango.SCALE
		if cw > 0 {
			w.cellW = cw
		}
		if ch > w.cellH {
			w.cellH = ch
		}
		layout.Unref()
	}

	w.cellW = max(1, w.cellW)
	w.cellH = max(1, w.cellH)
}

// SetColorScheme updates the terminal palette and default colors.
func (w *TerminalWidget) SetColorScheme(scheme string) {
	if scheme == "" {
		scheme = defaultTerminalColorScheme
	}
	w.colorScheme = scheme
	w.applyColorScheme()
}

func (w *TerminalWidget) applyColorScheme() {
	if w.disposed {
		return
	}
	w.theme = resolveTheme(w.colorScheme)
	if w.term != nil {
		_ = w.term.SetColors(w.theme.FG, w.theme.BG, &w.theme.Palette)
		_ = w.term.SetCursorColor(&w.theme.Cursor)
	}
	w.Widget().QueueDraw()
}

// Measure implements gobj.Measurer.
func (w *TerminalWidget) Measure(orientation gtk.Orientation, _ int32) (minSize, natSize int32) {
	cw := max(1, w.cellW)
	ch := max(1, w.cellH)
	if orientation == gtk.OrientationHorizontalValue {
		return cw * 20, cw * defaultCols
	}
	return ch * 5, ch * defaultRows
}

// SizeAllocate implements gobj.SizeAllocator.
func (w *TerminalWidget) SizeAllocate(width, height, _ int32) {
	w.allocW = width
	w.allocH = height
	w.updateGridSize(width, height)
}

func (w *TerminalWidget) updateGridSize(width, height int32) {
	if w.disposed || w.term == nil || width <= 0 || height <= 0 {
		return
	}
	cw := max(1, w.cellW)
	ch := max(1, w.cellH)
	cols := uint16(max(1, width/cw))
	rows := uint16(max(1, height/ch))

	sizeChanged := cols != w.cols || rows != w.rows
	w.cols = cols
	w.rows = rows

	_ = w.term.Resize(cols, rows, uint32(cw), uint32(ch))
	if sizeChanged && w.OnResize != nil {
		w.OnResize(cols, rows)
	}
	w.syncScrollbar()
	w.updateIMCursorLocation()
}

func (w *TerminalWidget) syncScrollbar() {
	if w.disposed || w.term == nil || w.vadj == nil {
		return
	}
	total, offset, length, ok := w.term.Scrollbar()
	if !ok {
		return
	}
	if total < length {
		total = length
	}
	page := float64(max(1, length))
	pageInc := float64(max(1, length-1))

	w.updatingAdj = true
	w.vadj.Configure(float64(offset), 0, float64(total), 1, pageInc, page)
	w.updatingAdj = false
}

func (w *TerminalWidget) updateIMCursorLocation() {
	if w.imContext == nil || w.term == nil {
		return
	}
	frame, err := w.term.RenderSnapshot()
	if err != nil {
		return
	}
	cx := int32(frame.Cursor.X) * w.cellW
	cy := int32(frame.Cursor.Y) * w.cellH
	rect := gdk.Rectangle{X: cx, Y: cy, Width: w.cellW, Height: w.cellH}
	w.imContext.SetCursorLocation(&rect)
}

// Snapshot implements gobj.Snapshotter.
func (w *TerminalWidget) Snapshot(snap *gtk.Snapshot) {
	if w.disposed || w.term == nil || snap == nil {
		return
	}
	width := float32(max(w.Widget().GetAllocatedWidth(), w.allocW))
	height := float32(max(w.Widget().GetAllocatedHeight(), w.allocH))
	if width <= 0 || height <= 0 {
		return
	}

	frame, err := w.term.RenderSnapshot()
	if err != nil {
		return
	}

	// Paint full viewport background.
	bgRGBA := rgbToRGBA(frame.Background, 1)
	var bgRect graphene.Rect
	bgRect.Init(0, 0, width, height)
	snap.AppendColor(&bgRGBA, &bgRect)

	cw := float32(max(1, w.cellW))
	ch := float32(max(1, w.cellH))

	for rowIdx, row := range frame.Lines {
		y := float32(rowIdx) * ch
		w.snapshotRowBackgrounds(snap, row, frame, y, cw, ch)
		w.snapshotRowSelection(snap, row, y, cw, ch)
		w.snapshotRowText(snap, row, frame, y, cw)
	}

	w.snapshotCursor(snap, frame, cw, ch)
	w.snapshotPreedit(snap, frame, cw, ch)
}

func (w *TerminalWidget) snapshotRowBackgrounds(snap *gtk.Snapshot, row ghosttyvt.Row, frame *ghosttyvt.Frame, y, cw, ch float32) {
	var hasRun bool
	var runStart int
	var runColor ghosttyvt.ColorRGB

	flush := func(endCol int) {
		if !hasRun || endCol <= runStart {
			hasRun = false
			return
		}
		rgba := rgbToRGBA(runColor, 1)
		var r graphene.Rect
		r.Init(float32(runStart)*cw, y, float32(endCol-runStart)*cw, ch)
		snap.AppendColor(&rgba, &r)
		hasRun = false
	}

	for colIdx, cell := range row.Cells {
		_, bg := resolveCellColors(cell, frame)
		if bg == frame.Background {
			flush(colIdx)
			continue
		}
		if hasRun && bg == runColor {
			continue
		}
		flush(colIdx)
		hasRun = true
		runStart = colIdx
		runColor = bg
	}
	flush(len(row.Cells))
}

func (w *TerminalWidget) snapshotRowSelection(snap *gtk.Snapshot, row ghosttyvt.Row, y, cw, ch float32) {
	if !row.HasSelection {
		return
	}
	start := int(row.SelStart)
	end := min(int(row.SelEnd), len(row.Cells)-1)
	if end < start {
		return
	}
	var r graphene.Rect
	r.Init(float32(start)*cw, y, float32(end-start+1)*cw, ch)
	snap.AppendColor(&w.theme.SelBG, &r)
}

type textRunStyle struct {
	fg            ghosttyvt.ColorRGB
	bold          bool
	italic        bool
	faint         bool
	underline     ghosttyvt.UnderlineStyle
	strikethrough bool
}

func cellRunStyle(cell ghosttyvt.Cell, fg ghosttyvt.ColorRGB) textRunStyle {
	flags := cell.Style.Flags
	return textRunStyle{
		fg:            fg,
		bold:          flags&ghosttyvt.StyleFlagBold != 0,
		italic:        flags&ghosttyvt.StyleFlagItalic != 0,
		faint:         flags&ghosttyvt.StyleFlagFaint != 0,
		underline:     cell.Style.UnderlineStyle(),
		strikethrough: flags&ghosttyvt.StyleFlagStrikethrough != 0,
	}
}

func (w *TerminalWidget) snapshotRowText(snap *gtk.Snapshot, row ghosttyvt.Row, frame *ghosttyvt.Frame, y, cw float32) {
	var runBuf strings.Builder
	var runStart int
	var runStyle textRunStyle
	var hasRun bool

	flush := func() {
		if !hasRun || runBuf.Len() == 0 {
			hasRun = false
			runBuf.Reset()
			return
		}
		w.drawTextRun(snap, runBuf.String(), float32(runStart)*cw, y, runStyle)
		hasRun = false
		runBuf.Reset()
	}

	for colIdx, cell := range row.Cells {
		if cell.Wide == ghosttyvt.CellSpacerTail || cell.Wide == ghosttyvt.CellSpacerHead {
			flush()
			continue
		}
		if cell.Style.Flags&ghosttyvt.StyleFlagInvisible != 0 {
			flush()
			continue
		}

		fg, _ := resolveCellColors(cell, frame)
		style := cellRunStyle(cell, fg)
		text := cell.Text
		if text == "" {
			if style.underline == ghosttyvt.UnderlineNone && !style.strikethrough {
				flush()
				continue
			}
			text = " "
		}

		isSimpleASCII := cell.Wide == ghosttyvt.CellNarrow && len(text) == 1 && text[0] < 128
		if !isSimpleASCII {
			flush()
			w.drawTextRun(snap, text, float32(colIdx)*cw, y, style)
			continue
		}

		if hasRun && style == runStyle {
			runBuf.WriteString(text)
			continue
		}
		flush()
		hasRun = true
		runStart = colIdx
		runStyle = style
		runBuf.WriteString(text)
	}
	flush()
}

func (w *TerminalWidget) drawTextRun(snap *gtk.Snapshot, text string, x, y float32, style textRunStyle) {
	layout := w.Widget().CreatePangoLayout(text)
	if layout == nil {
		return
	}
	defer layout.Unref()

	if w.fontDesc != nil {
		layout.SetFontDescription(w.fontDesc)
	}

	if style.bold || style.italic || style.underline != ghosttyvt.UnderlineNone || style.strikethrough {
		attrs := pango.NewAttrList()
		if style.bold {
			attrs.Insert(pango.AttrWeightNew(pango.WeightBoldValue))
		}
		if style.italic {
			attrs.Insert(pango.AttrStyleNew(pango.StyleItalicValue))
		}
		switch style.underline {
		case ghosttyvt.UnderlineSingle:
			attrs.Insert(pango.AttrUnderlineNew(pango.UnderlineSingleValue))
		case ghosttyvt.UnderlineDouble:
			attrs.Insert(pango.AttrUnderlineNew(pango.UnderlineDoubleValue))
		case ghosttyvt.UnderlineCurly, ghosttyvt.UnderlineDotted, ghosttyvt.UnderlineDashed:
			attrs.Insert(pango.AttrUnderlineNew(pango.UnderlineErrorValue))
		}
		if style.strikethrough {
			attrs.Insert(pango.AttrStrikethroughNew(true))
		}
		layout.SetAttributes(attrs)
		attrs.Unref()
	}

	alpha := float32(1.0)
	if style.faint {
		alpha = 0.6
	}
	fgRGBA := rgbToRGBA(style.fg, alpha)

	snap.Save()
	snap.Translate(&graphene.Point{X: x, Y: y})
	snap.AppendLayout(layout, &fgRGBA)
	snap.Restore()
}

func (w *TerminalWidget) snapshotCursor(snap *gtk.Snapshot, frame *ghosttyvt.Frame, cw, ch float32) {
	if !frame.Cursor.Visible || !frame.Cursor.ViewportVisible {
		return
	}
	cx := float32(frame.Cursor.X) * cw
	cy := float32(frame.Cursor.Y) * ch
	cellWidth := cw

	var cellUnder *ghosttyvt.Cell
	if int(frame.Cursor.Y) < len(frame.Lines) {
		row := frame.Lines[frame.Cursor.Y]
		if int(frame.Cursor.X) < len(row.Cells) {
			c := row.Cells[frame.Cursor.X]
			cellUnder = &c
			if c.Wide == ghosttyvt.CellWide {
				cellWidth = 2 * cw
			}
		}
	}

	curRGB := frame.Foreground
	if frame.HasCursorColor {
		curRGB = frame.CursorColor
	}
	curRGBA := rgbToRGBA(curRGB, 1)

	if !w.focused || frame.Cursor.Style == ghosttyvt.CursorBlockHollow {
		const border = float32(1)
		var r graphene.Rect
		r.Init(cx, cy, cellWidth, border)
		snap.AppendColor(&curRGBA, &r)
		r.Init(cx, cy+ch-border, cellWidth, border)
		snap.AppendColor(&curRGBA, &r)
		r.Init(cx, cy, border, ch)
		snap.AppendColor(&curRGBA, &r)
		r.Init(cx+cellWidth-border, cy, border, ch)
		snap.AppendColor(&curRGBA, &r)
		return
	}

	switch frame.Cursor.Style {
	case ghosttyvt.CursorBar:
		var r graphene.Rect
		r.Init(cx, cy, 2, ch)
		snap.AppendColor(&curRGBA, &r)

	case ghosttyvt.CursorUnderline:
		var r graphene.Rect
		r.Init(cx, cy+ch-2, cellWidth, 2)
		snap.AppendColor(&curRGBA, &r)

	default: // CursorBlock
		var r graphene.Rect
		r.Init(cx, cy, cellWidth, ch)
		snap.AppendColor(&curRGBA, &r)
		if cellUnder != nil && cellUnder.Text != "" && cellUnder.Style.Flags&ghosttyvt.StyleFlagInvisible == 0 {
			style := cellRunStyle(*cellUnder, frame.Background)
			style.faint = false
			w.drawTextRun(snap, cellUnder.Text, cx, cy, style)
		}
	}
}

func (w *TerminalWidget) snapshotPreedit(snap *gtk.Snapshot, frame *ghosttyvt.Frame, cw, ch float32) {
	if w.preeditText == "" || !frame.Cursor.ViewportVisible {
		return
	}
	layout := w.Widget().CreatePangoLayout(w.preeditText)
	if layout == nil {
		return
	}
	defer layout.Unref()

	if w.fontDesc != nil {
		layout.SetFontDescription(w.fontDesc)
	}
	if w.preeditAttrs != nil {
		layout.SetAttributes(w.preeditAttrs)
	}

	var pw, ph int32
	layout.GetPixelSize(&pw, &ph)
	cx := float32(frame.Cursor.X) * cw
	cy := float32(frame.Cursor.Y) * ch

	bg := rgbToRGBA(frame.Background, 1)
	fg := rgbToRGBA(frame.Foreground, 1)

	var box graphene.Rect
	box.Init(cx, cy, float32(max(int32(cw), pw)), max(ch, float32(ph)))
	snap.AppendColor(&bg, &box)

	var line graphene.Rect
	line.Init(cx, cy+max(ch, float32(ph))-1, float32(max(int32(cw), pw)), 1)
	snap.AppendColor(&fg, &line)

	snap.Save()
	snap.Translate(&graphene.Point{X: cx, Y: cy})
	snap.AppendLayout(layout, &fg)
	snap.Restore()
}

func resolveCellColors(cell ghosttyvt.Cell, frame *ghosttyvt.Frame) (fg, bg ghosttyvt.ColorRGB) {
	fg = frame.Foreground
	if cell.HasFG {
		fg = cell.FG
	}
	bg = frame.Background
	if cell.HasBG {
		bg = cell.BG
	}
	if cell.Style.Flags&ghosttyvt.StyleFlagInverse != 0 {
		fg, bg = bg, fg
	}
	return fg, bg
}

func rgbToRGBA(c ghosttyvt.ColorRGB, alpha float32) gdk.RGBA {
	return gdk.RGBA{
		Red:   float32(c.R) / 255.0,
		Green: float32(c.G) / 255.0,
		Blue:  float32(c.B) / 255.0,
		Alpha: alpha,
	}
}

// Copy copies the active terminal selection to the clipboard.
func (w *TerminalWidget) Copy() {
	if w.disposed || w.term == nil {
		return
	}
	text := w.term.SelectedText()
	if text == "" {
		return
	}
	display := w.Widget().GetDisplay()
	if display == nil {
		return
	}
	defer display.Unref()
	cb := display.GetClipboard()
	if cb == nil {
		return
	}
	defer cb.Unref()
	cb.SetText(text)
}

// Paste reads text from the clipboard and writes it to the PTY,
// confirming first if libghostty-vt flags the text as unsafe.
func (w *TerminalWidget) Paste() {
	if w.disposed || w.term == nil {
		return
	}
	display := w.Widget().GetDisplay()
	if display == nil {
		return
	}
	defer display.Unref()
	cb := display.GetClipboard()
	if cb == nil {
		return
	}
	defer cb.Unref()

	w.Widget().Ref()
	cb.ReadTextAsync(nil, &gutil.AsyncCallback, gutil.Async(func(res *gio.AsyncResultBase) {
		defer w.Widget().Unref()
		text, err := cb.ReadTextFinish(res)
		if gutil.Err(err) != nil || text == "" || w.disposed || w.term == nil {
			return
		}

		encoded, safe, err := w.term.Paste(text)
		if err != nil || len(encoded) == 0 {
			return
		}
		if safe {
			w.sendPTY(encoded)
			return
		}

		w.confirmUnsafePaste(encoded)
	}))
}

func (w *TerminalWidget) confirmUnsafePaste(encoded []byte) {
	dialog := adw.NewAlertDialog(
		locale.Get("Unsafe Paste Detected"),
		locale.Get("The clipboard text contains newlines or control sequences that may run commands immediately. Paste anyway?"),
	)
	dialog.AddResponse("cancel", locale.Get("_Cancel"))
	dialog.SetCloseResponse("cancel")
	dialog.AddResponse("paste", locale.Get("_Paste"))
	dialog.SetResponseAppearance("paste", adw.ResponseDestructiveValue)
	dialog.SetDefaultResponse("cancel")

	gutil.Connect(dialog, dialog.ConnectResponse, func(_ adw.AlertDialog, response string) {
		if response == "paste" && !w.disposed {
			w.sendPTY(encoded)
		}
	})

	parent := &gtk.Widget{}
	if root := w.Widget().GetRoot(); root != nil {
		if rw, ok := gutil.Cast[gtk.Widget](root, gtk.WidgetGLibType()); ok {
			parent = rw
		}
		defer gutil.Obj(root).Unref()
	}
	dialog.Present(parent)
	dialog.Unref()
}

func (w *TerminalWidget) sendPTY(data []byte) {
	if w.disposed || w.term == nil || len(data) == 0 {
		return
	}
	w.term.ScrollViewportBottom()
	w.syncScrollbar()
	w.Widget().QueueDraw()
	w.sendPTYRaw(data)
}

func (w *TerminalWidget) sendPTYRaw(data []byte) {
	if w.OnWritePTY != nil && len(data) > 0 {
		w.OnWritePTY(data)
	}
}

func (w *TerminalWidget) handleKeyPressed(ctrl *gtk.EventControllerKey, keyval, keycode uint32, state gdk.ModifierType) bool {
	if w.disposed || w.term == nil {
		return false
	}

	modsMask := state & (gdk.ControlMaskValue | gdk.ShiftMaskValue | gdk.AltMaskValue | gdk.SuperMaskValue)

	// Terminal shortcuts take precedence.
	if modsMask == (gdk.ControlMaskValue | gdk.ShiftMaskValue) {
		switch int32(keyval) {
		case gdk.KEY_C, gdk.KEY_c:
			w.Copy()
			return true
		case gdk.KEY_V, gdk.KEY_v:
			w.Paste()
			return true
		case gdk.KEY_T, gdk.KEY_t:
			if w.OnNewTab != nil {
				w.OnNewTab()
			}
			return true
		case gdk.KEY_W, gdk.KEY_w:
			if w.OnCloseTab != nil {
				w.OnCloseTab()
			}
			return true
		}
	}

	if modsMask&gdk.ControlMaskValue != 0 && modsMask&(gdk.AltMaskValue|gdk.SuperMaskValue) == 0 {
		switch int32(keyval) {
		case gdk.KEY_equal, gdk.KEY_plus, gdk.KEY_KP_Add:
			w.ZoomIn()
			return true
		case gdk.KEY_minus, gdk.KEY_underscore, gdk.KEY_KP_Subtract:
			w.ZoomOut()
			return true
		case gdk.KEY_0, gdk.KEY_KP_0:
			w.ZoomReset()
			return true
		}
	}

	if modsMask == gdk.ShiftMaskValue {
		switch int32(keyval) {
		case gdk.KEY_Page_Up:
			w.term.ScrollViewportDelta(-max(1, int(w.rows)-1))
			w.syncScrollbar()
			w.Widget().QueueDraw()
			return true
		case gdk.KEY_Page_Down:
			w.term.ScrollViewportDelta(max(1, int(w.rows)-1))
			w.syncScrollbar()
			w.Widget().QueueDraw()
			return true
		}
	}

	ev := gutil.EventControllerCurrentEvent(&ctrl.EventController)

	// Let IME handle text composition unless Ctrl/Alt/Super chords are held.
	if w.imContext != nil && ev != nil && (modsMask&(gdk.ControlMaskValue|gdk.AltMaskValue|gdk.SuperMaskValue) == 0) {
		if w.imContext.FilterKeypress(ev) {
			return true
		}
	}

	return w.encodeAndSendKey(ghosttyvt.KeyPress, keyval, keycode, state, ev)
}

func (w *TerminalWidget) handleKeyReleased(ctrl *gtk.EventControllerKey, keyval, keycode uint32, state gdk.ModifierType) {
	if w.disposed || w.term == nil {
		return
	}
	ev := gutil.EventControllerCurrentEvent(&ctrl.EventController)
	if ev != nil && w.imContext != nil && w.imContext.FilterKeypress(ev) {
		return
	}
	w.encodeAndSendKey(ghosttyvt.KeyRelease, keyval, keycode, state, ev)
}

func (w *TerminalWidget) encodeAndSendKey(action ghosttyvt.KeyAction, keyval, _ uint32, state gdk.ModifierType, ev *gdk.Event) bool {
	mods := gdkModsToGhostty(state)
	var consumed ghosttyvt.Mods
	if ev != nil {
		if keyEv, ok := gutil.Cast[gdk.KeyEvent](ev, gdk.KeyEventGLibType()); ok {
			consumed = gdkModsToGhostty(keyEv.GetConsumedModifiers())
		}
	}

	key := gdkKeyToGhostty(keyval)
	cp := rune(gdk.KeyvalToUnicode(keyval))
	var utf8Text string
	if cp >= 0x20 && cp != 0x7f && (mods&(ghosttyvt.ModCtrl|ghosttyvt.ModAlt|ghosttyvt.ModSuper) == 0) {
		utf8Text = string(cp)
	}
	unshifted := cp
	if unshifted != 0 {
		unshifted = unicode.ToLower(unshifted)
	}

	if key == ghosttyvt.KeyUnidentified && utf8Text == "" {
		return false
	}

	encoded, err := w.term.EncodeKey(ghosttyvt.KeyEvent{
		Action:             action,
		Key:                key,
		Mods:               mods,
		ConsumedMods:       consumed,
		Composing:          w.preeditText != "",
		UTF8:               utf8Text,
		UnshiftedCodepoint: unshifted,
	})
	if err != nil || len(encoded) == 0 {
		return false
	}
	w.sendPTY(encoded)
	return true
}

func (w *TerminalWidget) handleScroll(ctrl *gtk.EventControllerScroll, dy float64) bool {
	if w.disposed || w.term == nil {
		return false
	}

	if w.term.MouseTrackingActive() {
		mods := gdkModsToGhostty(ctrl.GetCurrentEventState())
		btn := ghosttyvt.MouseButtonFour
		if dy > 0 {
			btn = ghosttyvt.MouseButtonFive
		}
		if dy != 0 {
			w.sendMouseEvent(ghosttyvt.MousePress, btn, mods, w.lastMouseX, w.lastMouseY)
		}
		return true
	}

	var delta int
	if ctrl.GetUnit() == gdk.ScrollUnitWheelValue || math.Abs(dy) >= 1 {
		delta = int(math.Round(dy * 3))
	} else {
		w.scrollAccumY += dy * 3
		delta = int(w.scrollAccumY)
		w.scrollAccumY -= float64(delta)
	}
	if delta != 0 {
		w.term.ScrollViewportDelta(delta)
		w.syncScrollbar()
		w.Widget().QueueDraw()
	}
	return true
}

func (w *TerminalWidget) handleMousePress(ctrl *gtk.GestureClick, x, y float64) {
	if w.disposed || w.term == nil {
		return
	}
	w.Widget().GrabFocus()
	w.lastMouseX = x
	w.lastMouseY = y

	btn := ctrl.GetCurrentButton()
	mods := gdkModsToGhostty(ctrl.GetCurrentEventState())

	if btn == 3 && (!w.term.MouseTrackingActive() || mods&ghosttyvt.ModShift != 0) {
		if w.copyAction != nil {
			w.copyAction.SetEnabled(w.term.SelectedText() != "")
		}
		rect := gdk.Rectangle{X: int32(x), Y: int32(y), Width: 1, Height: 1}
		w.contextMenu.SetPointingTo(&rect)
		w.contextMenu.Popup()
		return
	}

	if w.term.MouseTrackingActive() && mods&ghosttyvt.ModShift == 0 {
		w.anyButtonPressed = true
		w.sendMouseEvent(ghosttyvt.MousePress, gdkButtonToGhostty(btn), mods, x, y)
		return
	}

	if btn == 1 {
		timeNS := uint64(ctrl.GetCurrentEventTime()) * 1_000_000
		_ = w.term.SelectionPress(x, y, uint32(max(1, w.cellW)), uint32(max(1, w.cellH)), timeNS)
		w.selecting = true
		w.Widget().QueueDraw()
	}
}

func (w *TerminalWidget) handleMouseRelease(ctrl *gtk.GestureClick, x, y float64) {
	if w.disposed || w.term == nil {
		return
	}
	w.lastMouseX = x
	w.lastMouseY = y

	btn := ctrl.GetCurrentButton()
	mods := gdkModsToGhostty(ctrl.GetCurrentEventState())

	if w.term.MouseTrackingActive() && mods&ghosttyvt.ModShift == 0 {
		w.anyButtonPressed = false
		w.sendMouseEvent(ghosttyvt.MouseRelease, gdkButtonToGhostty(btn), mods, x, y)
		return
	}

	if w.selecting && btn == 1 {
		w.selecting = false
		_ = w.term.SelectionRelease(x, y, uint32(max(1, w.cellW)), uint32(max(1, w.cellH)))
		w.Widget().QueueDraw()
	}
}

func (w *TerminalWidget) handleMouseMotion(ctrl *gtk.EventControllerMotion, x, y float64) {
	if w.disposed || w.term == nil {
		return
	}
	w.lastMouseX = x
	w.lastMouseY = y

	mods := gdkModsToGhostty(ctrl.GetCurrentEventState())

	if w.term.MouseTrackingActive() && mods&ghosttyvt.ModShift == 0 {
		btn := ghosttyvt.MouseButtonUnknown
		if state := ctrl.GetCurrentEventState(); state&gdk.Button1MaskValue != 0 {
			btn = ghosttyvt.MouseButtonLeft
		} else if state&gdk.Button2MaskValue != 0 {
			btn = ghosttyvt.MouseButtonMiddle
		} else if state&gdk.Button3MaskValue != 0 {
			btn = ghosttyvt.MouseButtonRight
		}
		w.sendMouseEvent(ghosttyvt.MouseMotion, btn, mods, x, y)
		return
	}

	if w.selecting {
		rectSel := mods&(ghosttyvt.ModAlt|ghosttyvt.ModCtrl) != 0
		_ = w.term.SelectionDrag(x, y, uint32(max(1, w.cellW)), uint32(max(1, w.cellH)), rectSel)
		w.Widget().QueueDraw()
	}
}

func (w *TerminalWidget) sendMouseEvent(action ghosttyvt.MouseAction, btn ghosttyvt.MouseButton, mods ghosttyvt.Mods, x, y float64) {
	cw := uint32(max(1, w.cellW))
	ch := uint32(max(1, w.cellH))
	encoded, err := w.term.EncodeMouse(ghosttyvt.MouseEvent{
		Action:           action,
		Button:           btn,
		Mods:             mods,
		X:                float32(x),
		Y:                float32(y),
		ScreenWidth:      uint32(w.cols) * cw,
		ScreenHeight:     uint32(w.rows) * ch,
		CellWidth:        cw,
		CellHeight:       ch,
		AnyButtonPressed: w.anyButtonPressed,
	})
	if err == nil && len(encoded) > 0 {
		w.sendPTYRaw(encoded)
	}
}

func gdkModsToGhostty(state gdk.ModifierType) ghosttyvt.Mods {
	var m ghosttyvt.Mods
	if state&gdk.ShiftMaskValue != 0 {
		m |= ghosttyvt.ModShift
	}
	if state&gdk.ControlMaskValue != 0 {
		m |= ghosttyvt.ModCtrl
	}
	if state&gdk.AltMaskValue != 0 {
		m |= ghosttyvt.ModAlt
	}
	if state&gdk.SuperMaskValue != 0 {
		m |= ghosttyvt.ModSuper
	}
	if state&gdk.LockMaskValue != 0 {
		m |= ghosttyvt.ModCapsLock
	}
	return m
}

func gdkButtonToGhostty(btn uint32) ghosttyvt.MouseButton {
	switch btn {
	case 1:
		return ghosttyvt.MouseButtonLeft
	case 2:
		return ghosttyvt.MouseButtonMiddle
	case 3:
		return ghosttyvt.MouseButtonRight
	case 8:
		return ghosttyvt.MouseButtonFour
	case 9:
		return ghosttyvt.MouseButtonFive
	default:
		return ghosttyvt.MouseButtonUnknown
	}
}

func gdkKeyToGhostty(keyval uint32) ghosttyvt.Key {
	if keyval >= uint32(gdk.KEY_a) && keyval <= uint32(gdk.KEY_z) {
		return ghosttyvt.KeyA + ghosttyvt.Key(keyval-uint32(gdk.KEY_a))
	}
	if keyval >= uint32(gdk.KEY_A) && keyval <= uint32(gdk.KEY_Z) {
		return ghosttyvt.KeyA + ghosttyvt.Key(keyval-uint32(gdk.KEY_A))
	}
	if keyval >= uint32(gdk.KEY_0) && keyval <= uint32(gdk.KEY_9) {
		return ghosttyvt.KeyDigit0 + ghosttyvt.Key(keyval-uint32(gdk.KEY_0))
	}
	if keyval >= uint32(gdk.KEY_F1) && keyval <= uint32(gdk.KEY_F25) {
		return ghosttyvt.KeyF1 + ghosttyvt.Key(keyval-uint32(gdk.KEY_F1))
	}
	if keyval >= uint32(gdk.KEY_KP_0) && keyval <= uint32(gdk.KEY_KP_9) {
		return ghosttyvt.KeyNumpad0 + ghosttyvt.Key(keyval-uint32(gdk.KEY_KP_0))
	}
	if k, ok := gdkKeyMap[keyval]; ok {
		return k
	}
	return ghosttyvt.KeyUnidentified
}

var gdkKeyMap = map[uint32]ghosttyvt.Key{
	uint32(gdk.KEY_space):        ghosttyvt.KeySpace,
	uint32(gdk.KEY_minus):        ghosttyvt.KeyMinus,
	uint32(gdk.KEY_equal):        ghosttyvt.KeyEqual,
	uint32(gdk.KEY_bracketleft):  ghosttyvt.KeyBracketLeft,
	uint32(gdk.KEY_bracketright): ghosttyvt.KeyBracketRight,
	uint32(gdk.KEY_backslash):    ghosttyvt.KeyBackslash,
	uint32(gdk.KEY_semicolon):    ghosttyvt.KeySemicolon,
	uint32(gdk.KEY_apostrophe):   ghosttyvt.KeyQuote,
	uint32(gdk.KEY_grave):        ghosttyvt.KeyBackquote,
	uint32(gdk.KEY_comma):        ghosttyvt.KeyComma,
	uint32(gdk.KEY_period):       ghosttyvt.KeyPeriod,
	uint32(gdk.KEY_slash):        ghosttyvt.KeySlash,

	uint32(gdk.KEY_Return):       ghosttyvt.KeyEnter,
	uint32(gdk.KEY_Tab):          ghosttyvt.KeyTab,
	uint32(gdk.KEY_ISO_Left_Tab): ghosttyvt.KeyTab,
	uint32(gdk.KEY_BackSpace):    ghosttyvt.KeyBackspace,
	uint32(gdk.KEY_Escape):       ghosttyvt.KeyEscape,
	uint32(gdk.KEY_Delete):       ghosttyvt.KeyDelete,
	uint32(gdk.KEY_Insert):       ghosttyvt.KeyInsert,
	uint32(gdk.KEY_Home):         ghosttyvt.KeyHome,
	uint32(gdk.KEY_End):          ghosttyvt.KeyEnd,
	uint32(gdk.KEY_Page_Up):      ghosttyvt.KeyPageUp,
	uint32(gdk.KEY_Page_Down):    ghosttyvt.KeyPageDown,
	uint32(gdk.KEY_Menu):         ghosttyvt.KeyContextMenu,

	uint32(gdk.KEY_Up):    ghosttyvt.KeyArrowUp,
	uint32(gdk.KEY_Down):  ghosttyvt.KeyArrowDown,
	uint32(gdk.KEY_Left):  ghosttyvt.KeyArrowLeft,
	uint32(gdk.KEY_Right): ghosttyvt.KeyArrowRight,

	uint32(gdk.KEY_KP_Enter):     ghosttyvt.KeyNumpadEnter,
	uint32(gdk.KEY_KP_Add):       ghosttyvt.KeyNumpadAdd,
	uint32(gdk.KEY_KP_Subtract):  ghosttyvt.KeyNumpadSubtract,
	uint32(gdk.KEY_KP_Multiply):  ghosttyvt.KeyNumpadMultiply,
	uint32(gdk.KEY_KP_Divide):    ghosttyvt.KeyNumpadDivide,
	uint32(gdk.KEY_KP_Decimal):   ghosttyvt.KeyNumpadDecimal,
	uint32(gdk.KEY_KP_Equal):     ghosttyvt.KeyNumpadEqual,
	uint32(gdk.KEY_KP_Up):        ghosttyvt.KeyNumpadUp,
	uint32(gdk.KEY_KP_Down):      ghosttyvt.KeyNumpadDown,
	uint32(gdk.KEY_KP_Left):      ghosttyvt.KeyNumpadLeft,
	uint32(gdk.KEY_KP_Right):     ghosttyvt.KeyNumpadRight,
	uint32(gdk.KEY_KP_Home):      ghosttyvt.KeyNumpadHome,
	uint32(gdk.KEY_KP_End):       ghosttyvt.KeyNumpadEnd,
	uint32(gdk.KEY_KP_Page_Up):   ghosttyvt.KeyNumpadPageUp,
	uint32(gdk.KEY_KP_Page_Down): ghosttyvt.KeyNumpadPageDown,
	uint32(gdk.KEY_KP_Insert):    ghosttyvt.KeyNumpadInsert,
	uint32(gdk.KEY_KP_Delete):    ghosttyvt.KeyNumpadDelete,

	uint32(gdk.KEY_Shift_L):     ghosttyvt.KeyShiftLeft,
	uint32(gdk.KEY_Shift_R):     ghosttyvt.KeyShiftRight,
	uint32(gdk.KEY_Control_L):   ghosttyvt.KeyControlLeft,
	uint32(gdk.KEY_Control_R):   ghosttyvt.KeyControlRight,
	uint32(gdk.KEY_Alt_L):       ghosttyvt.KeyAltLeft,
	uint32(gdk.KEY_Alt_R):       ghosttyvt.KeyAltRight,
	uint32(gdk.KEY_Super_L):     ghosttyvt.KeyMetaLeft,
	uint32(gdk.KEY_Super_R):     ghosttyvt.KeyMetaRight,
	uint32(gdk.KEY_Meta_L):      ghosttyvt.KeyMetaLeft,
	uint32(gdk.KEY_Meta_R):      ghosttyvt.KeyMetaRight,
	uint32(gdk.KEY_Caps_Lock):   ghosttyvt.KeyCapsLock,
	uint32(gdk.KEY_Num_Lock):    ghosttyvt.KeyNumLock,
	uint32(gdk.KEY_Scroll_Lock): ghosttyvt.KeyScrollLock,
	uint32(gdk.KEY_Pause):       ghosttyvt.KeyPause,
	uint32(gdk.KEY_Print):       ghosttyvt.KeyPrintScreen,
}
