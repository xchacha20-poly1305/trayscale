//go:build arm64

package ghosttyvt

import (
	"unsafe"

	"codeberg.org/puregotk/purego"
)

type cScrollViewportArg struct {
	Tag int32
	_   uint32
	Val [2]uint64
}

type cPointArg struct {
	Tag int32
	_   uint32
	Val [2]uint64
}

var (
	cTerminalScrollViewportRaw func(term uintptr, behavior unsafe.Pointer) int32
	cTerminalGridRefRaw        func(term uintptr, point unsafe.Pointer, outRef unsafe.Pointer) int32
	cMouseEventSetPositionRaw  func(ev uintptr, x, y float32) int32
)

func registerABIArchFuncs(h uintptr) {
	purego.RegisterLibFunc(&cTerminalScrollViewportRaw, h, "ghostty_terminal_scroll_viewport")
	purego.RegisterLibFunc(&cTerminalGridRefRaw, h, "ghostty_terminal_grid_ref")
	purego.RegisterLibFunc(&cMouseEventSetPositionRaw, h, "ghostty_mouse_event_set_position")
}

func callScrollViewport(term uintptr, tag int32, val uint64) Result {
	arg := cScrollViewportArg{Tag: tag, Val: [2]uint64{val, 0}}
	return Result(cTerminalScrollViewportRaw(term, unsafe.Pointer(&arg)))
}

func callGridRef(term uintptr, tag int32, x uint16, y uint32, out *cGridRef) Result {
	coord := uint64(x) | (uint64(y) << 32)
	arg := cPointArg{Tag: tag, Val: [2]uint64{coord, 0}}
	return Result(cTerminalGridRefRaw(term, unsafe.Pointer(&arg), unsafe.Pointer(out)))
}

func callMouseEventSetPosition(ev uintptr, x, y float32) Result {
	return Result(cMouseEventSetPositionRaw(ev, x, y))
}
