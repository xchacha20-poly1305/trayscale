package gobj

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"codeberg.org/puregotk/puregotk/v4/adw"
	"codeberg.org/puregotk/puregotk/v4/gdk"
	"codeberg.org/puregotk/puregotk/v4/gobject"
	"codeberg.org/puregotk/puregotk/v4/graphene"
	"codeberg.org/puregotk/puregotk/v4/gtk"
	"deedles.dev/trayscale/internal/gutil"
)

var initGTK = sync.OnceValue(func() bool {
	os.Setenv("GSK_RENDERER", "cairo")
	if !gtk.InitCheck() {
		return false
	}
	adw.Init()
	return true
})

func requireGTK(t *testing.T) {
	t.Helper()
	if !initGTK() {
		t.Skip("no display")
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	runtime.GC()
	os.Exit(code)
}

const testRowXML = `<?xml version="1.0" encoding="UTF-8"?>
<interface>
  <template class="GobjTestRow" parent="AdwBin">
    <property name="child">
      <object class="GtkLabel" id="Label">
        <property name="label">unset</property>
      </object>
    </property>
  </template>
</interface>`

type testRow struct {
	Base
	Label *gtk.Label

	disposed *int
}

func (r *testRow) Dispose() {
	// Template children are still alive here.
	r.Label.SetLabel("disposed")
	if r.disposed != nil {
		*r.disposed++
	}
}

var testRowClass = Widget[testRow](WidgetSpec{
	Name:     "GobjTestRow",
	Parent:   adw.BinGLibType,
	Template: testRowXML,
})

func TestNewBindsTemplate(t *testing.T) {
	requireGTK(t)

	r := testRowClass.New()
	defer r.Widget().Unref()
	if got := r.Label.GetLabel(); got != "unset" {
		t.Fatalf("label = %q, want %q", got, "unset")
	}
	if r.Widget().IsFloating() {
		t.Fatal("New returned a floating instance")
	}
	got, ok := Lookup[testRow](r)
	if !ok || got != r {
		t.Fatalf("Lookup = %p, %v; want %p", got, ok, r)
	}
	if _, ok := Lookup[testRow](gtk.NewLabel("x")); ok {
		t.Fatal("Lookup found a testRow for a plain label")
	}
}

func TestBuilderInstantiatesClass(t *testing.T) {
	requireGTK(t)

	testRowClass.GType()
	b := gtk.NewBuilderFromString(`<interface><object class="GobjTestRow" id="row"/></interface>`, -1)
	obj := b.GetObject("row")
	b.Unref()
	defer obj.Unref()
	r, ok := Lookup[testRow](obj)
	if !ok || r.Label.GetLabel() != "unset" {
		t.Fatal("builder-made instance has no bound Go value")
	}
}

func TestFinalizeFreesState(t *testing.T) {
	requireGTK(t)

	const n = 5000
	// class_init's slots come once per class, and OnFinalize's once.
	warm := testRowClass.New()
	gutil.OnFinalize(warm.Label, func() {})
	warm.Widget().Unref()
	before := gutil.FreeCallbackSlots()
	disposed, children := 0, 0
	for range n {
		r := testRowClass.New()
		r.disposed = &disposed
		gutil.OnFinalize(r.Label, func() { children++ })
		r.Widget().Unref()
	}
	if after := gutil.FreeCallbackSlots(); after != before {
		t.Errorf("free callback slots %d -> %d over %d instances", before, after, n)
	}
	if disposed != n {
		t.Errorf("Dispose ran %d times, want %d", disposed, n)
	}
	if children != n {
		t.Errorf("%d template children finalized, want %d", children, n)
	}
	if live := testRowClass.live(); live != 0 {
		t.Errorf("%d instances still in the Go map after finalize", live)
	}
}

type wrongRow struct {
	Base
	Label *gtk.Button
}

var wrongRowClass = Widget[wrongRow](WidgetSpec{
	Name:     "GobjTestWrongRow",
	Parent:   adw.BinGLibType,
	Template: strings.ReplaceAll(testRowXML, "GobjTestRow", "GobjTestWrongRow"),
})

func TestWrongChildTypePanics(t *testing.T) {
	requireGTK(t)

	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "want GtkButton") {
			t.Fatalf("recovered %v, want a child type panic", r)
		}
	}()
	wrongRowClass.New()
}

type testWindow struct{ Base }

var testWindowClass = Widget[testWindow](WidgetSpec{
	Name:     "GobjTestWindow",
	Parent:   gtk.WindowGLibType,
	Template: `<interface><template class="GobjTestWindow" parent="GtkWindow"/></interface>`,
})

// TestNewOwnsWindow checks that New hands back an owned reference even
// for a type whose init sinks itself, as GtkWindow does.
func TestNewOwnsWindow(t *testing.T) {
	requireGTK(t)

	w := testWindowClass.New()
	finalized := 0
	gutil.OnFinalize(w, func() { finalized++ })
	gtk.WindowNewFromInternalPtr(w.GoPointer()).Destroy()
	if finalized != 0 {
		t.Fatal("window finalized while the caller still owned it")
	}
	w.Widget().Unref()
	if finalized != 1 {
		t.Fatalf("window finalized %d times after the last unref, want 1", finalized)
	}
}

type testCanvas struct {
	Base
	// Exported puregotk pointer field on a non-template widget must not
	// be treated as a template child.
	Adjustment *gtk.Adjustment

	allocated [3]int32
	snapCalls int
	disposed  *int
}

func (c *testCanvas) Measure(orientation gtk.Orientation, forSize int32) (min, nat int32) {
	if orientation == gtk.OrientationHorizontalValue {
		return 100, 200
	}
	return 50, 120
}

func (c *testCanvas) SizeAllocate(width, height, baseline int32) {
	c.allocated = [3]int32{width, height, baseline}
}

func (c *testCanvas) Snapshot(snap *gtk.Snapshot) {
	c.snapCalls++
	var rect graphene.Rect
	rect.Init(0, 0, float32(c.allocated[0]), float32(c.allocated[1]))
	snap.AppendColor(&gdk.RGBA{Red: 1, Alpha: 1}, &rect)
}

func (c *testCanvas) Dispose() {
	if c.disposed != nil {
		*c.disposed++
	}
}

var testCanvasClass = Widget[testCanvas](WidgetSpec{
	Name:   "GobjTestCanvas",
	Parent: gtk.WidgetGLibType,
})

func TestCustomWidgetWithoutTemplate(t *testing.T) {
	requireGTK(t)

	c := testCanvasClass.New()
	if c.Widget().IsFloating() {
		t.Fatal("New returned a floating instance")
	}
	if got, ok := Lookup[testCanvas](c); !ok || got != c {
		t.Fatalf("Lookup = %p, %v; want %p", got, ok, c)
	}

	var minW, natW, minBase, natBase int32
	c.Widget().Measure(gtk.OrientationHorizontalValue, -1, &minW, &natW, &minBase, &natBase)
	if minW != 100 || natW != 200 || minBase != -1 || natBase != -1 {
		t.Fatalf("horizontal Measure = (%d, %d, %d, %d), want (100, 200, -1, -1)", minW, natW, minBase, natBase)
	}

	var minH, natH int32
	c.Widget().Measure(gtk.OrientationVerticalValue, 200, &minH, &natH, &minBase, &natBase)
	if minH != 50 || natH != 120 || minBase != -1 || natBase != -1 {
		t.Fatalf("vertical Measure = (%d, %d, %d, %d), want (50, 120, -1, -1)", minH, natH, minBase, natBase)
	}

	box := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
	c.Widget().SetHexpand(true)
	box.Append(c.Widget())
	box.Allocate(320, 240, -1, nil)
	if c.allocated != [3]int32{320, 240, -1} {
		box.Remove(c.Widget())
		box.Unref()
		c.Widget().Unref()
		t.Fatalf("SizeAllocate got %v, want [320 240 -1]", c.allocated)
	}

	tc := gobject.TypeClassRef(testCanvasClass.GType())
	wc := (*gtk.WidgetClass)(unsafe.Pointer(tc))
	snap := gtk.NewSnapshot()
	wc.GetSnapshot()(c.Widget(), snap)
	snap.Unref()
	tc.Unref()
	if c.snapCalls != 1 {
		box.Remove(c.Widget())
		box.Unref()
		c.Widget().Unref()
		t.Fatalf("Snapshot called %d times, want 1", c.snapCalls)
	}

	box.Remove(c.Widget())
	box.Unref()
	c.Widget().Unref()
	if live := testCanvasClass.live(); live != 0 {
		t.Fatalf("%d instances still live after unref", live)
	}
}

func TestCustomWidgetFinalizeFreesState(t *testing.T) {
	requireGTK(t)

	const n = 1000
	warm := testCanvasClass.New()
	warm.Widget().Unref()
	before := gutil.FreeCallbackSlots()
	disposed := 0
	for range n {
		c := testCanvasClass.New()
		c.disposed = &disposed
		c.Widget().Unref()
	}
	if after := gutil.FreeCallbackSlots(); after != before {
		t.Errorf("free callback slots %d -> %d over %d instances", before, after, n)
	}
	if disposed != n {
		t.Errorf("Dispose ran %d times, want %d", disposed, n)
	}
	if live := testCanvasClass.live(); live != 0 {
		t.Errorf("%d instances still in the Go map after finalize", live)
	}
}
