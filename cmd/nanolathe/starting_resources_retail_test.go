//go:build retail

package main

import (
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/client"
	"github.com/nanolathe-gg/nanolathe/internal/economy"
	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/gameplay"
	"github.com/nanolathe-gg/nanolathe/internal/headless"
	"github.com/nanolathe-gg/nanolathe/internal/input"
	"github.com/nanolathe-gg/nanolathe/internal/session"
)

// Modern starting resources on the retail art (DESIGN_SESSIONS_AI_SAVE
// "Modern starting resources"): under Modern, row 0's Metal and Energy
// buttons climb to 50,000 and stop there, and the battle the screen starts
// gives the human 50,000 of each with storage to hold it, still held after
// two seconds of play. Under Strict 3.1 the first click brings the row back
// to retail's 10,000. With NANOLATHE_SHOT_DIR set, the screen is written as
// a PNG.
func TestSkirmishScreenStartsWithFiftyThousandRetail(t *testing.T) {
	resetSaveLoadScreenState(t)
	shell, _ := retailShellForTest(t)
	shell.settingsWritable = false
	shell.gameplay = gameplay.Modern
	shot := survivalMenuShooter(t, shell)
	cl, err := client.New(client.Options{Buffer: &frame.Buffer{}, Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	shell.activateGadget("SINGLE")
	shell.activateGadget("Skirmish")
	shell.setup.NumPlayers = 2
	shell.retailControllers = [session.SkirmishMaxPlayers]int{1, 2}
	for i := range 2 {
		shell.setup.Players[i].Metal, shell.setup.Players[i].Energy = session.SkirmishDefaultMetal, session.SkirmishDefaultEnergy
		shell.setup.Players[i].Start = session.StartPoint{}
	}
	shell.openMenu(modeMenuSkirmish)
	for range 30 {
		clickRowGadget(t, shell, shell.activePanel(), cl, "Metal0", input.MouseButtonLeft)
		clickRowGadget(t, shell, shell.activePanel(), cl, "Energy0", input.MouseButtonLeft)
	}
	if p := shell.setup.Players[0]; p.Metal != session.ModernMaxResources || p.Energy != session.ModernMaxResources {
		t.Fatalf("Modern row 0 climbed to %d/%d, want %d", p.Metal, p.Energy, session.ModernMaxResources)
	}
	if got := shell.activePanel().TextOf("Metal0"); got != "50000" {
		t.Fatalf("Metal0 shows %q", got)
	}
	if msg := shell.retailSkirmishStartError(); msg != "" {
		t.Skipf("map %q cannot start: %s", shell.setup.MapName, msg)
	}
	shot("skirmish-starting-resources")

	cfg := shell.skirmishConfigForStart(shell.setup.MapName)
	opts := shell.opts
	opts.Gameplay = gameplay.Modern
	request, err := skirmishBattleRequest(opts, shell.cs, cfg, headlessScenarioSkirmish, nil, newBattleSeedSource(Options{Seed: 3}))
	if err != nil {
		t.Fatal(err)
	}
	battle, err := headless.ComposeFreshBattle(request.value)
	if err != nil {
		t.Fatalf("the setup does not compose: %v", err)
	}
	s := battle.Session
	human := &s.Econ.Players[0]
	for _, r := range []economy.Res{economy.Metal, economy.Energy} {
		if human.Stock[r] != 50000 || human.StorageBonus[r] != 50000 {
			t.Fatalf("resource %d: stock %v, storage bonus %v, want 50000", r, human.Stock[r], human.StorageBonus[r])
		}
	}
	driver := int32(1 << 20)
	for range 60 {
		s.Step(driver)
		driver++
	}
	for _, r := range []economy.Res{economy.Metal, economy.Energy} {
		if human.Capacity[r] < 50000 || human.Stock[r] < 45000 {
			t.Fatalf("resource %d after 60 ticks: stock %v, capacity %v", r, human.Stock[r], human.Capacity[r])
		}
	}

	shell.gameplay = gameplay.Strict31
	shell.refreshRetailPanel()
	clickRowGadget(t, shell, shell.activePanel(), cl, "Metal0", input.MouseButtonLeft)
	if got := shell.setup.Players[0].Metal; got != session.SkirmishMaxResources {
		t.Fatalf("Strict 3.1 click from 50000 = %d, want %d", got, session.SkirmishMaxResources)
	}
}
