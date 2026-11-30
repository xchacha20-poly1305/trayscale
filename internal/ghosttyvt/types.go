package ghosttyvt

import "fmt"

// Result represents a libghostty-vt result code.
type Result int32

const (
	ResultSuccess       Result = 0
	ResultOutOfMemory   Result = -1
	ResultInvalidValue  Result = -2
	ResultOutOfSpace    Result = -3
	ResultNoValue       Result = -4
	ResultIOError       Result = -5
	ResultLimitExceeded Result = -6
	ResultRejected      Result = -7
	ResultUnsupported   Result = -8
)

func (r Result) Error() string {
	switch r {
	case ResultSuccess:
		return "ghostty-vt: success"
	case ResultOutOfMemory:
		return "ghostty-vt: out of memory"
	case ResultInvalidValue:
		return "ghostty-vt: invalid value"
	case ResultOutOfSpace:
		return "ghostty-vt: out of space"
	case ResultNoValue:
		return "ghostty-vt: no value"
	case ResultIOError:
		return "ghostty-vt: i/o error"
	case ResultLimitExceeded:
		return "ghostty-vt: limit exceeded"
	case ResultRejected:
		return "ghostty-vt: rejected"
	case ResultUnsupported:
		return "ghostty-vt: unsupported"
	default:
		return fmt.Sprintf("ghostty-vt: error (%d)", int32(r))
	}
}

func (r Result) err() error {
	if r == ResultSuccess {
		return nil
	}
	return r
}

// ColorRGB represents an 8-bit RGB color (matches GhosttyColorRgb).
type ColorRGB struct {
	R uint8
	G uint8
	B uint8
}

// StyleColorTag identifies the kind of color stored in StyleColor.
type StyleColorTag uint8

const (
	StyleColorNone    StyleColorTag = 0
	StyleColorPalette StyleColorTag = 1
	StyleColorRGB     StyleColorTag = 2
)

// StyleColor represents a cell style color (matches GhosttyStyleColor, 4 bytes).
type StyleColor struct {
	Tag   StyleColorTag
	Value [3]byte
}

// PaletteIndex returns the palette index when Tag == StyleColorPalette.
func (c StyleColor) PaletteIndex() uint8 {
	return c.Value[0]
}

// RGB returns the direct RGB color when Tag == StyleColorRGB.
func (c StyleColor) RGB() ColorRGB {
	return ColorRGB{R: c.Value[0], G: c.Value[1], B: c.Value[2]}
}

// Resolve resolves the StyleColor against a 256-color palette and default color.
func (c StyleColor) Resolve(def ColorRGB, palette *[256]ColorRGB) (ColorRGB, bool) {
	switch c.Tag {
	case StyleColorPalette:
		if palette != nil {
			return palette[c.Value[0]], true
		}
		return def, false
	case StyleColorRGB:
		return c.RGB(), true
	default:
		return def, false
	}
}

// StyleFlags holds cell text attributes and underline style (matches GhosttyStyleFlags).
type StyleFlags uint16

const (
	StyleFlagBold          StyleFlags = 1 << 0
	StyleFlagItalic        StyleFlags = 1 << 1
	StyleFlagFaint         StyleFlags = 1 << 2
	StyleFlagBlink         StyleFlags = 1 << 3
	StyleFlagInverse       StyleFlags = 1 << 4
	StyleFlagInvisible     StyleFlags = 1 << 5
	StyleFlagStrikethrough StyleFlags = 1 << 6
	StyleFlagOverline      StyleFlags = 1 << 7

	styleUnderlineShift            = 8
	styleUnderlineMask  StyleFlags = 0x7 << styleUnderlineShift
)

// UnderlineStyle represents SGR underline styles (matches GhosttySgrUnderline).
type UnderlineStyle uint8

const (
	UnderlineNone   UnderlineStyle = 0
	UnderlineSingle UnderlineStyle = 1
	UnderlineDouble UnderlineStyle = 2
	UnderlineCurly  UnderlineStyle = 3
	UnderlineDotted UnderlineStyle = 4
	UnderlineDashed UnderlineStyle = 5
)

// Style represents a terminal cell's visual style (matches GhosttyStyle, 16 bytes fixed ABI).
type Style struct {
	FG        StyleColor
	BG        StyleColor
	Underline StyleColor
	Flags     StyleFlags
	Reserved  uint16
}

// UnderlineStyle extracts the underline style from Style.Flags.
func (s Style) UnderlineStyle() UnderlineStyle {
	return UnderlineStyle((s.Flags & styleUnderlineMask) >> styleUnderlineShift)
}

// CursorStyle represents the visual shape of the cursor (matches GhosttyCursorStyle).
type CursorStyle int32

const (
	CursorBar         CursorStyle = 0
	CursorBlock       CursorStyle = 1
	CursorUnderline   CursorStyle = 2
	CursorBlockHollow CursorStyle = 3
)

// CellWidth describes the width behavior of a cell (matches GhosttyCellWide).
type CellWidth int32

const (
	CellNarrow     CellWidth = 0
	CellWide       CellWidth = 1
	CellSpacerTail CellWidth = 2
	CellSpacerHead CellWidth = 3
)

// RenderDirty describes the dirty state of a render snapshot (matches GhosttyRenderStateDirty).
type RenderDirty int32

const (
	RenderDirtyFalse   RenderDirty = 0
	RenderDirtyPartial RenderDirty = 1
	RenderDirtyFull    RenderDirty = 2
)

// KeyAction represents a keyboard input event action (matches GhosttyKeyAction).
type KeyAction int32

const (
	KeyRelease KeyAction = 0
	KeyPress   KeyAction = 1
	KeyRepeat  KeyAction = 2
)

// Mods is a keyboard/mouse modifier bitmask (matches GhosttyMods).
type Mods uint16

const (
	ModShift     Mods = 1 << 0
	ModCtrl      Mods = 1 << 1
	ModAlt       Mods = 1 << 2
	ModSuper     Mods = 1 << 3
	ModCapsLock  Mods = 1 << 4
	ModNumLock   Mods = 1 << 5
	ModShiftSide Mods = 1 << 6
	ModCtrlSide  Mods = 1 << 7
	ModAltSide   Mods = 1 << 8
	ModSuperSide Mods = 1 << 9
)

// Key represents physical W3C key codes (matches GhosttyKey).
type Key int32

const (
	KeyUnidentified Key = 0

	// Writing System Keys
	KeyBackquote     Key = 1
	KeyBackslash     Key = 2
	KeyBracketLeft   Key = 3
	KeyBracketRight  Key = 4
	KeyComma         Key = 5
	KeyDigit0        Key = 6
	KeyDigit1        Key = 7
	KeyDigit2        Key = 8
	KeyDigit3        Key = 9
	KeyDigit4        Key = 10
	KeyDigit5        Key = 11
	KeyDigit6        Key = 12
	KeyDigit7        Key = 13
	KeyDigit8        Key = 14
	KeyDigit9        Key = 15
	KeyEqual         Key = 16
	KeyIntlBackslash Key = 17
	KeyIntlRo        Key = 18
	KeyIntlYen       Key = 19
	KeyA             Key = 20
	KeyB             Key = 21
	KeyC             Key = 22
	KeyD             Key = 23
	KeyE             Key = 24
	KeyF             Key = 25
	KeyG             Key = 26
	KeyH             Key = 27
	KeyI             Key = 28
	KeyJ             Key = 29
	KeyK             Key = 30
	KeyL             Key = 31
	KeyM             Key = 32
	KeyN             Key = 33
	KeyO             Key = 34
	KeyP             Key = 35
	KeyQ             Key = 36
	KeyR             Key = 37
	KeyS             Key = 38
	KeyT             Key = 39
	KeyU             Key = 40
	KeyV             Key = 41
	KeyW             Key = 42
	KeyX             Key = 43
	KeyY             Key = 44
	KeyZ             Key = 45
	KeyMinus         Key = 46
	KeyPeriod        Key = 47
	KeyQuote         Key = 48
	KeySemicolon     Key = 49
	KeySlash         Key = 50

	// Functional Keys
	KeyAltLeft      Key = 51
	KeyAltRight     Key = 52
	KeyBackspace    Key = 53
	KeyCapsLock     Key = 54
	KeyContextMenu  Key = 55
	KeyControlLeft  Key = 56
	KeyControlRight Key = 57
	KeyEnter        Key = 58
	KeyMetaLeft     Key = 59
	KeyMetaRight    Key = 60
	KeyShiftLeft    Key = 61
	KeyShiftRight   Key = 62
	KeySpace        Key = 63
	KeyTab          Key = 64
	KeyConvert      Key = 65
	KeyKanaMode     Key = 66
	KeyNonConvert   Key = 67

	// Control Pad Section
	KeyDelete   Key = 68
	KeyEnd      Key = 69
	KeyHelp     Key = 70
	KeyHome     Key = 71
	KeyInsert   Key = 72
	KeyPageDown Key = 73
	KeyPageUp   Key = 74

	// Arrow Pad Section
	KeyArrowDown  Key = 75
	KeyArrowLeft  Key = 76
	KeyArrowRight Key = 77
	KeyArrowUp    Key = 78

	// Numpad Section
	KeyNumLock              Key = 79
	KeyNumpad0              Key = 80
	KeyNumpad1              Key = 81
	KeyNumpad2              Key = 82
	KeyNumpad3              Key = 83
	KeyNumpad4              Key = 84
	KeyNumpad5              Key = 85
	KeyNumpad6              Key = 86
	KeyNumpad7              Key = 87
	KeyNumpad8              Key = 88
	KeyNumpad9              Key = 89
	KeyNumpadAdd            Key = 90
	KeyNumpadBackspace      Key = 91
	KeyNumpadClear          Key = 92
	KeyNumpadClearEntry     Key = 93
	KeyNumpadComma          Key = 94
	KeyNumpadDecimal        Key = 95
	KeyNumpadDivide         Key = 96
	KeyNumpadEnter          Key = 97
	KeyNumpadEqual          Key = 98
	KeyNumpadMemoryAdd      Key = 99
	KeyNumpadMemoryClear    Key = 100
	KeyNumpadMemoryRecall   Key = 101
	KeyNumpadMemoryStore    Key = 102
	KeyNumpadMemorySubtract Key = 103
	KeyNumpadMultiply       Key = 104
	KeyNumpadParenLeft      Key = 105
	KeyNumpadParenRight     Key = 106
	KeyNumpadSubtract       Key = 107
	KeyNumpadSeparator      Key = 108
	KeyNumpadUp             Key = 109
	KeyNumpadDown           Key = 110
	KeyNumpadRight          Key = 111
	KeyNumpadLeft           Key = 112
	KeyNumpadBegin          Key = 113
	KeyNumpadHome           Key = 114
	KeyNumpadEnd            Key = 115
	KeyNumpadInsert         Key = 116
	KeyNumpadDelete         Key = 117
	KeyNumpadPageUp         Key = 118
	KeyNumpadPageDown       Key = 119

	// Function Section
	KeyEscape      Key = 120
	KeyF1          Key = 121
	KeyF2          Key = 122
	KeyF3          Key = 123
	KeyF4          Key = 124
	KeyF5          Key = 125
	KeyF6          Key = 126
	KeyF7          Key = 127
	KeyF8          Key = 128
	KeyF9          Key = 129
	KeyF10         Key = 130
	KeyF11         Key = 131
	KeyF12         Key = 132
	KeyF13         Key = 133
	KeyF14         Key = 134
	KeyF15         Key = 135
	KeyF16         Key = 136
	KeyF17         Key = 137
	KeyF18         Key = 138
	KeyF19         Key = 139
	KeyF20         Key = 140
	KeyF21         Key = 141
	KeyF22         Key = 142
	KeyF23         Key = 143
	KeyF24         Key = 144
	KeyF25         Key = 145
	KeyFn          Key = 146
	KeyFnLock      Key = 147
	KeyPrintScreen Key = 148
	KeyScrollLock  Key = 149
	KeyPause       Key = 150

	// Media Keys
	KeyBrowserBack        Key = 151
	KeyBrowserFavorites   Key = 152
	KeyBrowserForward     Key = 153
	KeyBrowserHome        Key = 154
	KeyBrowserRefresh     Key = 155
	KeyBrowserSearch      Key = 156
	KeyBrowserStop        Key = 157
	KeyEject              Key = 158
	KeyLaunchApp1         Key = 159
	KeyLaunchApp2         Key = 160
	KeyLaunchMail         Key = 161
	KeyMediaPlayPause     Key = 162
	KeyMediaSelect        Key = 163
	KeyMediaStop          Key = 164
	KeyMediaTrackNext     Key = 165
	KeyMediaTrackPrevious Key = 166
	KeyPower              Key = 167
	KeySleep              Key = 168
	KeyAudioVolumeDown    Key = 169
	KeyAudioVolumeMute    Key = 170
	KeyAudioVolumeUp      Key = 171
	KeyWakeUp             Key = 172

	// Legacy, Non-standard, and Special Keys
	KeyCopy  Key = 173
	KeyCut   Key = 174
	KeyPaste Key = 175
)

// MouseAction represents a mouse event action (matches GhosttyMouseAction).
type MouseAction int32

const (
	MousePress   MouseAction = 0
	MouseRelease MouseAction = 1
	MouseMotion  MouseAction = 2
)

// MouseButton identifies a mouse button (matches GhosttyMouseButton).
type MouseButton int32

const (
	MouseButtonUnknown MouseButton = 0
	MouseButtonLeft    MouseButton = 1
	MouseButtonRight   MouseButton = 2
	MouseButtonMiddle  MouseButton = 3
	MouseButtonFour    MouseButton = 4
	MouseButtonFive    MouseButton = 5
	MouseButtonSix     MouseButton = 6
	MouseButtonSeven   MouseButton = 7
	MouseButtonEight   MouseButton = 8
	MouseButtonNine    MouseButton = 9
	MouseButtonTen     MouseButton = 10
	MouseButtonEleven  MouseButton = 11
)

// C enum constants (internal).
const (
	cFocusGained = int32(0)
	cFocusLost   = int32(1)

	cTermOptUserdata           = int32(1)
	cTermOptWritePty           = int32(2)
	cTermOptBell               = int32(3)
	cTermOptTitleChanged       = int32(6)
	cTermOptColorForeground    = int32(12)
	cTermOptColorBackground    = int32(13)
	cTermOptColorCursor        = int32(14)
	cTermOptColorPalette       = int32(15)
	cTermOptSelection          = int32(22)
	cTermOptDefaultCursorStyle = int32(23)
	cTermOptDefaultCursorBlink = int32(24)
	cTermOptScrollbackMaxBytes = int32(28)
	cTermOptScrollbackMaxLines = int32(29)
	cTermOptTerminfoName       = int32(38)

	cTermDataCols          = int32(1)
	cTermDataRows          = int32(2)
	cTermDataScrollbar     = int32(9)
	cTermDataMouseTracking = int32(11)
	cTermDataTitle         = int32(12)
	cTermDataPWD           = int32(13)
	cTermDataSelection     = int32(31)
	cTermDataMode          = int32(37)

	cModeFocusEvent     = uint16(1004)
	cModeBracketedPaste = uint16(2004)

	cScrollViewportTop    = int32(0)
	cScrollViewportBottom = int32(1)
	cScrollViewportDelta  = int32(2)
	cScrollViewportRow    = int32(3)

	cPointTagActive   = int32(0)
	cPointTagViewport = int32(1)

	cCellDataContentTag = int32(2)
	cCellDataWide       = int32(3)

	cCellContentCodepoint      = int32(0)
	cCellContentCodepointGraph = int32(1)
	cCellContentBGColorPalette = int32(2)
	cCellContentBGColorRGB     = int32(3)

	cRenderStateDataCols        = int32(1)
	cRenderStateDataRows        = int32(2)
	cRenderStateDataDirty       = int32(3)
	cRenderStateDataRowIterator = int32(4)
	cRenderStateDataCursor      = int32(18)
	cRenderStateDataColors      = int32(19)

	cRenderRowDataDirty     = int32(1)
	cRenderRowDataCells     = int32(3)
	cRenderRowDataSelection = int32(4)
	cRenderRowDataViewportY = int32(6)

	cRenderCellsDataRaw           = int32(1)
	cRenderCellsDataStyle         = int32(2)
	cRenderCellsDataBGColor       = int32(5)
	cRenderCellsDataFGColor       = int32(6)
	cRenderCellsDataHasStyling    = int32(8)
	cRenderCellsDataGraphemesUTF8 = int32(9)

	cMouseEncoderOptSize             = int32(3)
	cMouseEncoderOptAnyButtonPressed = int32(4)
	cMouseEncoderOptTrackLastCell    = int32(5)

	cSelGestureEventPress   = int32(0)
	cSelGestureEventRelease = int32(1)
	cSelGestureEventDrag    = int32(2)

	cSelGestureOptRef              = int32(1)
	cSelGestureOptPosition         = int32(2)
	cSelGestureOptRepeatDistance   = int32(3)
	cSelGestureOptTimeNS           = int32(4)
	cSelGestureOptRepeatIntervalNS = int32(5)
	cSelGestureOptRectangle        = int32(8)
	cSelGestureOptGeometry         = int32(9)

	cFormatterFormatPlain  = int32(0)
	cFormatterOptEmit      = int32(1)
	cFormatterOptUnwrap    = int32(2)
	cFormatterOptTrim      = int32(3)
	cFormatterOptSelection = int32(4)
)

// C ABI struct layouts (verified against /usr/include/ghostty/vt/*.h).

type cString struct {
	Ptr uintptr
	Len uintptr
}

type cBuffer struct {
	Ptr uintptr
	Cap uintptr
	Len uintptr
}

type cSurfacePosition struct {
	X float64
	Y float64
}

type cGridRef struct {
	Node uintptr
	X    uint16
	Y    uint16
}

type cSelection struct {
	Start     cGridRef
	End       cGridRef
	Rectangle bool
}

type cSelectionGestureGeometry struct {
	Columns      uint32
	CellWidth    uint32
	PaddingLeft  uint32
	ScreenHeight uint32
}

type cTerminalScrollbar struct {
	Total  uint64
	Offset uint64
	Len    uint64
}

type cTerminalModeConfig struct {
	Mode  uint16
	Value bool
}

type cMouseEncoderSize struct {
	Size          uintptr
	ScreenWidth   uint32
	ScreenHeight  uint32
	CellWidth     uint32
	CellHeight    uint32
	PaddingTop    uint32
	PaddingBottom uint32
	PaddingRight  uint32
	PaddingLeft   uint32
}

type cRenderStateRowSelection struct {
	Size   uintptr
	StartX uint16
	EndX   uint16
}

type cRenderStateCursor struct {
	Size             uintptr
	ViewportHasValue bool
	ViewportX        uint16
	ViewportY        uint16
	WideTail         bool
	Visible          bool
	Blinking         bool
	PasswordInput    bool
	VisualStyle      CursorStyle
}

type cRenderStateColors struct {
	Size           uintptr
	Background     ColorRGB
	Foreground     ColorRGB
	Cursor         ColorRGB
	CursorHasValue bool
	Palette        [256]ColorRGB
}
