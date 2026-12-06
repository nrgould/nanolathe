package main

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/settings"
)

// The fork turns on digit-key group recall and Ctrl+Shift batches of 100
// once; a player who switches either back keeps that choice.
func TestFriendsControlsApplyOnce(t *testing.T) {
	g := &gameShell{}
	g.setPresentation(settings.Defaults().Presentation)
	g.applyFriendsControls()
	if !g.switchAlt || g.presentation.FactoryHundredBatch != 1 {
		t.Fatalf("switchAlt %v factoryHundredBatch %d", g.switchAlt, g.presentation.FactoryHundredBatch)
	}
	if !settings.ControlsWereOffered(g.controlsOffered, friendsControlsKey) {
		t.Fatal("the once-only marker was not recorded")
	}
	g.switchAlt = false
	p := g.presentation
	p.FactoryHundredBatch = 0
	g.setPresentation(p)
	g.applyFriendsControls()
	if g.switchAlt || g.presentation.FactoryHundredBatch != 0 {
		t.Fatal("the fork's controls overrode the player's later choice")
	}
	if s := g.captureSettings(); !settings.ControlsWereOffered(s.ControlsOffered, friendsControlsKey) {
		t.Fatal("the marker is not saved with the settings")
	}
}
