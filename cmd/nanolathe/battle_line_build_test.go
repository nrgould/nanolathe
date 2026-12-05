package main

import (
	"slices"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/client"
	"github.com/nanolathe-gg/nanolathe/internal/input"
	"github.com/nanolathe-gg/nanolathe/internal/settings"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
)

// These tests lock the requested X line build policy (§3.11), not retail input.

// A 2×2 product rings a 2×2 unit with eight touching sites, clockwise from
// the top-left; the gap widens the ring; an odd remainder adds the extra
// site the patch's FullRings adds for small products.
func TestDragBuildRing(t *testing.T) {
	got := dragBuildRing(10, 20, 2, 2, 2, 2, 0)
	want := []dragPoint{{10, 18}, {12, 18}, {12, 20}, {12, 22}, {10, 22}, {8, 22}, {8, 20}, {8, 18}}
	if !slices.Equal(got, want) {
		t.Fatalf("ring %v, want %v", got, want)
	}
	if got := dragBuildRing(10, 20, 2, 2, 2, 2, 1); len(got) != 12 || got[0] != (dragPoint{9, 17}) {
		t.Fatalf("gap ring %v", got)
	}
	if got := dragBuildRing(10, 20, 3, 3, 2, 2, 0); len(got) != 12 {
		t.Fatalf("odd ring has %d sites, want 12", len(got))
	}
	if got := dragBuildRing(10, 20, 3, 3, 3, 3, 0); len(got) != 8 {
		t.Fatalf("3×3 product ring has %d sites, want 8 without the extra", len(got))
	}
}

func lineInput(b *battleSession, cl *client.Client, wx, wz int32, xHeld bool, press input.MouseButton) {
	x, y := o5ScreenWorld(b.cam, numeric.FixedFromInt(int64(wx)), 0, numeric.FixedFromInt(int64(wz)))
	in := input.NewState()
	in.Mouse.SetPosition(float32(x), float32(y))
	in.Kbd.SetKey(input.KeyX, xHeld)
	in.Kbd.ResetEdges()
	if press != input.MouseButtonNone {
		in.Mouse.SetButton(press, true)
	}
	b.handleInput(in, cl)
	if press != input.MouseButtonNone {
		in = input.NewState()
		in.Mouse.SetPosition(float32(x), float32(y))
		in.Kbd.SetKey(input.KeyX, xHeld)
		in.Kbd.ResetEdges()
		b.handleInput(in, cl)
	}
}

// Hold X: a press starts a segment and queues nothing; the next press queues
// the segment as Shift clicks and starts the next one there without its
// joint; right press drops a segment; releasing X keeps placement armed.
func TestLineBuildSegments(t *testing.T) {
	b, cl, _, _ := resourceFixture(t, false)
	b.armPlacement(b.cat.Units["armsolar"])
	lineInput(b, cl, 400, 320, true, input.MouseButtonNone)
	if d := b.modernDrag; d == nil || !d.line || d.anchored || len(d.sites) != 1 {
		t.Fatalf("hover preview %+v", d)
	}
	lineInput(b, cl, 400, 320, true, input.MouseButtonLeft)
	if len(resourceBuildCommands(b.sess)) != 0 || !b.modernDrag.anchored {
		t.Fatal("the first press must only start the segment")
	}
	lineInput(b, cl, 496, 320, true, input.MouseButtonNone)
	first := slices.Clone(b.modernDrag.sites)
	if len(first) != 4 {
		t.Fatalf("segment previewed %d sites, want 4", len(first))
	}
	lineInput(b, cl, 496, 320, true, input.MouseButtonLeft)
	cmds := resourceBuildCommands(b.sess)
	if len(cmds) != 4 {
		t.Fatalf("first segment sent %d builds", len(cmds))
	}
	for i, c := range cmds {
		if !c.Queued || !c.AppendOnly || c.Product != "armsolar" {
			t.Fatalf("build %d intent %+v", i, c)
		}
	}
	lineInput(b, cl, 496, 416, true, input.MouseButtonNone)
	second := b.modernDrag.sites
	if len(second) != 3 || second[0].cell == first[3].cell {
		t.Fatalf("second segment %+v repeats the joint %+v", second, first[3])
	}
	lineInput(b, cl, 496, 416, true, input.MouseButtonRight)
	if b.modernDrag == nil || b.modernDrag.anchored {
		t.Fatal("right press must drop the segment and keep the line build")
	}
	lineInput(b, cl, 496, 416, false, input.MouseButtonNone)
	if b.modernDrag != nil || !b.battleState().PlacementArmed() || len(resourceBuildCommands(b.sess)) != 4 {
		t.Fatal("releasing X must abandon the preview and keep placement armed")
	}
}

// A press over a unit with no segment queues the ring around it.
func TestLineBuildRingAroundUnit(t *testing.T) {
	b, cl, _, builder := resourceFixture(t, false)
	installTestHullModels()
	f, _ := b.currentSnapshot()
	v, ok := snapshotUnitByHandle(f, builder)
	if !ok {
		t.Fatal("builder missing")
	}
	b.armPlacement(b.cat.Units["armsolar"])
	wx, wz := int32(v.X.Floor()), int32(v.Z.Floor())
	lineInput(b, cl, wx, wz, true, input.MouseButtonNone)
	d := b.modernDrag
	if d == nil || d.anchored || len(d.sites) < 8 {
		t.Fatalf("ring preview %+v", d)
	}
	valid := 0
	for _, s := range d.sites {
		if s.valid {
			valid++
		}
	}
	lineInput(b, cl, wx, wz, true, input.MouseButtonLeft)
	if got := len(resourceBuildCommands(b.sess)); got != valid || valid == 0 {
		t.Fatalf("ring sent %d builds for %d valid sites", got, valid)
	}
}

// X is the line build's only while a structure is armed and the preference
// is on; otherwise its token stays On/off.
func TestLineBuildKeyClaim(t *testing.T) {
	b, _, _, _ := resourceFixture(t, false)
	claim := func() bool {
		in := input.NewState()
		in.EnqueueToken(input.Token{Kind: input.TokenText, Rune: 'x'})
		return b.serviceLineBuildKey(in)
	}
	if claim() {
		t.Fatal("claimed X with nothing armed")
	}
	b.armPlacement(b.cat.Units["armsolar"])
	if !claim() {
		t.Fatal("X not claimed with a structure armed")
	}
	off := settings.DefaultPresentation()
	off.LineBuild = 0
	b.shell, b.hostPresentation = nil, &off
	if claim() {
		t.Fatal("claimed X with the preference off")
	}
}
