//go:build amd64

package ghosttyvt

import (
	"math"
	"unsafe"

	"codeberg.org/puregotk/purego"
)

var (
	cTerminalScrollViewportRaw func(term uintptr, _, _, _, _, _ uintptr, w0, w1, w2 uint64) int32
	cTerminalGridRefRaw        func(term uintptr, outRef unsafe.Pointer, _, _, _, _ uintptr, w0, w1, w2 uint64) int32
	cMouseEventSetPositionRaw  func(ev uintptr, packed float64) int32
)

func registerABIArchFuncs(h uintptr) {
	purego.RegisterLibFunc(&cTerminalScrollViewportRaw, h, "ghostty_terminal_scroll_viewport")
	purego.RegisterLibFunc(&cTerminalGridRefRaw, h, "ghostty_terminal_grid_ref")
	purego.RegisterLibFunc(&cMouseEventSetPositionRaw, h, "ghostty_mouse_event_set_position")
}

func callScrollViewport(term uintptr, tag int32, val uint64) Result {
	return Result(cTerminalScrollViewportRaw(term, 0, 0, 0, 0, 0, uint64(uint32(tag)), val, 0))
}

func callGridRef(term uintptr, tag int32, x uint16, y uint32, out *cGridRef) Result {
	coord := uint64(x) | (uint64(y) << 32)
	return Result(cTerminalGridRefRaw(term, unsafe.Pointer(out), 0, 0, 0, 0, uint64(uint32(tag)), coord, 0))
}

func callMouseEventSetPosition(ev uintptr, x, y float32) Result {
	packed := uint64(math.Float32bits(x)) | (uint64(math.Float32bits(y)) << 32)
	return Result(cMouseEventSetPositionRaw(ev, math.Float64frombits(packed)))
}
