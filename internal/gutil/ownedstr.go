package gutil

import (
	"codeberg.org/puregotk/purego"
	"codeberg.org/puregotk/puregotk/pkg/core"
	"codeberg.org/puregotk/puregotk/v4/gdk"
	"codeberg.org/puregotk/puregotk/v4/gio"
	"codeberg.org/puregotk/puregotk/v4/glib"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"codeberg.org/puregotk/puregotk/v4/pango"
)

// puregotk binds functions that return transfer-full strings as
// returning a Go string, which copies the C string and never frees
// it. These bindings return the raw pointer instead so that it can be
// copied and then freed with [glib.Free]. This file can be removed
// once puregotk frees them itself:
// https://codeberg.org/puregotk/puregotk/issues/61
var (
	xSettingsGetString              func(uintptr, string) uintptr
	xFileGetPath                    func(uintptr) uintptr
	xFileGetBasename                func(uintptr) uintptr
	xApplicationAddMainOption       func(uintptr, string, byte, glib.OptionFlags, glib.OptionArg, string, uintptr)
	xIMContextGetPreeditStr         func(uintptr, *uintptr, *uintptr, *int32)
	xEventControllerGetCurrentEvent func(uintptr) uintptr
)

func init() {
	var libs []uintptr
	for _, path := range core.GetPaths("GIO") {
		lib, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			panic(err)
		}
		libs = append(libs, lib)
	}

	core.PuregoSafeRegister(&xSettingsGetString, libs, "g_settings_get_string")
	core.PuregoSafeRegister(&xFileGetPath, libs, "g_file_get_path")
	core.PuregoSafeRegister(&xFileGetBasename, libs, "g_file_get_basename")
	core.PuregoSafeRegister(&xApplicationAddMainOption, libs, "g_application_add_main_option")

	var gtkLibs []uintptr
	for _, path := range core.GetPaths("GTK") {
		lib, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			panic(err)
		}
		gtkLibs = append(gtkLibs, lib)
	}
	core.PuregoSafeRegister(&xIMContextGetPreeditStr, gtkLibs, "gtk_im_context_get_preedit_string")
	core.PuregoSafeRegister(&xEventControllerGetCurrentEvent, gtkLibs, "gtk_event_controller_get_current_event")
}

// TakeString copies the transfer-full C string p into a Go string and
// frees p. A nil p yields "".
func TakeString(p uintptr) string {
	if p == 0 {
		return ""
	}
	defer glib.Free(p)
	return core.GoString(p)
}

// SettingsString is like [gio.Settings.GetString] but does not leak
// the returned string.
func SettingsString(s *gio.Settings, key string) string {
	return TakeString(xSettingsGetString(s.GoPointer(), key))
}

// FilePath is like [gio.File.GetPath] but does not leak the returned
// string. It returns "" if file has no local path.
func FilePath(file interface{ GoPointer() uintptr }) string {
	return TakeString(xFileGetPath(file.GoPointer()))
}

// FileBasename is like [gio.File.GetBasename] but does not leak the
// returned string.
func FileBasename(file interface{ GoPointer() uintptr }) string {
	return TakeString(xFileGetBasename(file.GoPointer()))
}

// ApplicationAddMainOption registers one option with a NULL
// arg_description. puregotk's AddMainOption takes a Go string, so ""
// arrives as a non-NULL empty C string. GLib then gettext's it, and
// gettext("") is the catalog header.
func ApplicationAddMainOption(app interface{ GoPointer() uintptr }, longName string, shortName byte, flags glib.OptionFlags, arg glib.OptionArg, description string) {
	xApplicationAddMainOption(app.GoPointer(), longName, shortName, flags, arg, description, 0)
}

// IMContextPreeditString safely retrieves the preedit string, attributes,
// and cursor position from ctx, freeing the C string after copying it.
// The caller owns the returned *pango.AttrList (if non-nil) and must Unref it.
func IMContextPreeditString(ctx *gtk.IMContext) (str string, attrs *pango.AttrList, cursorPos int32) {
	var strPtr, attrsPtr uintptr
	xIMContextGetPreeditStr(ctx.GoPointer(), &strPtr, &attrsPtr, &cursorPos)
	str = TakeString(strPtr)
	if attrsPtr != 0 {
		attrs = Ptr[pango.AttrList](attrsPtr)
	}
	return str, attrs, cursorPos
}

// EventControllerCurrentEvent returns the borrowed current GdkEvent from ctrl
// without calling g_object_ref (GdkEvent is not a GObject in GTK 4).
// Callers must NOT call Unref on the returned event.
func EventControllerCurrentEvent(ctrl *gtk.EventController) *gdk.Event {
	if ctrl == nil {
		return nil
	}
	ptr := ctrl.GoPointer()
	if ptr == 0 {
		return nil
	}
	cret := xEventControllerGetCurrentEvent(ptr)
	if cret == 0 {
		return nil
	}
	return gdk.EventNewFromInternalPtr(cret)
}
