package ghosttyvt

import (
	"bytes"
	"encoding/json/v2"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func requireGhostty(t *testing.T) {
	t.Helper()
	if !Available() {
		t.Skipf("libghostty-vt not available: %v", LoadError())
	}
}

func TestLibraryAvailableAndVersion(t *testing.T) {
	requireGhostty(t)
	assert.NoError(t, LoadError())
	ver := Version()
	assert.NotEmpty(t, ver)
	t.Logf("libghostty-vt version: %s", ver)
}

func TestABIManifestLayouts(t *testing.T) {
	requireGhostty(t)

	raw := cTypeJSON()
	require.NotEmpty(t, raw)

	var manifest struct {
		Types map[string]struct {
			Kind   string `json:"kind"`
			Size   int    `json:"size"`
			Align  int    `json:"align"`
			Fields map[string]struct {
				Offset int `json:"offset"`
				Size   int `json:"size"`
			} `json:"fields"`
		} `json:"types"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &manifest))

	checkSize := func(cName string, goSize uintptr) {
		t.Helper()
		entry, ok := manifest.Types[cName]
		require.True(t, ok, "missing type %s in manifest", cName)
		assert.Equal(t, entry.Size, int(goSize), "size mismatch for %s", cName)
	}
	checkField := func(cName, field string, goOffset uintptr) {
		t.Helper()
		entry, ok := manifest.Types[cName]
		require.True(t, ok, "missing type %s in manifest", cName)
		f, ok := entry.Fields[field]
		require.True(t, ok, "missing field %s.%s in manifest", cName, field)
		assert.Equal(t, f.Offset, int(goOffset), "offset mismatch for %s.%s", cName, field)
	}

	checkSize("GhosttyColorRgb", unsafe.Sizeof(ColorRGB{}))
	checkSize("GhosttyStyleColor", unsafe.Sizeof(StyleColor{}))
	checkSize("GhosttyStyle", unsafe.Sizeof(Style{}))
	checkField("GhosttyStyle", "fg_color", unsafe.Offsetof(Style{}.FG))
	checkField("GhosttyStyle", "bg_color", unsafe.Offsetof(Style{}.BG))
	checkField("GhosttyStyle", "underline_color", unsafe.Offsetof(Style{}.Underline))
	checkField("GhosttyStyle", "flags", unsafe.Offsetof(Style{}.Flags))

	checkSize("GhosttyRenderStateCursor", unsafe.Sizeof(cRenderStateCursor{}))
	checkField("GhosttyRenderStateCursor", "viewport_has_value", unsafe.Offsetof(cRenderStateCursor{}.ViewportHasValue))
	checkField("GhosttyRenderStateCursor", "viewport_x", unsafe.Offsetof(cRenderStateCursor{}.ViewportX))
	checkField("GhosttyRenderStateCursor", "viewport_y", unsafe.Offsetof(cRenderStateCursor{}.ViewportY))
	checkField("GhosttyRenderStateCursor", "visual_style", unsafe.Offsetof(cRenderStateCursor{}.VisualStyle))

	checkSize("GhosttyRenderStateColors", unsafe.Sizeof(cRenderStateColors{}))
	checkField("GhosttyRenderStateColors", "background", unsafe.Offsetof(cRenderStateColors{}.Background))
	checkField("GhosttyRenderStateColors", "foreground", unsafe.Offsetof(cRenderStateColors{}.Foreground))
	checkField("GhosttyRenderStateColors", "cursor", unsafe.Offsetof(cRenderStateColors{}.Cursor))
	checkField("GhosttyRenderStateColors", "cursor_has_value", unsafe.Offsetof(cRenderStateColors{}.CursorHasValue))
	checkField("GhosttyRenderStateColors", "palette", unsafe.Offsetof(cRenderStateColors{}.Palette))

	checkSize("GhosttyRenderStateRowSelection", unsafe.Sizeof(cRenderStateRowSelection{}))
	checkSize("GhosttyTerminalScrollbar", unsafe.Sizeof(cTerminalScrollbar{}))
	checkSize("GhosttyTerminalModeConfig", unsafe.Sizeof(cTerminalModeConfig{}))
	checkSize("GhosttyMouseEncoderSize", unsafe.Sizeof(cMouseEncoderSize{}))
	checkSize("GhosttyGridRef", unsafe.Sizeof(cGridRef{}))
	checkSize("GhosttySelection", unsafe.Sizeof(cSelection{}))
	checkSize("GhosttySelectionGestureGeometry", unsafe.Sizeof(cSelectionGestureGeometry{}))
	checkSize("GhosttySurfacePosition", unsafe.Sizeof(cSurfacePosition{}))
	checkSize("GhosttyString", unsafe.Sizeof(cString{}))
	checkSize("GhosttyBuffer", unsafe.Sizeof(cBuffer{}))
}

func TestVTWriteAndRenderSnapshot(t *testing.T) {
	requireGhostty(t)

	term, err := NewTerminal(40, 10, TerminalOptions{})
	require.NoError(t, err)
	defer term.Close()

	// Bold + curly underline + truecolor fg/bg + wide CJK char + bar cursor.
	term.Write([]byte("\x1b[1;4:3;38;2;255;128;64;48;2;10;20;30mHi\x1b[0m中\x1b[5 q"))

	frame, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.Equal(t, uint16(40), frame.Cols)
	assert.Equal(t, uint16(10), frame.Rows)
	assert.Equal(t, RenderDirtyFull, frame.Dirty)
	assert.Equal(t, CursorBar, frame.Cursor.Style)
	assert.True(t, frame.Cursor.Visible)
	assert.True(t, frame.Cursor.ViewportVisible)
	assert.Equal(t, uint16(4), frame.Cursor.X)
	assert.Equal(t, uint16(0), frame.Cursor.Y)

	require.Len(t, frame.Lines, 10)
	row0 := frame.Lines[0]
	require.Len(t, row0.Cells, 40)

	// Cell 0: 'H' with bold, curly underline, truecolor FG/BG.
	c0 := row0.Cells[0]
	assert.Equal(t, "H", c0.Text)
	assert.Equal(t, 'H', c0.Rune)
	assert.Equal(t, CellNarrow, c0.Wide)
	assert.NotZero(t, c0.Style.Flags&StyleFlagBold)
	assert.Equal(t, UnderlineCurly, c0.Style.UnderlineStyle())
	assert.True(t, c0.HasFG)
	assert.Equal(t, ColorRGB{255, 128, 64}, c0.FG)
	assert.True(t, c0.HasBG)
	assert.Equal(t, ColorRGB{10, 20, 30}, c0.BG)

	// Cell 2 & 3: wide character '中' + spacer tail.
	assert.Equal(t, "中", row0.Cells[2].Text)
	assert.Equal(t, CellWide, row0.Cells[2].Wide)
	assert.Equal(t, CellSpacerTail, row0.Cells[3].Wide)

	// Subsequent snapshot with no writes should be clean.
	frame2, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.Equal(t, RenderDirtyFalse, frame2.Dirty)

	// Writing to row 1 only should produce partial dirty state.
	term.Write([]byte("\r\nnext"))
	frame3, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.Equal(t, RenderDirtyPartial, frame3.Dirty)
	assert.Equal(t, "n", frame3.Lines[1].Cells[0].Text)
}

func TestResizeAndScrollback(t *testing.T) {
	requireGhostty(t)

	term, err := NewTerminal(40, 5, TerminalOptions{
		ScrollbackMaxLines: 500,
	})
	require.NoError(t, err)
	defer term.Close()

	for i := range 30 {
		term.Write([]byte("line "))
		term.Write([]byte{byte('A' + (i % 26))})
		term.Write([]byte("\r\n"))
	}

	total, offset, visLen, ok := term.Scrollbar()
	require.True(t, ok)
	assert.Equal(t, uint64(5), visLen)
	assert.Greater(t, total, uint64(5))
	assert.Equal(t, total-visLen, offset)

	// Scroll to top (exercises struct-by-value ABI).
	term.ScrollViewportTop()
	_, topOff, _, ok := term.Scrollbar()
	require.True(t, ok)
	assert.Equal(t, uint64(0), topOff)

	// Scroll down by delta +3.
	term.ScrollViewportDelta(3)
	_, deltaOff, _, ok := term.Scrollbar()
	require.True(t, ok)
	assert.Equal(t, uint64(3), deltaOff)

	// Scroll back to bottom.
	term.ScrollViewportBottom()
	_, botOff, _, ok := term.Scrollbar()
	require.True(t, ok)
	assert.Equal(t, total-visLen, botOff)

	// Resize terminal.
	require.NoError(t, term.Resize(60, 10, 9, 18))
	frame, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.Equal(t, uint16(60), frame.Cols)
	assert.Equal(t, uint16(10), frame.Rows)
}

func TestKeyAndMouseAndFocusEncoding(t *testing.T) {
	requireGhostty(t)

	term, err := NewTerminal(80, 24, TerminalOptions{})
	require.NoError(t, err)
	defer term.Close()

	// Ctrl+C -> 0x03.
	seq, err := term.EncodeKey(KeyEvent{
		Action:             KeyPress,
		Key:                KeyC,
		Mods:               ModCtrl,
		UnshiftedCodepoint: 'c',
	})
	require.NoError(t, err)
	assert.Equal(t, []byte{0x03}, seq)

	// ArrowUp normal -> ESC [ A; application cursor mode -> ESC O A.
	seq, err = term.EncodeKey(KeyEvent{Action: KeyPress, Key: KeyArrowUp})
	require.NoError(t, err)
	assert.Equal(t, []byte("\x1b[A"), seq)

	term.Write([]byte("\x1b[?1h"))
	seq, err = term.EncodeKey(KeyEvent{Action: KeyPress, Key: KeyArrowUp})
	require.NoError(t, err)
	assert.Equal(t, []byte("\x1bOA"), seq)

	// UTF-8 text.
	seq, err = term.EncodeKey(KeyEvent{
		Action: KeyPress,
		Key:    KeyUnidentified,
		UTF8:   "你好",
	})
	require.NoError(t, err)
	assert.Equal(t, []byte("你好"), seq)

	// Mouse tracking initially off.
	assert.False(t, term.MouseTrackingActive())
	assert.False(t, term.FocusReportingActive())

	// Enable SGR normal mouse reporting & focus reporting.
	term.Write([]byte("\x1b[?1000;1006;1004h"))
	assert.True(t, term.MouseTrackingActive())
	assert.True(t, term.FocusReportingActive())

	// Left press at pixel (25, 45) with 10x20 cells -> 1-based cell (3, 3) -> ESC[<0;3;3M.
	// Also verifies float struct-by-value ABI for ghostty_mouse_event_set_position!
	mseq, err := term.EncodeMouse(MouseEvent{
		Action:           MousePress,
		Button:           MouseButtonLeft,
		X:                25,
		Y:                45,
		ScreenWidth:      800,
		ScreenHeight:     480,
		CellWidth:        10,
		CellHeight:       20,
		AnyButtonPressed: true,
	})
	require.NoError(t, err)
	assert.Equal(t, []byte("\x1b[<0;3;3M"), mseq)

	// Release -> ESC[<0;3;3m.
	mseq, err = term.EncodeMouse(MouseEvent{
		Action:       MouseRelease,
		Button:       MouseButtonLeft,
		X:            25,
		Y:            45,
		ScreenWidth:  800,
		ScreenHeight: 480,
		CellWidth:    10,
		CellHeight:   20,
	})
	require.NoError(t, err)
	assert.Equal(t, []byte("\x1b[<0;3;3m"), mseq)

	// Focus encoding.
	fIn, err := term.EncodeFocus(true)
	require.NoError(t, err)
	assert.Equal(t, []byte("\x1b[I"), fIn)

	fOut, err := term.EncodeFocus(false)
	require.NoError(t, err)
	assert.Equal(t, []byte("\x1b[O"), fOut)
}

func TestPaste(t *testing.T) {
	requireGhostty(t)

	term, err := NewTerminal(80, 24, TerminalOptions{})
	require.NoError(t, err)
	defer term.Close()

	// Unbracketed safe paste.
	enc, safe, err := term.Paste("hello")
	require.NoError(t, err)
	assert.True(t, safe)
	assert.Equal(t, []byte("hello"), enc)

	// Unsafe multi-line paste.
	enc, safe, err = term.Paste("echo hi\n")
	require.NoError(t, err)
	assert.False(t, safe)
	assert.Equal(t, []byte("echo hi\r"), enc)

	// Enable bracketed paste mode.
	term.Write([]byte("\x1b[?2004h"))
	enc, safe, err = term.Paste("hello")
	require.NoError(t, err)
	assert.True(t, safe)
	assert.Equal(t, []byte("\x1b[200~hello\x1b[201~"), enc)
}

func TestCallbacks(t *testing.T) {
	requireGhostty(t)

	var ptyOut bytes.Buffer
	var titles []string
	var bells int
	var term *Terminal

	var err error
	term, err = NewTerminal(80, 24, TerminalOptions{
		OnWritePTY: func(b []byte) {
			ptyOut.Write(b)
		},
		OnTitleChanged: func(title string) {
			titles = append(titles, title)
			// Verify calling methods on Terminal inside callback does not deadlock.
			_ = term.Title()
		},
		OnBell: func() {
			bells++
		},
	})
	require.NoError(t, err)
	defer term.Close()

	// Trigger DA1 (\x1b[c), DSR cursor position (\x1b[6n), OSC 2 title, and BEL (\x07).
	term.Write([]byte("\x1b[c\x1b[6n\x1b]2;Trayscale SSH\x07\x07"))

	assert.Contains(t, ptyOut.String(), "\x1b[?")
	assert.Contains(t, ptyOut.String(), "\x1b[1;1R")
	assert.Equal(t, []string{"Trayscale SSH"}, titles)
	assert.Equal(t, "Trayscale SSH", term.Title())
	assert.Equal(t, 1, bells)
}

func TestSelectionAndFormatter(t *testing.T) {
	requireGhostty(t)

	term, err := NewTerminal(40, 10, TerminalOptions{})
	require.NoError(t, err)
	defer term.Close()

	term.Write([]byte("hello world\r\nsecond line"))

	// Drag-select "world" on row 0 (cols 6..10) with cellW=10, cellH=20.
	// Exercises callGridRef struct-by-value ABI!
	require.NoError(t, term.SelectionPress(61, 10, 10, 20, 1_000_000))
	require.NoError(t, term.SelectionDrag(108, 10, 10, 20, false))
	require.NoError(t, term.SelectionRelease(108, 10, 10, 20))

	assert.Equal(t, "world", term.SelectedText())

	frame, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.True(t, frame.Lines[0].HasSelection)
	assert.Equal(t, uint16(6), frame.Lines[0].SelStart)
	assert.Equal(t, uint16(10), frame.Lines[0].SelEnd)
	assert.True(t, frame.Lines[0].Cells[6].Selected)
	assert.False(t, frame.Lines[0].Cells[5].Selected)

	// Clear selection.
	require.NoError(t, term.ClearSelection())
	assert.Empty(t, term.SelectedText())

	// Double-click word selection on "hello" (col 2, row 0).
	require.NoError(t, term.SelectionPress(25, 10, 10, 20, 10_000_000))
	require.NoError(t, term.SelectionRelease(25, 10, 10, 20))
	require.NoError(t, term.SelectionPress(25, 10, 10, 20, 110_000_000))
	require.NoError(t, term.SelectionRelease(25, 10, 10, 20))
	assert.Equal(t, "hello", term.SelectedText())

	// SelectAll.
	require.NoError(t, term.SelectAll())
	assert.Equal(t, "hello world\nsecond line", term.SelectedText())
}

func TestSetColorsAndReset(t *testing.T) {
	requireGhostty(t)

	term, err := NewTerminal(40, 10, TerminalOptions{})
	require.NoError(t, err)
	defer term.Close()

	pal, err := DefaultPalette()
	require.NoError(t, err)
	pal[1] = ColorRGB{200, 10, 20}

	fg := ColorRGB{230, 230, 230}
	bg := ColorRGB{20, 24, 28}
	require.NoError(t, term.SetColors(fg, bg, &pal))

	term.Write([]byte("colored\x1b]2;MyTitle\x07"))
	frame, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.Equal(t, fg, frame.Foreground)
	assert.Equal(t, bg, frame.Background)
	assert.Equal(t, ColorRGB{200, 10, 20}, frame.Palette[1])

	term.Reset()
	frameAfter, err := term.RenderSnapshot()
	require.NoError(t, err)
	assert.Empty(t, frameAfter.Lines[0].Cells[0].Text)
}
