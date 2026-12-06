package main

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/gui"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/session"
	"github.com/nanolathe-gg/nanolathe/internal/sim/numeric"
	"github.com/nanolathe-gg/nanolathe/vfs"
)

// Two factories of one type selected keep the factory's build page, and a
// product click adds its count to each factory's own queue
// (DESIGN_INTERFACE_HUD_INPUT §3.13 "Group build pages"). With the preference
// off the selection opens retail's generic page and names no builder.
func TestGroupBuildPageSendsEveryFactory(t *testing.T) {
	resetUnitInfoState(t)
	b := newTestBattle(testCatalogON05(), testWorldON05(20, 20))
	b.millisSource = &fakeMillisSource{}
	w := &gui.Window{Rect: gui.Rect{W: 128, H: 80}, Gadgets: []gui.Gadget{{Kind: gui.KindPanel}, {Kind: gui.KindButton, Name: "ARMFAV", Active: 1, Rect: gui.Rect{X: 1, Y: 1, W: 20, H: 12}}}}
	b.hud = &retailBattleHUD{fs: vfs.New(), cat: b.cat, windows: map[string]*gui.Window{"gen": w, "armfac1": w}}
	b.shell = presetTestShell(t)
	b.cat.Units["armfac"].BuildPageCount = 2
	one := placeUnit(b, "armfac", numeric.Fixed(96<<16), numeric.Fixed(96<<16))
	two := placeUnit(b, "armfac", numeric.Fixed(192<<16), numeric.Fixed(96<<16))
	replaceSelectionForTest(t, b, one, two)
	cl := b.cl
	b.viewerStep(0, cl)
	f, _ := b.currentSnapshot()
	if f.CommandPage.Builder == 0 || f.Selection.Count != 2 {
		t.Fatalf("group selection published no build page: %+v", f.CommandPage)
	}
	before := len(paletteFactoryCommands(b))
	paletteCallbackClick(t, b, cl, w, 1, false, true)
	pending := paletteFactoryCommands(b)[before:]
	if len(pending) != 2 {
		t.Fatalf("group click enqueued %d factory commands, want one per factory", len(pending))
	}
	got := map[pool.Handle]int{}
	for _, c := range pending {
		if c.FactoryBuild.Product != "armfav" {
			t.Fatalf("group click product %q", c.FactoryBuild.Product)
		}
		got[c.FactoryBuild.Builder] = c.FactoryBuild.Count
	}
	if got[one.Handle] != 5 || got[two.Handle] != 5 {
		t.Fatalf("group click counts %v, want Shift's 5 on each factory", got)
	}

	b.shell.presentation.GroupBuildPage = 0
	replaceSelectionForTest(t, b, two, one)
	b.viewerStep(0, cl)
	if f, _ := b.currentSnapshot(); f.CommandPage.Builder != 0 {
		t.Fatalf("preference off: group selection kept a build page %+v", f.CommandPage)
	}
}

// An online group click larger than the per-step budget leaves a budget at a
// time, in click order; drainGroupOutbox is what the online step runs.
func TestGroupOutboxDrainsInOrder(t *testing.T) {
	b := newTestBattle(testCatalogON05(), testWorldON05(20, 20))
	fac := placeUnit(b, "armfac", numeric.Fixed(96<<16), numeric.Fixed(96<<16))
	for i := 0; i < groupSendsPerStep+3; i++ {
		b.groupOutbox = append(b.groupOutbox, session.HumanCommand{Kind: session.HumanFactoryBuild,
			FactoryBuild: session.HumanFactoryBuildCommand{Builder: fac.Handle, Product: "armfav", Count: i + 1}})
	}
	b.drainGroupOutbox()
	if sent := paletteFactoryCommands(b); len(sent) != groupSendsPerStep || sent[0].FactoryBuild.Count != 1 || len(b.groupOutbox) != 3 || b.groupOutbox[0].FactoryBuild.Count != groupSendsPerStep+1 {
		t.Fatalf("first drain sent %d, kept %d", len(sent), len(b.groupOutbox))
	}
	b.drainGroupOutbox()
	if sent := paletteFactoryCommands(b); len(sent) != groupSendsPerStep+3 || len(b.groupOutbox) != 0 {
		t.Fatalf("second drain sent %d in all, kept %d", len(sent), len(b.groupOutbox))
	}
}
