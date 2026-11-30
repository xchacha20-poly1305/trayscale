package ghosttyvt

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"
)

var ErrClosed = errors.New("ghostty-vt: terminal closed")

var (
	termRegistry sync.Map // uintptr -> *Terminal
	nextTermID   atomic.Uintptr
)

// TerminalOptions configures a new Terminal instance.
type TerminalOptions struct {
	ScrollbackMaxBytes uint64
	ScrollbackMaxLines uint64
	TerminfoName       string
	OnWritePTY         func([]byte)
	OnTitleChanged     func(string)
	OnBell             func()
}

// KeyEvent describes a normalized keyboard input event.
type KeyEvent struct {
	Action             KeyAction
	Key                Key
	Mods               Mods
	ConsumedMods       Mods
	Composing          bool
	UTF8               string
	UnshiftedCodepoint rune
}

// MouseEvent describes a normalized mouse input event.
type MouseEvent struct {
	Action           MouseAction
	Button           MouseButton
	Mods             Mods
	X                float32
	Y                float32
	ScreenWidth      uint32
	ScreenHeight     uint32
	CellWidth        uint32
	CellHeight       uint32
	PaddingTop       uint32
	PaddingBottom    uint32
	PaddingRight     uint32
	PaddingLeft      uint32
	AnyButtonPressed bool
}

// CursorState describes the terminal cursor for rendering.
type CursorState struct {
	X               uint16
	Y               uint16
	Visible         bool
	ViewportVisible bool
	WideTail        bool
	Blinking        bool
	PasswordInput   bool
	Style           CursorStyle
}

// Cell represents a single rendered cell in a row.
type Cell struct {
	Text     string
	Rune     rune
	Wide     CellWidth
	Style    Style
	FG       ColorRGB
	BG       ColorRGB
	HasFG    bool
	HasBG    bool
	Selected bool
}

// Row represents a single row in a rendered frame.
type Row struct {
	Y            int32
	Dirty        bool
	HasSelection bool
	SelStart     uint16
	SelEnd       uint16
	Cells        []Cell
}

// Frame holds a complete render snapshot of the terminal viewport.
type Frame struct {
	Dirty          RenderDirty
	Cols           uint16
	Rows           uint16
	Background     ColorRGB
	Foreground     ColorRGB
	CursorColor    ColorRGB
	HasCursorColor bool
	Palette        [256]ColorRGB
	Cursor         CursorState
	Lines          []Row
}

// Terminal wraps a libghostty-vt terminal emulator and its companion state.
type Terminal struct {
	mu     sync.Mutex
	closed bool
	id     uintptr

	cols uint16
	rows uint16

	term         uintptr
	renderState  uintptr
	rowIter      uintptr
	rowCells     uintptr
	keyEncoder   uintptr
	keyEvent     uintptr
	mouseEncoder uintptr
	mouseEvent   uintptr
	gesture      uintptr
	pressEvent   uintptr
	dragEvent    uintptr
	releaseEvent uintptr

	onWritePTY     func([]byte)
	onTitleChanged func(string)
	onBell         func()

	pendingPTY    [][]byte
	pendingTitles []string
	pendingBells  int
}

// NewTerminal creates a new libghostty-vt terminal with the given grid size and options.
func NewTerminal(cols, rows uint16, opts TerminalOptions) (*Terminal, error) {
	if !Available() {
		return nil, loadErr
	}

	t := &Terminal{
		cols:           cols,
		rows:           rows,
		onWritePTY:     opts.OnWritePTY,
		onTitleChanged: opts.OnTitleChanged,
		onBell:         opts.OnBell,
	}

	cleanup := func() {
		t.freeHandlesLocked()
	}

	if err := Result(cTerminalNew(0, &t.term, cols, rows)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cRenderStateNew(0, &t.renderState)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cRenderStateRowIterNew(0, &t.rowIter)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cRenderStateRowCellsNew(0, &t.rowCells)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cKeyEncoderNew(0, &t.keyEncoder)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cKeyEventNew(0, &t.keyEvent)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cMouseEncoderNew(0, &t.mouseEncoder)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cMouseEventNew(0, &t.mouseEvent)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cSelGestureNew(0, &t.gesture)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cSelGestureEventNew(0, &t.pressEvent, cSelGestureEventPress)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cSelGestureEventNew(0, &t.dragEvent, cSelGestureEventDrag)).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cSelGestureEventNew(0, &t.releaseEvent, cSelGestureEventRelease)).err(); err != nil {
		cleanup()
		return nil, err
	}

	trackLastCell := true
	if err := Result(cMouseEncoderSet(t.mouseEncoder, cMouseEncoderOptTrackLastCell, unsafe.Pointer(&trackLastCell))).err(); err != nil {
		cleanup()
		return nil, err
	}
	repeatDist := 5.0
	repeatInterval := uint64(500_000_000)
	if err := Result(cSelGestureEventSet(t.pressEvent, cSelGestureOptRepeatDistance, unsafe.Pointer(&repeatDist))).err(); err != nil {
		cleanup()
		return nil, err
	}
	if err := Result(cSelGestureEventSet(t.pressEvent, cSelGestureOptRepeatIntervalNS, unsafe.Pointer(&repeatInterval))).err(); err != nil {
		cleanup()
		return nil, err
	}

	t.id = nextTermID.Add(1)
	termRegistry.Store(t.id, t)

	if err := Result(cTerminalSetUintptr(t.term, cTermOptUserdata, t.id)).err(); err != nil {
		termRegistry.Delete(t.id)
		cleanup()
		return nil, err
	}
	if opts.OnWritePTY != nil {
		if err := Result(cTerminalSetUintptr(t.term, cTermOptWritePty, cbWritePty)).err(); err != nil {
			termRegistry.Delete(t.id)
			cleanup()
			return nil, err
		}
	}
	if opts.OnTitleChanged != nil {
		if err := Result(cTerminalSetUintptr(t.term, cTermOptTitleChanged, cbTitleChanged)).err(); err != nil {
			termRegistry.Delete(t.id)
			cleanup()
			return nil, err
		}
	}
	if opts.OnBell != nil {
		if err := Result(cTerminalSetUintptr(t.term, cTermOptBell, cbBell)).err(); err != nil {
			termRegistry.Delete(t.id)
			cleanup()
			return nil, err
		}
	}

	if opts.ScrollbackMaxBytes > 0 {
		v := uintptr(opts.ScrollbackMaxBytes)
		if err := Result(cTerminalSetPtr(t.term, cTermOptScrollbackMaxBytes, unsafe.Pointer(&v))).err(); err != nil {
			termRegistry.Delete(t.id)
			cleanup()
			return nil, err
		}
	}
	if opts.ScrollbackMaxLines > 0 {
		v := uintptr(opts.ScrollbackMaxLines)
		if err := Result(cTerminalSetPtr(t.term, cTermOptScrollbackMaxLines, unsafe.Pointer(&v))).err(); err != nil {
			termRegistry.Delete(t.id)
			cleanup()
			return nil, err
		}
	}
	if opts.TerminfoName != "" {
		b := []byte(opts.TerminfoName)
		cs := cString{Ptr: uintptr(unsafe.Pointer(&b[0])), Len: uintptr(len(b))}
		err := Result(cTerminalSetPtr(t.term, cTermOptTerminfoName, unsafe.Pointer(&cs))).err()
		runtime.KeepAlive(b)
		if err != nil {
			termRegistry.Delete(t.id)
			cleanup()
			return nil, err
		}
	}

	return t, nil
}

// Close frees all native resources held by the Terminal. It is safe to call multiple times.
func (t *Terminal) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	if t.id != 0 {
		termRegistry.Delete(t.id)
	}
	if t.term != 0 {
		cTerminalSetUintptr(t.term, cTermOptWritePty, 0)
		cTerminalSetUintptr(t.term, cTermOptTitleChanged, 0)
		cTerminalSetUintptr(t.term, cTermOptBell, 0)
		cTerminalSetUintptr(t.term, cTermOptUserdata, 0)
	}
	t.freeHandlesLocked()
}

func (t *Terminal) freeHandlesLocked() {
	if t.releaseEvent != 0 {
		cSelGestureEventFree(t.releaseEvent)
		t.releaseEvent = 0
	}
	if t.dragEvent != 0 {
		cSelGestureEventFree(t.dragEvent)
		t.dragEvent = 0
	}
	if t.pressEvent != 0 {
		cSelGestureEventFree(t.pressEvent)
		t.pressEvent = 0
	}
	if t.gesture != 0 {
		cSelGestureFree(t.gesture, t.term)
		t.gesture = 0
	}
	if t.mouseEvent != 0 {
		cMouseEventFree(t.mouseEvent)
		t.mouseEvent = 0
	}
	if t.mouseEncoder != 0 {
		cMouseEncoderFree(t.mouseEncoder)
		t.mouseEncoder = 0
	}
	if t.keyEvent != 0 {
		cKeyEventFree(t.keyEvent)
		t.keyEvent = 0
	}
	if t.keyEncoder != 0 {
		cKeyEncoderFree(t.keyEncoder)
		t.keyEncoder = 0
	}
	if t.rowCells != 0 {
		cRenderStateRowCellsFree(t.rowCells)
		t.rowCells = 0
	}
	if t.rowIter != 0 {
		cRenderStateRowIterFree(t.rowIter)
		t.rowIter = 0
	}
	if t.renderState != 0 {
		cRenderStateFree(t.renderState)
		t.renderState = 0
	}
	if t.term != 0 {
		cTerminalFree(t.term)
		t.term = 0
	}
}

// Reset performs a full terminal reset (RIS).
func (t *Terminal) Reset() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	cTerminalReset(t.term)
	cMouseEncoderReset(t.mouseEncoder)
	cSelGestureReset(t.gesture, t.term)
	pty, titles, bells := t.takeEffectsLocked()
	t.mu.Unlock()
	t.dispatchEffects(pty, titles, bells)
}

// Write feeds VT-encoded bytes into the terminal parser.
func (t *Terminal) Write(data []byte) {
	if len(data) == 0 {
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	cTerminalVtWrite(t.term, unsafe.Pointer(&data[0]), uintptr(len(data)))
	runtime.KeepAlive(data)
	pty, titles, bells := t.takeEffectsLocked()
	t.mu.Unlock()
	t.dispatchEffects(pty, titles, bells)
}

// Resize updates the terminal grid and cell pixel dimensions.
func (t *Terminal) Resize(cols, rows uint16, cellW, cellH uint32) error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return ErrClosed
	}
	err := Result(cTerminalResize(t.term, cols, rows, cellW, cellH)).err()
	if err == nil {
		t.cols = cols
		t.rows = rows
	}
	pty, titles, bells := t.takeEffectsLocked()
	t.mu.Unlock()
	t.dispatchEffects(pty, titles, bells)
	return err
}

// ScrollViewportDelta scrolls the viewport by delta rows (negative scrolls up).
func (t *Terminal) ScrollViewportDelta(delta int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	_ = callScrollViewport(t.term, cScrollViewportDelta, uint64(int64(delta)))
}

// ScrollViewportTop scrolls the viewport to the top of scrollback.
func (t *Terminal) ScrollViewportTop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	_ = callScrollViewport(t.term, cScrollViewportTop, 0)
}

// ScrollViewportBottom scrolls the viewport to the bottom (active area).
func (t *Terminal) ScrollViewportBottom() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	_ = callScrollViewport(t.term, cScrollViewportBottom, 0)
}

// ScrollViewportRow scrolls the viewport to an absolute row offset from the top of scrollback.
func (t *Terminal) ScrollViewportRow(row uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	_ = callScrollViewport(t.term, cScrollViewportRow, row)
}

// Scrollbar returns the terminal's scrollable area dimensions (total, offset, visible len).
func (t *Terminal) Scrollbar() (total, offset, length uint64, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return 0, 0, 0, false
	}
	var sb cTerminalScrollbar
	if Result(cTerminalGet(t.term, cTermDataScrollbar, unsafe.Pointer(&sb))) != ResultSuccess {
		return 0, 0, 0, false
	}
	return sb.Total, sb.Offset, sb.Len, true
}

// SetColors sets the default foreground, background, and optional 256-color palette.
func (t *Terminal) SetColors(fg, bg ColorRGB, palette *[256]ColorRGB) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	if err := Result(cTerminalSetPtr(t.term, cTermOptColorForeground, unsafe.Pointer(&fg))).err(); err != nil {
		return err
	}
	if err := Result(cTerminalSetPtr(t.term, cTermOptColorBackground, unsafe.Pointer(&bg))).err(); err != nil {
		return err
	}
	if palette != nil {
		if err := Result(cTerminalSetPtr(t.term, cTermOptColorPalette, unsafe.Pointer(palette))).err(); err != nil {
			return err
		}
	}
	return nil
}

// SetCursorColor sets or clears (when nil) the default cursor color.
func (t *Terminal) SetCursorColor(c *ColorRGB) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	return Result(cTerminalSetPtr(t.term, cTermOptColorCursor, unsafe.Pointer(c))).err()
}

// SetDefaultCursorStyle sets the default cursor shape and blink state restored by DECSCUSR 0.
func (t *Terminal) SetDefaultCursorStyle(style CursorStyle, blink bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	if err := Result(cTerminalSetPtr(t.term, cTermOptDefaultCursorStyle, unsafe.Pointer(&style))).err(); err != nil {
		return err
	}
	return Result(cTerminalSetPtr(t.term, cTermOptDefaultCursorBlink, unsafe.Pointer(&blink))).err()
}

// EncodeKey encodes a keyboard event according to the terminal's current input modes.
func (t *Terminal) EncodeKey(ev KeyEvent) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, ErrClosed
	}
	if err := Result(cKeyEncoderSetFromTerminal(t.keyEncoder, t.term)).err(); err != nil {
		return nil, err
	}
	if err := Result(cKeyEventSetAction(t.keyEvent, int32(ev.Action))).err(); err != nil {
		return nil, err
	}
	if err := Result(cKeyEventSetKey(t.keyEvent, int32(ev.Key))).err(); err != nil {
		return nil, err
	}
	if err := Result(cKeyEventSetMods(t.keyEvent, uint16(ev.Mods))).err(); err != nil {
		return nil, err
	}
	if err := Result(cKeyEventSetConsumedMods(t.keyEvent, uint16(ev.ConsumedMods))).err(); err != nil {
		return nil, err
	}
	if err := Result(cKeyEventSetComposing(t.keyEvent, ev.Composing)).err(); err != nil {
		return nil, err
	}
	if err := Result(cKeyEventSetUnshiftedCodepoint(t.keyEvent, uint32(ev.UnshiftedCodepoint))).err(); err != nil {
		return nil, err
	}

	var utf8Bytes []byte
	var utf8Ptr unsafe.Pointer
	if ev.UTF8 != "" {
		utf8Bytes = []byte(ev.UTF8)
		utf8Ptr = unsafe.Pointer(&utf8Bytes[0])
	}
	if err := Result(cKeyEventSetUTF8(t.keyEvent, utf8Ptr, uintptr(len(utf8Bytes)))).err(); err != nil {
		return nil, err
	}

	var buf [128]byte
	var written uintptr
	res := Result(cKeyEncoderEncode(t.keyEncoder, t.keyEvent, unsafe.Pointer(&buf[0]), uintptr(len(buf)), &written))
	if res == ResultOutOfSpace {
		dyn := make([]byte, int(written))
		res = Result(cKeyEncoderEncode(t.keyEncoder, t.keyEvent, unsafe.Pointer(&dyn[0]), uintptr(len(dyn)), &written))
		runtime.KeepAlive(utf8Bytes)
		if err := res.err(); err != nil {
			return nil, err
		}
		return dyn[:int(written)], nil
	}
	runtime.KeepAlive(utf8Bytes)
	if err := res.err(); err != nil {
		return nil, err
	}
	if written == 0 {
		return nil, nil
	}
	out := make([]byte, int(written))
	copy(out, buf[:int(written)])
	return out, nil
}

// EncodeMouse encodes a mouse event according to the terminal's current mouse modes.
func (t *Terminal) EncodeMouse(ev MouseEvent) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, ErrClosed
	}
	if err := Result(cMouseEncoderSetFromTerminal(t.mouseEncoder, t.term)).err(); err != nil {
		return nil, err
	}
	if ev.CellWidth > 0 && ev.CellHeight > 0 {
		sz := cMouseEncoderSize{
			Size:          unsafe.Sizeof(cMouseEncoderSize{}),
			ScreenWidth:   ev.ScreenWidth,
			ScreenHeight:  ev.ScreenHeight,
			CellWidth:     ev.CellWidth,
			CellHeight:    ev.CellHeight,
			PaddingTop:    ev.PaddingTop,
			PaddingBottom: ev.PaddingBottom,
			PaddingRight:  ev.PaddingRight,
			PaddingLeft:   ev.PaddingLeft,
		}
		if err := Result(cMouseEncoderSet(t.mouseEncoder, cMouseEncoderOptSize, unsafe.Pointer(&sz))).err(); err != nil {
			return nil, err
		}
	}
	anyBtn := ev.AnyButtonPressed
	if err := Result(cMouseEncoderSet(t.mouseEncoder, cMouseEncoderOptAnyButtonPressed, unsafe.Pointer(&anyBtn))).err(); err != nil {
		return nil, err
	}

	if err := Result(cMouseEventSetAction(t.mouseEvent, int32(ev.Action))).err(); err != nil {
		return nil, err
	}
	if ev.Button == MouseButtonUnknown {
		if err := Result(cMouseEventClearButton(t.mouseEvent)).err(); err != nil {
			return nil, err
		}
	} else {
		if err := Result(cMouseEventSetButton(t.mouseEvent, int32(ev.Button))).err(); err != nil {
			return nil, err
		}
	}
	if err := Result(cMouseEventSetMods(t.mouseEvent, uint16(ev.Mods))).err(); err != nil {
		return nil, err
	}
	if err := callMouseEventSetPosition(t.mouseEvent, ev.X, ev.Y).err(); err != nil {
		return nil, err
	}

	var buf [128]byte
	var written uintptr
	res := Result(cMouseEncoderEncode(t.mouseEncoder, t.mouseEvent, unsafe.Pointer(&buf[0]), uintptr(len(buf)), &written))
	if res == ResultOutOfSpace {
		dyn := make([]byte, int(written))
		res = Result(cMouseEncoderEncode(t.mouseEncoder, t.mouseEvent, unsafe.Pointer(&dyn[0]), uintptr(len(dyn)), &written))
		if err := res.err(); err != nil {
			return nil, err
		}
		return dyn[:int(written)], nil
	}
	if err := res.err(); err != nil {
		return nil, err
	}
	if written == 0 {
		return nil, nil
	}
	out := make([]byte, int(written))
	copy(out, buf[:int(written)])
	return out, nil
}

// EncodeFocus encodes a focus gained or lost escape sequence.
func (t *Terminal) EncodeFocus(focused bool) ([]byte, error) {
	if !Available() {
		return nil, loadErr
	}
	ev := cFocusLost
	if focused {
		ev = cFocusGained
	}
	var buf [16]byte
	var written uintptr
	if err := Result(cFocusEncode(ev, unsafe.Pointer(&buf[0]), uintptr(len(buf)), &written)).err(); err != nil {
		return nil, err
	}
	out := make([]byte, int(written))
	copy(out, buf[:int(written)])
	return out, nil
}

// Paste checks whether text is safe to paste and encodes it per the terminal's bracketed paste mode.
func (t *Terminal) Paste(text string) (encoded []byte, safe bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, false, ErrClosed
	}

	data := []byte(text)
	var dataPtr unsafe.Pointer
	if len(data) > 0 {
		dataPtr = unsafe.Pointer(&data[0])
	}
	safe = cPasteIsSafe(dataPtr, uintptr(len(data)))

	modeCfg := cTerminalModeConfig{Mode: cModeBracketedPaste}
	if err := Result(cTerminalGet(t.term, cTermDataMode, unsafe.Pointer(&modeCfg))).err(); err != nil {
		return nil, safe, err
	}
	bracketed := modeCfg.Value

	var written uintptr
	res := Result(cPasteEncode(dataPtr, uintptr(len(data)), bracketed, nil, 0, &written))
	if res == ResultSuccess {
		runtime.KeepAlive(data)
		return nil, safe, nil
	}
	if res != ResultOutOfSpace {
		runtime.KeepAlive(data)
		return nil, safe, res
	}

	out := make([]byte, int(written))
	res = Result(cPasteEncode(dataPtr, uintptr(len(data)), bracketed, unsafe.Pointer(&out[0]), uintptr(len(out)), &written))
	runtime.KeepAlive(data)
	if err := res.err(); err != nil {
		return nil, safe, err
	}
	return out[:int(written)], safe, nil
}

// MouseTrackingActive reports whether any terminal mouse tracking mode is enabled.
func (t *Terminal) MouseTrackingActive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	var active bool
	if Result(cTerminalGet(t.term, cTermDataMouseTracking, unsafe.Pointer(&active))) != ResultSuccess {
		return false
	}
	return active
}

// FocusReportingActive reports whether DEC mode 1004 focus reporting is enabled.
func (t *Terminal) FocusReportingActive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	cfg := cTerminalModeConfig{Mode: cModeFocusEvent}
	if Result(cTerminalGet(t.term, cTermDataMode, unsafe.Pointer(&cfg))) != ResultSuccess {
		return false
	}
	return cfg.Value
}

// Title returns the terminal's current title.
func (t *Terminal) Title() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ""
	}
	var cs cString
	if Result(cTerminalGet(t.term, cTermDataTitle, unsafe.Pointer(&cs))) != ResultSuccess {
		return ""
	}
	return string(ptrToSlice(cs.Ptr, cs.Len))
}

// PWD returns the terminal's current working directory string (from OSC 7/9/1337).
func (t *Terminal) PWD() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ""
	}
	var cs cString
	if Result(cTerminalGet(t.term, cTermDataPWD, unsafe.Pointer(&cs))) != ResultSuccess {
		return ""
	}
	return string(ptrToSlice(cs.Ptr, cs.Len))
}

// RenderSnapshot updates the render state from the terminal and returns a snapshot Frame.
func (t *Terminal) RenderSnapshot() (*Frame, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, ErrClosed
	}

	if err := Result(cRenderStateUpdate(t.renderState, t.term)).err(); err != nil {
		return nil, err
	}

	var dirty RenderDirty
	if err := Result(cRenderStateGet(t.renderState, cRenderStateDataDirty, unsafe.Pointer(&dirty))).err(); err != nil {
		return nil, err
	}

	var cols, rows uint16
	if err := Result(cRenderStateGet(t.renderState, cRenderStateDataCols, unsafe.Pointer(&cols))).err(); err != nil {
		return nil, err
	}
	if err := Result(cRenderStateGet(t.renderState, cRenderStateDataRows, unsafe.Pointer(&rows))).err(); err != nil {
		return nil, err
	}

	cur := cRenderStateCursor{Size: unsafe.Sizeof(cRenderStateCursor{})}
	if err := Result(cRenderStateGet(t.renderState, cRenderStateDataCursor, unsafe.Pointer(&cur))).err(); err != nil {
		return nil, err
	}

	col := cRenderStateColors{Size: unsafe.Sizeof(cRenderStateColors{})}
	if err := Result(cRenderStateGet(t.renderState, cRenderStateDataColors, unsafe.Pointer(&col))).err(); err != nil {
		return nil, err
	}

	if err := Result(cRenderStateGet(t.renderState, cRenderStateDataRowIterator, unsafe.Pointer(&t.rowIter))).err(); err != nil {
		return nil, err
	}

	frame := &Frame{
		Dirty:          dirty,
		Cols:           cols,
		Rows:           rows,
		Background:     col.Background,
		Foreground:     col.Foreground,
		CursorColor:    col.Cursor,
		HasCursorColor: col.CursorHasValue,
		Palette:        col.Palette,
		Cursor: CursorState{
			X:               cur.ViewportX,
			Y:               cur.ViewportY,
			Visible:         cur.Visible,
			ViewportVisible: cur.ViewportHasValue,
			WideTail:        cur.WideTail,
			Blinking:        cur.Blinking,
			PasswordInput:   cur.PasswordInput,
			Style:           cur.VisualStyle,
		},
		Lines: make([]Row, 0, rows),
	}

	cellKeys := [3]int32{
		cRenderCellsDataRaw,
		cRenderCellsDataStyle,
		cRenderCellsDataGraphemesUTF8,
	}
	var utf8Buf [64]byte

	for cRenderStateRowIterNext(t.rowIter) {
		var rowDirty bool
		if err := Result(cRenderStateRowGet(t.rowIter, cRenderRowDataDirty, unsafe.Pointer(&rowDirty))).err(); err != nil {
			return nil, err
		}
		var viewportY int32
		if err := Result(cRenderStateRowGet(t.rowIter, cRenderRowDataViewportY, unsafe.Pointer(&viewportY))).err(); err != nil {
			return nil, err
		}

		rowSel := cRenderStateRowSelection{Size: unsafe.Sizeof(cRenderStateRowSelection{})}
		hasSel := Result(cRenderStateRowGet(t.rowIter, cRenderRowDataSelection, unsafe.Pointer(&rowSel))) == ResultSuccess

		if err := Result(cRenderStateRowGet(t.rowIter, cRenderRowDataCells, unsafe.Pointer(&t.rowCells))).err(); err != nil {
			return nil, err
		}

		row := Row{
			Y:            viewportY,
			Dirty:        rowDirty,
			HasSelection: hasSel,
			SelStart:     rowSel.StartX,
			SelEnd:       rowSel.EndX,
			Cells:        make([]Cell, 0, cols),
		}

		var colIdx uint16
		for cRenderStateRowCellsNext(t.rowCells) {
			var rawCell uint64
			var style Style
			gbuf := cBuffer{
				Ptr: uintptr(unsafe.Pointer(&utf8Buf[0])),
				Cap: uintptr(len(utf8Buf)),
			}
			vals := [3]unsafe.Pointer{
				unsafe.Pointer(&rawCell),
				unsafe.Pointer(&style),
				unsafe.Pointer(&gbuf),
			}
			var written uintptr
			res := Result(cRenderStateRowCellsGetMulti(
				t.rowCells,
				uintptr(len(cellKeys)),
				unsafe.Pointer(&cellKeys[0]),
				unsafe.Pointer(&vals[0]),
				unsafe.Pointer(&written),
			))

			var text string
			var firstRune rune
			if res == ResultOutOfSpace && written == 2 && gbuf.Len > 0 {
				bigBuf := make([]byte, int(gbuf.Len))
				gbuf2 := cBuffer{
					Ptr: uintptr(unsafe.Pointer(&bigBuf[0])),
					Cap: uintptr(len(bigBuf)),
				}
				if err := Result(cRenderStateRowCellsGet(t.rowCells, cRenderCellsDataGraphemesUTF8, unsafe.Pointer(&gbuf2))).err(); err != nil {
					return nil, err
				}
				text = string(bigBuf[:int(gbuf2.Len)])
				firstRune, _ = utf8.DecodeRuneInString(text)
			} else if err := res.err(); err != nil {
				return nil, err
			} else if gbuf.Len > 0 {
				text = string(utf8Buf[:int(gbuf.Len)])
				firstRune, _ = utf8.DecodeRuneInString(text)
			}

			var wide CellWidth
			if err := Result(cCellGet(rawCell, cCellDataWide, unsafe.Pointer(&wide))).err(); err != nil {
				return nil, err
			}

			fg, hasFG := style.FG.Resolve(col.Foreground, &col.Palette)
			bg, hasBG := style.BG.Resolve(col.Background, &col.Palette)
			if !hasBG {
				var contentTag int32
				if Result(cCellGet(rawCell, cCellDataContentTag, unsafe.Pointer(&contentTag))) == ResultSuccess &&
					(contentTag == cCellContentBGColorPalette || contentTag == cCellContentBGColorRGB) {
					var cellBG ColorRGB
					if Result(cRenderStateRowCellsGet(t.rowCells, cRenderCellsDataBGColor, unsafe.Pointer(&cellBG))) == ResultSuccess {
						bg = cellBG
						hasBG = true
					}
				}
			}

			selected := hasSel && colIdx >= rowSel.StartX && colIdx <= rowSel.EndX

			row.Cells = append(row.Cells, Cell{
				Text:     text,
				Rune:     firstRune,
				Wide:     wide,
				Style:    style,
				FG:       fg,
				BG:       bg,
				HasFG:    hasFG,
				HasBG:    hasBG,
				Selected: selected,
			})
			colIdx++
		}

		frame.Lines = append(frame.Lines, row)
	}

	if err := Result(cRenderStateClean(t.renderState)).err(); err != nil {
		return nil, err
	}
	return frame, nil
}

func (t *Terminal) viewportCoordLocked(x, y float64, cellW, cellH uint32) (col uint16, row uint32, ok bool) {
	if t.cols == 0 || t.rows == 0 || cellW == 0 || cellH == 0 {
		return 0, 0, false
	}
	cx := int(x) / int(cellW)
	if x < 0 {
		cx = 0
	}
	if cx >= int(t.cols) {
		cx = int(t.cols) - 1
	}
	cy := int(y) / int(cellH)
	if y < 0 {
		cy = 0
	}
	if cy >= int(t.rows) {
		cy = int(t.rows) - 1
	}
	return uint16(cx), uint32(cy), true
}

// SelectionPress handles a pointer press for text selection (supporting single/double/triple click).
func (t *Terminal) SelectionPress(x, y float64, cellW, cellH uint32, timeNS uint64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	col, row, ok := t.viewportCoordLocked(x, y, cellW, cellH)
	if !ok {
		return nil
	}
	var ref cGridRef
	if err := callGridRef(t.term, cPointTagViewport, col, row, &ref).err(); err != nil {
		return err
	}
	if err := Result(cSelGestureEventSet(t.pressEvent, cSelGestureOptRef, unsafe.Pointer(&ref))).err(); err != nil {
		return err
	}
	pos := cSurfacePosition{X: x, Y: y}
	if err := Result(cSelGestureEventSet(t.pressEvent, cSelGestureOptPosition, unsafe.Pointer(&pos))).err(); err != nil {
		return err
	}
	if timeNS > 0 {
		if err := Result(cSelGestureEventSet(t.pressEvent, cSelGestureOptTimeNS, unsafe.Pointer(&timeNS))).err(); err != nil {
			return err
		}
	} else {
		if err := Result(cSelGestureEventSet(t.pressEvent, cSelGestureOptTimeNS, nil)).err(); err != nil {
			return err
		}
	}

	var sel cSelection
	res := Result(cSelGestureEvent(t.gesture, t.term, t.pressEvent, unsafe.Pointer(&sel)))
	switch res {
	case ResultSuccess:
		return Result(cTerminalSetPtr(t.term, cTermOptSelection, unsafe.Pointer(&sel))).err()
	case ResultNoValue:
		return Result(cTerminalSetPtr(t.term, cTermOptSelection, nil)).err()
	default:
		return res
	}
}

// SelectionDrag handles pointer drag updates for text selection.
func (t *Terminal) SelectionDrag(x, y float64, cellW, cellH uint32, rectangle bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	col, row, ok := t.viewportCoordLocked(x, y, cellW, cellH)
	if !ok {
		return nil
	}
	var ref cGridRef
	if err := callGridRef(t.term, cPointTagViewport, col, row, &ref).err(); err != nil {
		return err
	}
	if err := Result(cSelGestureEventSet(t.dragEvent, cSelGestureOptRef, unsafe.Pointer(&ref))).err(); err != nil {
		return err
	}
	pos := cSurfacePosition{X: x, Y: y}
	if err := Result(cSelGestureEventSet(t.dragEvent, cSelGestureOptPosition, unsafe.Pointer(&pos))).err(); err != nil {
		return err
	}
	if err := Result(cSelGestureEventSet(t.dragEvent, cSelGestureOptRectangle, unsafe.Pointer(&rectangle))).err(); err != nil {
		return err
	}
	geom := cSelectionGestureGeometry{
		Columns:      uint32(t.cols),
		CellWidth:    cellW,
		PaddingLeft:  0,
		ScreenHeight: uint32(t.rows) * cellH,
	}
	if err := Result(cSelGestureEventSet(t.dragEvent, cSelGestureOptGeometry, unsafe.Pointer(&geom))).err(); err != nil {
		return err
	}

	var sel cSelection
	res := Result(cSelGestureEvent(t.gesture, t.term, t.dragEvent, unsafe.Pointer(&sel)))
	switch res {
	case ResultSuccess:
		return Result(cTerminalSetPtr(t.term, cTermOptSelection, unsafe.Pointer(&sel))).err()
	case ResultNoValue:
		return nil
	default:
		return res
	}
}

// SelectionRelease handles pointer release for text selection.
func (t *Terminal) SelectionRelease(x, y float64, cellW, cellH uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	col, row, ok := t.viewportCoordLocked(x, y, cellW, cellH)
	if ok {
		var ref cGridRef
		if callGridRef(t.term, cPointTagViewport, col, row, &ref) == ResultSuccess {
			_ = Result(cSelGestureEventSet(t.releaseEvent, cSelGestureOptRef, unsafe.Pointer(&ref))).err()
		} else {
			_ = Result(cSelGestureEventSet(t.releaseEvent, cSelGestureOptRef, nil)).err()
		}
	} else {
		_ = Result(cSelGestureEventSet(t.releaseEvent, cSelGestureOptRef, nil)).err()
	}

	res := Result(cSelGestureEvent(t.gesture, t.term, t.releaseEvent, nil))
	if res == ResultNoValue || res == ResultSuccess {
		return nil
	}
	return res
}

// ClearSelection clears any active selection and resets gesture state.
func (t *Terminal) ClearSelection() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	cSelGestureReset(t.gesture, t.term)
	return Result(cTerminalSetPtr(t.term, cTermOptSelection, nil)).err()
}

// SelectAll selects all selectable content in the terminal.
func (t *Terminal) SelectAll() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	var sel cSelection
	res := Result(cTerminalSelectAll(t.term, unsafe.Pointer(&sel)))
	if res == ResultNoValue {
		return nil
	}
	if err := res.err(); err != nil {
		return err
	}
	return Result(cTerminalSetPtr(t.term, cTermOptSelection, unsafe.Pointer(&sel))).err()
}

// SelectedText returns the currently selected text as plain unwrapped/trimmed text.
func (t *Terminal) SelectedText() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ""
	}
	var sel cSelection
	if Result(cTerminalGet(t.term, cTermDataSelection, unsafe.Pointer(&sel))) != ResultSuccess {
		return ""
	}

	var fmter uintptr
	if Result(cFormatterTerminalNew(0, &fmter, t.term)) != ResultSuccess {
		return ""
	}
	defer cFormatterFree(fmter)

	emit := cFormatterFormatPlain
	unwrap := true
	trim := true
	if Result(cFormatterSet(fmter, cFormatterOptEmit, unsafe.Pointer(&emit))) != ResultSuccess {
		return ""
	}
	if Result(cFormatterSet(fmter, cFormatterOptUnwrap, unsafe.Pointer(&unwrap))) != ResultSuccess {
		return ""
	}
	if Result(cFormatterSet(fmter, cFormatterOptTrim, unsafe.Pointer(&trim))) != ResultSuccess {
		return ""
	}
	if Result(cFormatterSet(fmter, cFormatterOptSelection, unsafe.Pointer(&sel))) != ResultSuccess {
		return ""
	}

	var outPtr, outLen uintptr
	if Result(cFormatterFormatAlloc(fmter, 0, &outPtr, &outLen)) != ResultSuccess {
		return ""
	}
	defer cFree(0, outPtr, outLen)
	return string(ptrToSlice(outPtr, outLen))
}

func (t *Terminal) takeEffectsLocked() (pty [][]byte, titles []string, bells int) {
	pty = t.pendingPTY
	t.pendingPTY = nil
	titles = t.pendingTitles
	t.pendingTitles = nil
	bells = t.pendingBells
	t.pendingBells = 0
	return pty, titles, bells
}

func (t *Terminal) dispatchEffects(pty [][]byte, titles []string, bells int) {
	if t.onWritePTY != nil {
		for _, b := range pty {
			t.onWritePTY(b)
		}
	}
	if t.onTitleChanged != nil {
		for _, title := range titles {
			t.onTitleChanged(title)
		}
	}
	if t.onBell != nil {
		for range bells {
			t.onBell()
		}
	}
}

func handleWritePtyCallback(term, userdata, data, length uintptr) {
	v, ok := termRegistry.Load(userdata)
	if !ok {
		return
	}
	t := v.(*Terminal)
	src := ptrToSlice(data, length)
	if len(src) == 0 {
		return
	}
	cp := make([]byte, len(src))
	copy(cp, src)
	t.pendingPTY = append(t.pendingPTY, cp)
}

func handleTitleChangedCallback(term, userdata uintptr) {
	v, ok := termRegistry.Load(userdata)
	if !ok {
		return
	}
	t := v.(*Terminal)
	var cs cString
	if Result(cTerminalGet(term, cTermDataTitle, unsafe.Pointer(&cs))) == ResultSuccess {
		t.pendingTitles = append(t.pendingTitles, string(ptrToSlice(cs.Ptr, cs.Len)))
	}
}

func handleBellCallback(term, userdata uintptr) {
	v, ok := termRegistry.Load(userdata)
	if !ok {
		return
	}
	t := v.(*Terminal)
	t.pendingBells++
}

func ptrToSlice(ptr uintptr, length uintptr) []byte {
	if ptr == 0 || length == 0 {
		return nil
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&ptr))
	return unsafe.Slice((*byte)(p), int(length))
}
