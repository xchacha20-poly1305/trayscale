package ghosttyvt

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"codeberg.org/puregotk/purego"
)

var (
	loadOnce  sync.Once
	libHandle uintptr
	loadErr   error
)

// C function pointers loaded via purego.RegisterLibFunc.
var (
	cVersion             func() string
	cTypeJSON            func() string
	cFree                func(allocator uintptr, ptr uintptr, length uintptr)
	cColorDefaultPalette func(out *[256]ColorRGB)

	// Terminal
	cTerminalNew        func(allocator uintptr, out *uintptr, cols uint16, rows uint16) int32
	cTerminalFree       func(term uintptr)
	cTerminalReset      func(term uintptr)
	cTerminalResize     func(term uintptr, cols uint16, rows uint16, cellW uint32, cellH uint32) int32
	cTerminalSetPtr     func(term uintptr, opt int32, val unsafe.Pointer) int32
	cTerminalSetUintptr func(term uintptr, opt int32, val uintptr) int32
	cTerminalGet        func(term uintptr, data int32, out unsafe.Pointer) int32
	cTerminalVtWrite    func(term uintptr, data unsafe.Pointer, length uintptr)

	// Render state
	cRenderStateNew              func(allocator uintptr, out *uintptr) int32
	cRenderStateFree             func(state uintptr)
	cRenderStateUpdate           func(state uintptr, term uintptr) int32
	cRenderStateClean            func(state uintptr) int32
	cRenderStateGet              func(state uintptr, data int32, out unsafe.Pointer) int32
	cRenderStateRowIterNew       func(allocator uintptr, out *uintptr) int32
	cRenderStateRowIterFree      func(iter uintptr)
	cRenderStateRowIterNext      func(iter uintptr) bool
	cRenderStateRowGet           func(iter uintptr, data int32, out unsafe.Pointer) int32
	cRenderStateRowCellsNew      func(allocator uintptr, out *uintptr) int32
	cRenderStateRowCellsFree     func(cells uintptr)
	cRenderStateRowCellsNext     func(cells uintptr) bool
	cRenderStateRowCellsGet      func(cells uintptr, data int32, out unsafe.Pointer) int32
	cRenderStateRowCellsGetMulti func(cells uintptr, count uintptr, keys unsafe.Pointer, values unsafe.Pointer, outWritten unsafe.Pointer) int32
	cCellGet                     func(cell uint64, data int32, out unsafe.Pointer) int32

	// Key encoder & event
	cKeyEncoderNew                 func(allocator uintptr, out *uintptr) int32
	cKeyEncoderFree                func(enc uintptr)
	cKeyEncoderSetFromTerminal     func(enc uintptr, term uintptr) int32
	cKeyEncoderEncode              func(enc uintptr, ev uintptr, buf unsafe.Pointer, bufLen uintptr, outWritten *uintptr) int32
	cKeyEventNew                   func(allocator uintptr, out *uintptr) int32
	cKeyEventFree                  func(ev uintptr)
	cKeyEventSetAction             func(ev uintptr, action int32) int32
	cKeyEventSetKey                func(ev uintptr, key int32) int32
	cKeyEventSetMods               func(ev uintptr, mods uint16) int32
	cKeyEventSetConsumedMods       func(ev uintptr, mods uint16) int32
	cKeyEventSetComposing          func(ev uintptr, composing bool) int32
	cKeyEventSetUTF8               func(ev uintptr, ptr unsafe.Pointer, length uintptr) int32
	cKeyEventSetUnshiftedCodepoint func(ev uintptr, cp uint32) int32

	// Mouse encoder & event
	cMouseEncoderNew             func(allocator uintptr, out *uintptr) int32
	cMouseEncoderFree            func(enc uintptr)
	cMouseEncoderSet             func(enc uintptr, opt int32, val unsafe.Pointer) int32
	cMouseEncoderSetFromTerminal func(enc uintptr, term uintptr) int32
	cMouseEncoderReset           func(enc uintptr) int32
	cMouseEncoderEncode          func(enc uintptr, ev uintptr, buf unsafe.Pointer, bufLen uintptr, outWritten *uintptr) int32
	cMouseEventNew               func(allocator uintptr, out *uintptr) int32
	cMouseEventFree              func(ev uintptr)
	cMouseEventSetAction         func(ev uintptr, action int32) int32
	cMouseEventSetButton         func(ev uintptr, button int32) int32
	cMouseEventClearButton       func(ev uintptr) int32
	cMouseEventSetMods           func(ev uintptr, mods uint16) int32

	// Focus & paste
	cFocusEncode func(event int32, buf unsafe.Pointer, bufLen uintptr, outWritten *uintptr) int32
	cPasteIsSafe func(data unsafe.Pointer, length uintptr) bool
	cPasteEncode func(data unsafe.Pointer, dataLen uintptr, bracketed bool, buf unsafe.Pointer, bufLen uintptr, outWritten *uintptr) int32

	// Selection & formatter
	cSelGestureNew        func(allocator uintptr, out *uintptr) int32
	cSelGestureFree       func(gesture uintptr, term uintptr)
	cSelGestureReset      func(gesture uintptr, term uintptr)
	cSelGestureEvent      func(gesture uintptr, term uintptr, ev uintptr, outSel unsafe.Pointer) int32
	cSelGestureEventNew   func(allocator uintptr, out *uintptr, typ int32) int32
	cSelGestureEventFree  func(ev uintptr)
	cSelGestureEventSet   func(ev uintptr, opt int32, val unsafe.Pointer) int32
	cTerminalSelectAll    func(term uintptr, outSel unsafe.Pointer) int32
	cFormatterTerminalNew func(allocator uintptr, out *uintptr, term uintptr) int32
	cFormatterSet         func(fmt uintptr, opt int32, val unsafe.Pointer) int32
	cFormatterFormatAlloc func(fmt uintptr, allocator uintptr, outPtr *uintptr, outLen *uintptr) int32
	cFormatterFree        func(fmt uintptr)
)

// Global purego callbacks shared across all Terminal instances.
var (
	cbWritePty     uintptr
	cbTitleChanged uintptr
	cbBell         uintptr
)

func initLibrary() {
	loadOnce.Do(func() {
		var h uintptr
		var err1, err2 error
		h, err1 = purego.Dlopen("libghostty-vt.so.1", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err1 != nil {
			h, err2 = purego.Dlopen("libghostty-vt.so", purego.RTLD_NOW|purego.RTLD_LOCAL)
			if err2 != nil {
				loadErr = fmt.Errorf("failed to load libghostty-vt: %w", errors.Join(err1, err2))
				return
			}
		}

		defer func() {
			if r := recover(); r != nil {
				loadErr = fmt.Errorf("failed to bind libghostty-vt symbols: %v", r)
				libHandle = 0
			}
		}()

		purego.RegisterLibFunc(&cVersion, h, "ghostty_version")
		purego.RegisterLibFunc(&cTypeJSON, h, "ghostty_type_json")
		purego.RegisterLibFunc(&cFree, h, "ghostty_free")
		purego.RegisterLibFunc(&cColorDefaultPalette, h, "ghostty_color_palette_default")

		purego.RegisterLibFunc(&cTerminalNew, h, "ghostty_terminal_new")
		purego.RegisterLibFunc(&cTerminalFree, h, "ghostty_terminal_free")
		purego.RegisterLibFunc(&cTerminalReset, h, "ghostty_terminal_reset")
		purego.RegisterLibFunc(&cTerminalResize, h, "ghostty_terminal_resize")
		purego.RegisterLibFunc(&cTerminalSetPtr, h, "ghostty_terminal_set")
		purego.RegisterLibFunc(&cTerminalSetUintptr, h, "ghostty_terminal_set")
		purego.RegisterLibFunc(&cTerminalGet, h, "ghostty_terminal_get")
		purego.RegisterLibFunc(&cTerminalVtWrite, h, "ghostty_terminal_vt_write")

		purego.RegisterLibFunc(&cRenderStateNew, h, "ghostty_render_state_new")
		purego.RegisterLibFunc(&cRenderStateFree, h, "ghostty_render_state_free")
		purego.RegisterLibFunc(&cRenderStateUpdate, h, "ghostty_render_state_update")
		purego.RegisterLibFunc(&cRenderStateClean, h, "ghostty_render_state_clean")
		purego.RegisterLibFunc(&cRenderStateGet, h, "ghostty_render_state_get")
		purego.RegisterLibFunc(&cRenderStateRowIterNew, h, "ghostty_render_state_row_iterator_new")
		purego.RegisterLibFunc(&cRenderStateRowIterFree, h, "ghostty_render_state_row_iterator_free")
		purego.RegisterLibFunc(&cRenderStateRowIterNext, h, "ghostty_render_state_row_iterator_next")
		purego.RegisterLibFunc(&cRenderStateRowGet, h, "ghostty_render_state_row_get")
		purego.RegisterLibFunc(&cRenderStateRowCellsNew, h, "ghostty_render_state_row_cells_new")
		purego.RegisterLibFunc(&cRenderStateRowCellsFree, h, "ghostty_render_state_row_cells_free")
		purego.RegisterLibFunc(&cRenderStateRowCellsNext, h, "ghostty_render_state_row_cells_next")
		purego.RegisterLibFunc(&cRenderStateRowCellsGet, h, "ghostty_render_state_row_cells_get")
		purego.RegisterLibFunc(&cRenderStateRowCellsGetMulti, h, "ghostty_render_state_row_cells_get_multi")
		purego.RegisterLibFunc(&cCellGet, h, "ghostty_cell_get")

		purego.RegisterLibFunc(&cKeyEncoderNew, h, "ghostty_key_encoder_new")
		purego.RegisterLibFunc(&cKeyEncoderFree, h, "ghostty_key_encoder_free")
		purego.RegisterLibFunc(&cKeyEncoderSetFromTerminal, h, "ghostty_key_encoder_set_from_terminal")
		purego.RegisterLibFunc(&cKeyEncoderEncode, h, "ghostty_key_encoder_encode")
		purego.RegisterLibFunc(&cKeyEventNew, h, "ghostty_key_event_new")
		purego.RegisterLibFunc(&cKeyEventFree, h, "ghostty_key_event_free")
		purego.RegisterLibFunc(&cKeyEventSetAction, h, "ghostty_key_event_set_action")
		purego.RegisterLibFunc(&cKeyEventSetKey, h, "ghostty_key_event_set_key")
		purego.RegisterLibFunc(&cKeyEventSetMods, h, "ghostty_key_event_set_mods")
		purego.RegisterLibFunc(&cKeyEventSetConsumedMods, h, "ghostty_key_event_set_consumed_mods")
		purego.RegisterLibFunc(&cKeyEventSetComposing, h, "ghostty_key_event_set_composing")
		purego.RegisterLibFunc(&cKeyEventSetUTF8, h, "ghostty_key_event_set_utf8")
		purego.RegisterLibFunc(&cKeyEventSetUnshiftedCodepoint, h, "ghostty_key_event_set_unshifted_codepoint")

		purego.RegisterLibFunc(&cMouseEncoderNew, h, "ghostty_mouse_encoder_new")
		purego.RegisterLibFunc(&cMouseEncoderFree, h, "ghostty_mouse_encoder_free")
		purego.RegisterLibFunc(&cMouseEncoderSet, h, "ghostty_mouse_encoder_set")
		purego.RegisterLibFunc(&cMouseEncoderSetFromTerminal, h, "ghostty_mouse_encoder_set_from_terminal")
		purego.RegisterLibFunc(&cMouseEncoderReset, h, "ghostty_mouse_encoder_reset")
		purego.RegisterLibFunc(&cMouseEncoderEncode, h, "ghostty_mouse_encoder_encode")
		purego.RegisterLibFunc(&cMouseEventNew, h, "ghostty_mouse_event_new")
		purego.RegisterLibFunc(&cMouseEventFree, h, "ghostty_mouse_event_free")
		purego.RegisterLibFunc(&cMouseEventSetAction, h, "ghostty_mouse_event_set_action")
		purego.RegisterLibFunc(&cMouseEventSetButton, h, "ghostty_mouse_event_set_button")
		purego.RegisterLibFunc(&cMouseEventClearButton, h, "ghostty_mouse_event_clear_button")
		purego.RegisterLibFunc(&cMouseEventSetMods, h, "ghostty_mouse_event_set_mods")

		purego.RegisterLibFunc(&cFocusEncode, h, "ghostty_focus_encode")
		purego.RegisterLibFunc(&cPasteIsSafe, h, "ghostty_paste_is_safe")
		purego.RegisterLibFunc(&cPasteEncode, h, "ghostty_paste_encode")

		purego.RegisterLibFunc(&cSelGestureNew, h, "ghostty_selection_gesture_new")
		purego.RegisterLibFunc(&cSelGestureFree, h, "ghostty_selection_gesture_free")
		purego.RegisterLibFunc(&cSelGestureReset, h, "ghostty_selection_gesture_reset")
		purego.RegisterLibFunc(&cSelGestureEvent, h, "ghostty_selection_gesture_event")
		purego.RegisterLibFunc(&cSelGestureEventNew, h, "ghostty_selection_gesture_event_new")
		purego.RegisterLibFunc(&cSelGestureEventFree, h, "ghostty_selection_gesture_event_free")
		purego.RegisterLibFunc(&cSelGestureEventSet, h, "ghostty_selection_gesture_event_set")
		purego.RegisterLibFunc(&cTerminalSelectAll, h, "ghostty_terminal_select_all")
		purego.RegisterLibFunc(&cFormatterTerminalNew, h, "ghostty_formatter_terminal_new")
		purego.RegisterLibFunc(&cFormatterSet, h, "ghostty_formatter_set")
		purego.RegisterLibFunc(&cFormatterFormatAlloc, h, "ghostty_formatter_format_alloc")
		purego.RegisterLibFunc(&cFormatterFree, h, "ghostty_formatter_free")

		registerABIArchFuncs(h)

		cbWritePty = purego.NewCallback(handleWritePtyCallback)
		cbTitleChanged = purego.NewCallback(handleTitleChangedCallback)
		cbBell = purego.NewCallback(handleBellCallback)

		libHandle = h
	})
}

// Available reports whether libghostty-vt was loaded and is usable.
func Available() bool {
	initLibrary()
	return libHandle != 0 && loadErr == nil
}

// LoadError returns the error encountered while loading libghostty-vt, if any.
func LoadError() error {
	initLibrary()
	return loadErr
}

// Version returns the loaded libghostty-vt version string, or "" if unavailable.
func Version() string {
	if !Available() {
		return ""
	}
	return cVersion()
}

// DefaultPalette returns Ghostty's built-in default 256-color palette.
func DefaultPalette() ([256]ColorRGB, error) {
	var pal [256]ColorRGB
	if !Available() {
		return pal, loadErr
	}
	cColorDefaultPalette(&pal)
	return pal, nil
}
