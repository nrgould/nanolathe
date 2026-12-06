package main

// The X line build is requested Nanolathe input policy after the TA Zero
// patch's X placement, not a retail gesture. DESIGN_INTERFACE_HUD_INPUT
// §3.11 "X line build" owns the interaction; it reuses the build drag's
// object, row geometry, site validation, preview and dispatch.

import (
	"slices"

	"github.com/nanolathe-gg/nanolathe/internal/client"
	"github.com/nanolathe-gg/nanolathe/internal/input"
	"github.com/nanolathe-gg/nanolathe/internal/world"
)

// lineBuildArmed reports whether holding X would lay lines: the preference
// is on and a structure placement is armed.
func (b *battleSession) lineBuildArmed() bool {
	return b != nil && b.hostPreferences().LineBuild&1 != 0 && b.battleState().PlacementArmed()
}

// serviceLineBuildKey claims the leading plain x or X token while line build
// is armed, before the key map and the palette read it, so X neither toggles
// On/off nor ends the gesture its own key repeat would otherwise cancel.
func (b *battleSession) serviceLineBuildKey(in *input.State) bool {
	if !b.lineBuildArmed() || in == nil || b.textEntryActive() {
		return false
	}
	tokens := in.PeekTokens()
	if len(tokens) == 0 || tokens[0].Kind != input.TokenText || tokens[0].Ctrl || (tokens[0].Rune != 'x' && tokens[0].Rune != 'X') {
		return false
	}
	in.DiscardTokens(1)
	return true
}

// beginLineBuild opens the X line build when X is held over the viewport
// with a structure armed. It needs no press: the preview follows the pointer.
func (b *battleSession) beginLineBuild(in *input.State, cl *client.Client, mouse input.MouseState) {
	if b.modernDrag != nil || !b.lineBuildArmed() || b.textEntryActive() || in == nil || in.Kbd == nil || !in.Kbd.KeyHeld(input.KeyX) || in.Kbd.KeyHeld(input.KeyCtrl) {
		return
	}
	if cl == nil || !cl.Enhanced() || !cl.IsFocused() || b.cam == nil || b.cat == nil || b.sess == nil {
		return
	}
	state := &b.battleState().Input
	mx, my := int32(mouse.X), int32(mouse.Y)
	if state.HUDCaptured || state.PlaceCaptured || state.DragActive || b.palettePointerOwned || b.classifyPointer(mx, my) != battlePointerViewport {
		return
	}
	f, ok := b.currentSnapshot()
	if !ok || f.CommandPage.Builder == 0 {
		return
	}
	b.resourceClick = nil
	b.modernDrag = &battleCommandDrag{button: input.MouseButtonLeft, latch: state.Latch, product: state.BuildDef, builder: f.CommandPage.Builder,
		selection: slices.Clone(f.Selection.Handles), pressX: mx, pressY: my, dragged: true, line: true}
}

// serviceLineBuild runs one host sample of the X line build. A left press
// with no segment queues the ring around a hovered unit, or else starts a
// segment; with a segment it queues the segment and starts the next one
// where it ended. The button need not stay down. Right press drops the
// segment. Releasing X abandons what is not queued and leaves placement
// armed. Every site goes out as a Shift click would.
func (b *battleSession) serviceLineBuild(in *input.State, cl *client.Client, mouse input.MouseState, modifiers input.Modifiers) bool {
	d := b.modernDrag
	state := &b.battleState().Input
	f, ok := b.currentSnapshot()
	if !ok || cl == nil || !cl.Enhanced() || !cl.IsFocused() || b.palettePointerOwned || !b.lineBuildArmed() || b.textEntryActive() ||
		state.BuildDef != d.product || !slices.Equal(f.Selection.Handles, d.selection) || f.CommandPage.Builder != d.builder ||
		in.Kbd == nil || !in.Kbd.KeyHeld(input.KeyX) {
		b.modernDrag = nil
		return false
	}
	if battleShortcutKeyboard(in).KeyDown(input.KeyEscape) {
		b.modernDrag = nil
		b.disarmPlacement()
		b.resetOrderLatch()
		return true
	}
	for key := input.Key(1); key < input.KeyCount; key++ {
		if key != input.KeyShift && key != input.KeyAlt && key != input.KeyCtrl && key != input.KeyX && in.Kbd.KeyDown(key) && !b.buildDragGapKey(key) {
			b.modernDrag = nil
			return false // The new command owns this sample, including its hotkey.
		}
	}
	mx, my := int32(mouse.X), int32(mouse.Y)
	if b.classifyPointer(mx, my) != battlePointerViewport {
		return false // Chrome keeps its pointer; the preview waits.
	}
	state.PointerX, state.PointerY = mx, my
	state.ShiftHeld = modifiers.Shift
	wheel, travel := mouse.ZoomScrollY, mouse.PanY
	if modifiers.Shift {
		wheel, travel = wheel+mouse.ZoomScrollX, travel+mouse.PanX
	}
	b.stepBuildDragGap(wheel, travel)
	if mouse.Pressed(input.MouseButtonRight) {
		d.anchored, d.rejoin = false, false
	}
	ring := b.updateLineBuild(mx, my)
	if !mouse.Pressed(input.MouseButtonLeft) {
		return true
	}
	if !d.anchored && !ring {
		d.anchored, d.rejoin = true, false
		d.start = d.end
		b.updateLineBuild(mx, my)
		return true
	}
	if b.dispatchBuildSites(d, true) {
		b.playUICue(cl, "oktobuild")
	} else {
		b.playUICue(cl, "notoktobuild")
	}
	if d.anchored {
		d.start, d.rejoin = d.end, true
	}
	d.sites = d.sites[:0]
	return true
}

// updateLineBuild recomputes the preview at the pointer and reports whether
// it is a ring. With a segment it is the row from its start; without one it
// is the ring around a hovered unit, or the one site a press would start at.
func (b *battleSession) updateLineBuild(mx, my int32) bool {
	d := b.modernDrag
	state := &b.battleState().Input
	wx, _, wz := b.cursorWorld(mx, my)
	d.end.x, d.end.z = world.PlacementAnchor(wx, wz, state.BuildFootX, state.BuildFootZ)
	if d.anchored {
		cells := dragBuildCells(d.start, d.end, state.BuildFootX, state.BuildFootZ, b.buildDragGap, false)
		if d.rejoin && len(cells) != 0 {
			cells = cells[1:]
		}
		b.buildDragSites(d, cells, true)
		return false
	}
	if f, ok := b.currentSnapshot(); ok {
		if _, v, hit := b.pickPresentedUnit(f, mx, my, f.ViewingPlayer); hit {
			if def, found := b.cat.Unit(v.DefName); found && def != nil && def.FootprintX > 0 && def.FootprintZ > 0 {
				fx, fz := int32(def.FootprintX), int32(def.FootprintZ)
				gx, gz := world.PlacementAnchor(v.X, v.Z, fx, fz)
				b.buildDragSites(d, dragBuildRing(gx, gz, fx, fz, state.BuildFootX, state.BuildFootZ, b.buildDragGap), true)
				return true
			}
		}
	}
	b.buildDragSites(d, []dragPoint{d.end}, true)
	return false
}
