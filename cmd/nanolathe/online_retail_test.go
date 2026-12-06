//go:build retail

package main

import (
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nanolathe-gg/nanolathe/internal/camera"
	"github.com/nanolathe-gg/nanolathe/internal/client"
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/drawlist"
	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/input"
	"github.com/nanolathe-gg/nanolathe/internal/pool"
	"github.com/nanolathe-gg/nanolathe/internal/relay"
	"github.com/nanolathe-gg/nanolathe/internal/session"
	"github.com/nanolathe-gg/nanolathe/internal/testsupport"
	"github.com/nanolathe-gg/nanolathe/internal/testsupport/retailcat"
)

func onlineTestSelection(t *testing.T) (content.Mutators, content.Restrictions) {
	t.Helper()
	mutators, err := content.ParseMutators(map[string]string{"buildSpeed": "2", "sight": "1.5"})
	if err != nil {
		t.Fatal(err)
	}
	restrictions, err := content.ParseRestrictions(map[string]int{"armpw": 5, "corak": 0})
	if err != nil {
		t.Fatal(err)
	}
	return mutators, restrictions
}

// The host's configuration, encoded, decoded and composed by the joiner on
// the same content, reports the host's identity and initial checksum; a
// different restriction set is a different configuration (§16.6).
func TestOnlineConfigurationAdoptionRetail(t *testing.T) {
	cat, fs := retailcat.Shared(t)
	cs := &contentSet{fs: fs, unmappedMount: fs, profile: "retail", limits: content.RetailLimits()}
	mutators, restrictions := onlineTestSelection(t)
	schema, err := session.OnlineMapSchema(cs.fs, cat, "ashap plateau", 2)
	if err != nil {
		t.Fatal(err)
	}
	records, err := onlineMatchRestrictions(restrictions, cat)
	if err != nil || len(records) == 0 {
		t.Fatalf("restriction records %v: %v", records, err)
	}
	spec := onlineMatchSpec{mapName: "ashap plateau", simSeed: 29, crtSeed: 31, mutators: mutators, restrictions: records, restrictionSet: restrictions}
	hostConfig, err := onlineMatchConfig(spec, cs, schema)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := session.EncodeMatchConfig(hostConfig)
	if err != nil {
		t.Fatal(err)
	}
	joinConfig, err := session.DecodeMatchConfig(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if joinConfig.Digest() != hostConfig.Digest() || joinConfig.Request().Mutators != mutators {
		t.Fatal("the decoded configuration is not the host's")
	}
	if adopted, err := session.RestrictionsFromMatch(cat, joinConfig.Request().UnitRestrictions); err != nil || !adopted.Equal(restrictions) {
		t.Fatalf("adopted restrictions %v: %v", adopted, err)
	}
	host, hostInputs, hostID, err := composeOnlineMatch(cs, cat, hostConfig, 0)
	if err != nil {
		t.Fatal(err)
	}
	joiner, joinInputs, joinID, err := composeOnlineMatch(cs, cat, joinConfig, 1)
	if err != nil {
		t.Fatal(err)
	}
	if hostID != joinID || host.UnitStateChecksum() != joiner.UnitStateChecksum() {
		t.Fatal("the joiner's identity or initial checksum differs from the host's")
	}
	// The rehearsal reuses what each seat composed from.
	if hostInputs == nil || hostInputs.Digest() != joinInputs.Digest() {
		t.Fatal("the seats froze different inputs for the rehearsal")
	}
	hostRehearsal, err := rehearsalDigest(hostInputs, hostConfig)
	if err != nil {
		t.Fatal(err)
	}
	if joinRehearsal, err := rehearsalDigest(joinInputs, joinConfig); err != nil || joinRehearsal != hostRehearsal {
		t.Fatalf("the seats' rehearsals disagree: %v", err)
	}
	if host.LocalOwner != 0 || joiner.LocalOwner != 1 || host.IsPendingBattle() || joiner.IsPendingBattle() {
		t.Fatal("seats or prepared entry wrong")
	}
	other, err := content.ParseRestrictions(map[string]int{"armpw": 6})
	if err != nil {
		t.Fatal(err)
	}
	spec.restrictionSet = other
	if spec.restrictions, err = onlineMatchRestrictions(other, cat); err != nil {
		t.Fatal(err)
	}
	differ, err := onlineMatchConfig(spec, cs, schema)
	if err != nil {
		t.Fatal(err)
	}
	if differ.Digest() == hostConfig.Digest() {
		t.Fatal("different restrictions share a configuration identity")
	}
}

// onlineRetailShell is a menu shell on the retail install, without saved
// settings, with an online server field pointing at address.
func onlineRetailShell(t *testing.T, cs *contentSet, opts Options) *gameShell {
	t.Helper()
	shell, err := newGameShell(opts, cs)
	if err != nil {
		t.Fatal(err)
	}
	shell.cam = &camera.Camera{ViewW: retailScreenW, ViewH: retailScreenH, MapW: retailScreenW, MapH: retailScreenH}
	return shell
}

func awaitOnlineShells(t *testing.T, what string, done func() bool, shells ...*gameShell) {
	t.Helper()
	end := time.Now().Add(60 * time.Second)
	for !done() {
		for _, g := range shells {
			if g.online != nil && g.online.phase == onlineIdle && g.online.status != "" && g.online.job == nil {
				t.Fatalf("waiting for %s: %q", what, g.online.status)
			}
		}
		if time.Now().After(end) {
			for _, g := range shells {
				if g.online != nil {
					t.Logf("phase %d status %q", g.online.phase, g.online.status)
				}
			}
			t.Fatalf("never reached %s", what)
		}
		for _, g := range shells {
			g.pollOnline()
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// onlineRetailHostName is the display name the host of every retail room
// plays under; its guests keep the default "Player n".
const onlineRetailHostName = "Commander Dan"

// onlineRetailRoom starts a match through a real local WebSocket relay: the
// host creates the room with mutators and restrictions under its display
// name, the guests join unnamed with their own different selection, each
// player picks its team, prepare (when given) changes the room through the
// lobbies, every seat adopts the host's latest settings and readies with its
// own rehearsal, composing every seat's name, and the host starts. It returns
// the shells with their battles entered. survival switches the room to
// Survival first.
func onlineRetailRoom(t *testing.T, players int, survival bool, teams []uint8, prepare ...func(shells []*gameShell)) []*gameShell {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	server, err := relay.ListenHostedWebSocket("127.0.0.1:0", relay.HostedConfig{InsecureLoopback: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	address := "ws://" + server.Addr() + "/relay"
	opts := Options{Root: testsupport.RetailRoot(t), Seed: -1}
	cs, err := openContent(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	opts.Root, opts.Roots = cs.root, cs.roots
	shells := make([]*gameShell, players)
	for i := range shells {
		shells[i] = onlineRetailShell(t, cs, opts)
	}
	host := shells[0]
	mapName := ""
	for _, m := range host.maps {
		if strings.EqualFold(m, "ashap plateau") {
			mapName = m
		}
	}
	if mapName == "" {
		t.Fatal("Ashap Plateau is not in the map census")
	}
	mutators, restrictions := onlineTestSelection(t)
	host.setup.MapName = mapName
	host.opts.Mutators, host.opts.Restrictions = mutators, restrictions
	if err := host.openOnlineScreen(); err != nil {
		t.Fatal(err)
	}
	host.onlineServer = address
	host.online.name = onlineRetailHostName
	host.activateGadget("CREATE")
	awaitOnlineShells(t, "the host's lobby", func() bool { return host.online.phase == onlineInLobby }, host)
	if survival {
		host.activateGadget(lobbyGameType)
		if !host.online.room.settings.survival {
			t.Fatalf("the room did not switch to Survival: %q", host.online.room.notice)
		}
	}
	code := host.online.room.lobby.Code()
	for i, guest := range shells[1:] {
		// A guest's own selection never reaches the room's battle.
		guest.setup.MapName = guest.maps[0]
		guest.opts.Mutators = content.Mutators{Health: content.Factor{Num: 3, Den: 1}}
		if err := guest.openOnlineScreen(); err != nil {
			t.Fatal(err)
		}
		guest.onlineServer = address
		guest.activateGadget("JOIN")
		guest.online.panel.SetText("ADDRESS", strings.ToLower(code[:3]+" "+code[3:]))
		guest.activateGadget("OK")
		joined := i + 2
		awaitOnlineShells(t, "a guest's lobby", func() bool {
			return guest.online != nil && guest.online.phase == onlineInLobby && len(host.online.room.presentSeats()) == joined
		}, shells...)
	}
	for i, g := range shells {
		r := &g.online.room
		awaitOnlineShells(t, "the room's configuration", func() bool { return r.base.Digest() == host.online.room.base.Digest() }, shells...)
		if r.baseReq.Mutators != mutators || len(r.baseReq.UnitRestrictions) == 0 || r.settings.survival != survival {
			t.Fatalf("player %d did not adopt the room's configuration", i+1)
		}
		for range teams[i] {
			before := r.state.Seats[r.lobby.Seat()].Team
			g.activateGadget("Allies" + strconv.Itoa(i))
			awaitOnlineShells(t, "a team change", func() bool { return r.state.Seats[r.lobby.Seat()].Team != before }, shells...)
		}
	}
	for i, g := range shells {
		r := &g.online.room
		awaitOnlineShells(t, "the teams", func() bool { return r.state.Seats[i].Team == teams[i] }, shells...)
	}
	// Each arrival took its own colour; the last player steps theirs on.
	last := shells[len(shells)-1]
	lastSeat := last.online.room.lobby.Seat()
	before := last.online.room.state.Seats[lastSeat].Color
	last.activateGadget("Color" + strconv.Itoa(int(lastSeat)))
	awaitOnlineShells(t, "a colour change", func() bool { return host.online.room.state.Seats[lastSeat].Color != before }, shells...)
	held := map[uint8]bool{}
	for _, i := range host.online.room.presentSeats() {
		c := host.online.room.state.Seats[i].Color
		if held[c] {
			t.Fatalf("two players hold colour %d", c)
		}
		held[c] = true
	}
	for _, f := range prepare {
		f(shells)
	}
	for _, g := range shells {
		r := &g.online.room
		awaitOnlineShells(t, "the room's latest settings", func() bool { return r.base.Digest() == host.online.room.base.Digest() }, shells...)
	}
	readying := time.Now()
	for _, g := range shells {
		g.activateGadget(lobbyReady)
	}
	awaitOnlineShells(t, "every seat ready", func() bool { return host.onlineCanStart() }, shells...)
	// Each seat composes, prepares and rehearses on its own goroutine;
	// §16.7 bounds the rehearsal at about a second.
	t.Logf("%d seats composed, rehearsed and readied in %v", players, time.Since(readying).Round(time.Millisecond))
	for i, g := range shells {
		if g.online.room.prepared.identity != host.online.room.prepared.identity || g.online.room.prepared.rehearsal != host.online.room.prepared.rehearsal {
			t.Fatalf("player %d's digests differ from the host's", i+1)
		}
		for slot, seat := range g.online.room.prepared.config.Request().Seats[:players] {
			want := onlineDefaultName(slot)
			if slot == 0 {
				want = onlineRetailHostName
			}
			if seat.Nickname != want {
				t.Fatalf("player %d composed slot %d as %q, want %q", i+1, slot, seat.Nickname, want)
			}
		}
	}
	host.activateGadget("Start")
	awaitOnlineShells(t, "every battle", func() bool {
		for _, g := range shells {
			if g.battle == nil {
				return false
			}
		}
		return true
	}, shells...)
	for i, g := range shells {
		t.Cleanup(func() { g.teardownBattle(nil) })
		if g.online != nil || g.battle.sess.LocalOwner != uint8(i) {
			t.Fatalf("player %d entered at slot %d", i+1, g.battle.sess.LocalOwner)
		}
		// The battle's chat addresses the relay seats present at Start.
		if mp := g.battle.multiplayer; mp == nil || !mp.chat.seats.adopted || mp.chat.seats.seat[i] != int8(i) {
			t.Fatalf("player %d's battle chat has no seat map", i+1)
		}
	}
	return shells
}

// waitOnlineChat polls every shell until g's lobby shows line.
func waitOnlineChat(t *testing.T, g *gameShell, line string, shells ...*gameShell) {
	t.Helper()
	awaitOnlineShells(t, "the chat line "+line, func() bool {
		return slices.Contains(g.online.room.chat.lines, line)
	}, shells...)
}

// A room switched to Community 3.9 starts every seat's battle under it, and
// the players chat through the relay before Start, each line named by the
// receiving lobby (§16.6, §16.6.2).
func TestOnlineLobbyRulesAndChatRetail(t *testing.T) {
	shells := onlineRetailRoom(t, 2, false, []uint8{0, 0}, func(shells []*gameShell) {
		host, guest := shells[0], shells[1]
		host.activateGadget(lobbyRules)
		host.activateGadget(lobbyRules)
		if host.online.room.settings.rules != session.CommunityRuleSetName {
			t.Fatalf("the host's rules %q: %q", host.online.room.settings.rules, host.online.room.notice)
		}
		awaitOnlineShells(t, "the guest's rules", func() bool {
			return guest.online.room.settings.rules == session.CommunityRuleSetName
		}, shells...)
		if err := host.online.room.lobby.SendChat(1<<1, "gl hf"); err != nil {
			t.Fatal(err)
		}
		waitOnlineChat(t, guest, "<"+onlineRetailHostName+"> gl hf", shells...)
		guest.sendOnlineChat("you too")
		waitOnlineChat(t, host, "<Player 2> you too", shells...)
		if got := guest.online.room.chat.lines; got[len(got)-1] != "<Player 2> you too" {
			t.Fatalf("the guest's own line %q", got)
		}
	})
	for i, g := range shells {
		if name := g.battle.sess.Rules.Name; name != session.CommunityRuleSetName {
			t.Fatalf("player %d's battle plays %q", i+1, name)
		}
	}
	pumpOnlineRetail(t, shells, 30, nil)
}

// pumpOnlineRetail runs every battle to ticks, the relay comparing their
// checksums; cl, when given, presents the first.
func pumpOnlineRetail(t *testing.T, shells []*gameShell, ticks uint32, cl *client.Client) {
	t.Helper()
	end := time.Now().Add(60 * time.Second)
	for {
		done := true
		for i, g := range shells {
			var presenter *client.Client
			if i == 0 {
				presenter = cl
			}
			g.battle.pumpLocalMultiplayer(presenter)
			if mp := g.battle.multiplayer; mp == nil || mp.failure != nil {
				t.Fatalf("multiplayer stopped: %v", mp.failure)
			}
			done = done && g.battle.sess.Clock.GlobalTick >= ticks
		}
		if done {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("ticks %d of %d", shells[0].battle.sess.Clock.GlobalTick, ticks)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func onlineRetailMatch(t *testing.T, players int, survival bool, teams []uint8, ticks uint32) {
	t.Helper()
	pumpOnlineRetail(t, onlineRetailRoom(t, players, survival, teams), ticks, nil)
}

// TestOnlineOverlayCapture renders a two-player online battle with the
// network overlay. A review diagnostic, run only when
// NANOLATHE_ONLINE_CAPTURE names an output directory.
func TestOnlineOverlayCapture(t *testing.T) {
	out := os.Getenv("NANOLATHE_ONLINE_CAPTURE")
	if out == "" {
		t.Skip("NANOLATHE_ONLINE_CAPTURE is unset")
	}
	shells := onlineRetailRoom(t, 2, false, []uint8{0, 0})
	host := shells[0]
	cl, err := client.New(client.Options{Buffer: host.battle.sess.Snapshot, Width: retailScreenW, Height: retailScreenH})
	if err != nil {
		t.Fatal(err)
	}
	installBattleClient(cl, host.battle)
	cl.PrepareBattlePresentation()
	host.netVisible = true
	// An order from each seat, so the overlay has latencies to show.
	pumpOnlineRetail(t, shells, 60, cl)
	for _, g := range shells {
		for _, u := range g.battle.sess.Units.IterSliced() {
			if u.Alive && u.Owner == g.battle.sess.LocalOwner {
				_, _ = g.battle.multiplayer.driver.Submit(session.HumanCommand{Kind: session.HumanStop, Stop: session.HumanStopCommand{Handles: []pool.Handle{u.Handle}}})
				break
			}
		}
	}
	pumpOnlineRetail(t, shells, 150, cl)
	f, err := os.Create(filepath.Join(out, os.Getenv("NANOLATHE_ONLINE_CAPTURE_PREFIX")+"overlay.png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, cl.ComposeFrame()); err != nil {
		t.Fatal(err)
	}
}

// One headless two-client match through a real local relay, started from the
// lobby with a mutator set and unit restrictions (§16.6.3, §16.7).
func TestOnlineLobbyTwoClientsRetail(t *testing.T) {
	onlineRetailMatch(t, 2, false, []uint8{0, 0}, 95)
}

// The real lobby transport stays at tick zero through unequal local openings.
// Readiness survives the online replay and measurement wrappers (§16.6.1).
func TestOnlineLobbyOpeningBarrierRetail(t *testing.T) {
	shells := onlineRetailRoom(t, 2, false, []uint8{0, 0})
	var clients [2]*client.Client
	var before [2][32]byte
	for i, g := range shells {
		cl, err := client.New(client.Options{Buffer: g.battle.sess.Snapshot, Width: retailScreenW, Height: retailScreenH})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cl.Close() })
		installBattleClient(cl, g.battle)
		cl.SetFocused(true)
		g.battle.beginBattleArrival(Options{Renderer: "modern", ArrivalSet: true, Arrival: true}, cl, false)
		if !cl.ArrivalHolding() || !cl.ArrivalHasDrop() || g.battle.multiplayer.openingReady == nil {
			t.Fatal("online entry omitted its commander opening or relay barrier")
		}
		clients[i] = cl
		before[i] = g.battle.sess.UnitStateChecksum()
	}
	clients[0].SetArrivalSeconds(drawlist.ArrivalImpactSeconds)
	// Seat 0 has landed; seat 1 has not presented a frame. Neither may tick.
	end := time.Now().Add(100 * time.Millisecond)
	for time.Now().Before(end) {
		for i, g := range shells {
			g.battle.pumpLocalMultiplayer(clients[i])
			if g.battle.multiplayer.failure != nil || g.battle.sess.Clock.GlobalTick != 0 || g.battle.sess.UnitStateChecksum() != before[i] {
				t.Fatal("unfinished opening changed the battle or released a tick")
			}
		}
		time.Sleep(time.Millisecond)
	}
	if !shells[0].battle.multiplayer.openingSent || shells[1].battle.multiplayer.openingSent {
		t.Fatal("relay readiness ignored local landing")
	}
	clients[1].SetArrivalSeconds(drawlist.ArrivalImpactSeconds)
	end = time.Now().Add(3 * time.Second)
	for shells[0].battle.sess.Clock.GlobalTick == 0 || shells[1].battle.sess.Clock.GlobalTick == 0 {
		for i, g := range shells {
			// Stop at the first tick for an exact comparison of both seats.
			if g.battle.sess.Clock.GlobalTick == 0 {
				g.battle.pumpLocalMultiplayer(clients[i])
			}
			if g.battle.multiplayer.failure != nil {
				t.Fatal(g.battle.multiplayer.failure)
			}
		}
		if time.Now().After(end) {
			t.Fatal("all landed clients did not release tick one")
		}
		time.Sleep(time.Millisecond)
	}
	if shells[0].battle.sess.UnitStateChecksum() != shells[1].battle.sess.UnitStateChecksum() {
		t.Fatal("opening changed replica agreement")
	}
	for i, g := range shells {
		if g.battle.stepArrival(0.02, clients[i]) || !clients[i].ArrivalActive() {
			t.Fatal("impact tail held gameplay or disappeared at landing")
		}
	}
}

// Three players on teams of two and one, and two Survival survivors, through
// a real local relay to a few hundred ticks (§16.6).
func TestOnlineLobbyTeamsAndSurvivalRetail(t *testing.T) {
	t.Run("2v1", func(t *testing.T) { onlineRetailMatch(t, 3, false, []uint8{1, 1, 2}, 300) })
	t.Run("survival", func(t *testing.T) { onlineRetailMatch(t, 2, true, []uint8{0, 0}, 300) })
}

// Final configurations from lobby seats: 2, 4 and 10 skirmish players with
// teams, and 3 Survival survivors, compose on the retail content and agree
// on every slot (§16.6).
func TestOnlineRoomCompositionRetail(t *testing.T) {
	cat, fs := retailcat.Shared(t)
	cs := &contentSet{fs: fs, unmappedMount: fs, profile: "retail", limits: content.RetailLimits()}
	mutators, restrictions := onlineTestSelection(t)
	records, err := onlineMatchRestrictions(restrictions, cat)
	if err != nil {
		t.Fatal(err)
	}
	frozen := onlineCreationFrozen(cs, [2]uint32{29, 31}, mutators, restrictions, records, nil)
	tenMap := ""
	for _, name := range []string{"ashap plateau", "the pass", "seven islands", "comet catcher"} {
		if n, err := onlineMapCapacity(cat, name); err == nil && n >= 10 {
			tenMap = name
			break
		}
	}
	for _, c := range []struct {
		name     string
		mapName  string
		survival bool
		teams    []uint8
	}{
		{"2", "ashap plateau", false, []uint8{0, 0}},
		{"4", "ashap plateau", false, []uint8{1, 1, 2, 2}},
		{"10", tenMap, false, []uint8{1, 2, 3, 4, 5, 1, 2, 3, 4, 5}},
		{"survival-3", "ashap plateau", true, []uint8{0, 0, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.mapName == "" {
				t.Skip("no retail map seats ten players")
			}
			settings := onlineSettings{survival: c.survival, mapName: c.mapName, location: 1, commanderDeath: 1}
			seats := make([]session.OnlineSeat, len(c.teams))
			for i, team := range c.teams {
				seats[i] = session.OnlineSeat{Team: team, Side: uint8(i % 2), Color: uint8(i * 3 % relay.HostedColors)}
			}
			config, err := onlineConfig(cs, cat, settings, seats, frozen)
			if err != nil {
				t.Fatal(err)
			}
			for i, seat := range seats {
				if got := config.Request().Seats[i].Color; got != seat.Color {
					t.Fatalf("player %d's colour %d, chose %d", i+1, got, seat.Color)
				}
			}
			var identity [32]byte
			for slot := range seats {
				sess, _, id, err := composeOnlineMatch(cs, cat, config, uint8(slot))
				if err != nil {
					t.Fatal(err)
				}
				if slot == 0 {
					identity = onlineIdentityDigest(id)
				} else if onlineIdentityDigest(id) != identity || sess.LocalOwner != uint8(slot) {
					t.Fatalf("slot %d differs", slot)
				}
			}
		})
	}
}

// TestOnlineScreenCapture renders the online screen, lobbies and the network
// overlay to PNGs for review. A review diagnostic: it runs only when
// NANOLATHE_ONLINE_CAPTURE names an output directory.
func TestOnlineScreenCapture(t *testing.T) {
	out := os.Getenv("NANOLATHE_ONLINE_CAPTURE")
	if out == "" {
		t.Skip("NANOLATHE_ONLINE_CAPTURE is unset")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	opts := Options{Root: testsupport.RetailRoot(t), Seed: -1}
	cs, err := openContent(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	opts.Root, opts.Roots = cs.root, cs.roots
	shell := onlineRetailShell(t, cs, opts)
	cl, err := client.New(client.Options{Buffer: &frame.Buffer{}, Width: retailScreenW, Height: retailScreenH})
	if err != nil {
		t.Fatal(err)
	}
	saved := clPtr
	clPtr = cl
	defer func() { clPtr = saved }()
	if shell.assets != nil && shell.assets.pal != nil {
		cl.SetPalette(shell.assets.pal)
	}
	if shell.font != nil {
		cl.SetFNT(shell.font)
	}
	cl.SetUIStage(gameShellUIStage{shell: shell})
	prefix := os.Getenv("NANOLATHE_ONLINE_CAPTURE_PREFIX")
	capture := func(name string) {
		img := cl.ComposeFrame()
		f, err := os.Create(filepath.Join(out, prefix+name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}
	shell.openMenu(modeMenuMain)
	shell.opts.Mutators, _ = onlineTestSelection(t)
	if err := shell.openOnlineScreen(); err != nil {
		t.Fatal(err)
	}
	capture("chooser")
	shell.activateGadget("JOIN")
	capture("code")
	shell.online.panel.SetText("ADDRESS", "k7m-2qx")
	shell.syncOnlineCodeField()
	shell.online.status = onlineRefusalText(errors.New("nanolathe: hosted relay rejected: logical path room, providers searched [hosted transport], expected an existing invitation"))
	shell.refreshOnlinePanel()
	capture("code-error")
	shell.activateGadget("PREV")
	shell.activateGadget("SERVER")
	capture("server")
	shell.activateGadget("PREV")
	shell.online.status = "Opening a room on relay.nanolathe.gg..."
	shell.online.phase = onlineConnecting
	shell.refreshOnlinePanel()
	capture("chooser-connecting")
	shell.online.phase, shell.online.status = onlineIdle, ""
	// A four-player skirmish lobby: the host, two teams, both sides.
	fake := newFakeOnlineLobby(1, 0, 1, 2, 3)
	fake.code = "K7M2QX"
	copy(fake.state.Seats[:], []relay.HostedSeatState{{Present: true, Team: 1, Ready: true}, {Present: true, Team: 1, Side: 1, Color: 3}, {Present: true, Team: 2, Side: 1, Ready: true, Color: 1}, {Present: true, Team: 2, Color: 5}})
	cat, err := cs.compileCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := onlineConfig(cs, cat, onlineSettingsFromSetup(shell.setup, session.ModernRuleSetName), onlinePlaceholderSeats(nil), onlineCreationFrozen(cs, [2]uint32{1, 2}, shell.opts.Mutators, content.Restrictions{}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	shell.openOnlineLobby(fake, cat, base, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.pollOnline()
	capture("lobby-teams")
	r := &shell.online.room
	r.prepared, r.ready = &onlinePrepared{key: r.key()}, true
	fake.state.Seats[1].Ready, fake.state.Seats[3].Ready = true, true
	shell.pollOnline()
	capture("lobby-ready")
	fake.state.Mismatch = true
	shell.pollOnline()
	capture("lobby-mismatch")
	// The host's Survival lobby.
	shell.leaveOnlineLobby("")
	hostLobby := newFakeOnlineLobby(0, 0, 1, 2)
	hostLobby.code = "K7M2QX"
	shell.openOnlineLobby(hostLobby, cat, base, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.online.room.settings.survival, shell.online.room.settings.pace = true, 1
	shell.pollOnline()
	shell.refreshOnlineLobby()
	capture("lobby-survival")
	shell.leaveOnlineLobby("")
	// The host's computers: a Modern AI on team 1 and a Classic AI on Hard
	// on team 2 beside two players, with the Add computer row after them.
	computerLobby := newFakeOnlineLobby(0, 0, 1)
	computerLobby.code = "K7M2QX"
	computerLobby.state.Seats[0].Team, computerLobby.state.Seats[1].Team, computerLobby.state.Seats[1].Side = 1, 2, 1
	shell.openOnlineLobby(computerLobby, cat, base, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.pollOnline()
	shell.online.room.capacity = 4
	for _, name := range []string{"Player2", "Allies2", "Player3", "Player3", "Allies3", "Allies3", "Energy3", "Side3"} {
		shell.activateGadget(name)
	}
	if r := &shell.online.room; len(r.settings.computers) != 2 || r.notice != "" {
		t.Fatalf("capture computers %+v: %q", r.settings.computers, r.notice)
	}
	computerLobby.state.Seats[1].Ready = true
	shell.pollOnline()
	shell.refreshOnlineLobby()
	capture("lobby-computers-host")
	// The hover help of the Classic AI's name and of its difficulty.
	cl.Input().Mouse.SetPosition(100, 148)
	capture("lobby-computers-host-help-name")
	cl.Input().Mouse.SetPosition(358, 148)
	capture("lobby-computers-host-help-difficulty")
	cl.Input().Mouse.SetPosition(0, 0)
	// The same room as the guest sees it.
	computerBase := shell.online.room.base
	shell.leaveOnlineLobby("")
	guestLobby := newFakeOnlineLobby(1, 0, 1)
	guestLobby.code = "K7M2QX"
	guestLobby.state.Seats = computerLobby.state.Seats
	guestLobby.state.Seats[0].Ready = true
	shell.openOnlineLobby(guestLobby, cat, computerBase, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.pollOnline()
	capture("lobby-computers-guest")
	shell.leaveOnlineLobby("")
	// A full room: two players and eight computers on a ten-player map.
	fullLobby := newFakeOnlineLobby(0, 0, 1)
	fullLobby.code = "K7M2QX"
	shell.openOnlineLobby(fullLobby, cat, base, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.pollOnline()
	shell.online.room.capacity = 10
	for row := 2; row < 10; row++ {
		shell.activateGadget("Player" + strconv.Itoa(row))
		if row%2 == 1 {
			shell.activateGadget("Player" + strconv.Itoa(row))
		}
	}
	if r := &shell.online.room; len(r.settings.computers) != 8 || r.notice != "" {
		t.Fatalf("full room computers %d: %q", len(r.settings.computers), r.notice)
	}
	capture("lobby-computers-full")
	shell.leaveOnlineLobby("")
	// Survival: one computer survivor beside two players.
	survivalLobby := newFakeOnlineLobby(0, 0, 1)
	survivalLobby.code = "K7M2QX"
	shell.openOnlineLobby(survivalLobby, cat, base, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.pollOnline()
	shell.activateGadget(lobbyGameType)
	shell.activateGadget("Player2")
	if r := &shell.online.room; !r.settings.survival || len(r.settings.computers) != 1 || r.notice != "" {
		t.Fatalf("Survival computers %+v: %q", r.settings.computers, r.notice)
	}
	capture("lobby-computers-survival")
	shell.leaveOnlineLobby("")
}

// TestOnlineRulesNamesChatCapture renders the chooser's Name control, the
// Rules control in each stage for the host and a guest, long names and the
// lobby chat to PNGs for review. A review diagnostic: it runs only when
// NANOLATHE_ONLINE_CAPTURE names an output directory.
func TestOnlineRulesNamesChatCapture(t *testing.T) {
	out := os.Getenv("NANOLATHE_ONLINE_CAPTURE")
	if out == "" {
		t.Skip("NANOLATHE_ONLINE_CAPTURE is unset")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	opts := Options{Root: testsupport.RetailRoot(t), Seed: -1}
	cs, err := openContent(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	opts.Root, opts.Roots = cs.root, cs.roots
	shell := onlineRetailShell(t, cs, opts)
	cl, err := client.New(client.Options{Buffer: &frame.Buffer{}, Width: retailScreenW, Height: retailScreenH})
	if err != nil {
		t.Fatal(err)
	}
	saved := clPtr
	clPtr = cl
	defer func() { clPtr = saved }()
	if shell.assets != nil && shell.assets.pal != nil {
		cl.SetPalette(shell.assets.pal)
	}
	if shell.font != nil {
		cl.SetFNT(shell.font)
	}
	cl.SetUIStage(gameShellUIStage{shell: shell})
	prefix := os.Getenv("NANOLATHE_ONLINE_CAPTURE_PREFIX")
	capture := func(name string) {
		img := cl.ComposeFrame()
		f, err := os.Create(filepath.Join(out, prefix+name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}
	shell.openMenu(modeMenuMain)
	if err := shell.openOnlineScreen(); err != nil {
		t.Fatal(err)
	}
	capture("names-chooser-none")
	shell.activateGadget("NAME")
	shell.online.panel.SetText("ADDRESS", "Big<Bad>")
	shell.activateGadget("OK")
	capture("names-popup-refused")
	shell.online.panel.SetText("ADDRESS", "Daniel")
	shell.activateGadget("OK")
	shell.onlineServer = "ws://127.0.0.1:39555/relay"
	shell.refreshOnlinePanel()
	capture("names-chooser-named")
	shell.onlineServer = ""
	cat, err := cs.compileCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := onlineConfig(cs, cat, onlineSettingsFromSetup(shell.setup, session.ModernRuleSetName), onlinePlaceholderSeats(nil), onlineCreationFrozen(cs, [2]uint32{1, 2}, shell.opts.Mutators, content.Restrictions{}, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	// The host with three named players, one with a sixteen-character name,
	// cycling the rules through every stage.
	host := newFakeOnlineLobby(0, 0, 1, 2)
	host.code = "K7M2QX"
	for i, name := range []string{"Daniel", "Commander Keen99", "Ann"} {
		host.state.Seats[i].Name, host.state.Seats[i].Chat = name, true
	}
	host.state.Seats[1].Team, host.state.Seats[2].Team = 1, 1
	shell.openOnlineLobby(host, cat, base, "wss://relay.nanolathe.gg/relay", nil, nil)
	shell.pollOnline()
	capture("rules-host-modern")
	shell.activateGadget(lobbyRules)
	shell.pollOnline()
	capture("rules-host-strict")
	shell.activateGadget(lobbyRules)
	shell.pollOnline()
	capture("rules-host-community")
	cl.Input().Mouse.SetPosition(360, 316)
	capture("rules-host-community-help")
	cl.Input().Mouse.SetPosition(0, 0)
	// Two computers, then Strict 3.1 is refused.
	shell.online.room.capacity = 6
	shell.activateGadget("Player3")
	shell.activateGadget("Player4")
	shell.activateGadget(lobbyRules)
	shell.activateGadget(lobbyRules)
	shell.pollOnline()
	capture("rules-host-strict-refused")
	// The chat: lines from the others, one of this player's, and a refusal.
	host.inbox = append(host.inbox,
		relay.HostedChatLine{Seat: 1, Text: "hi all, ready when you are"},
		relay.HostedChatLine{Seat: 2, Text: "can we play Survival on this map instead? the waves are fun with three"},
	)
	shell.pollOnline()
	key := func(token input.Token) {
		cl.Input().EnqueueToken(token)
		shell.pollOnline()
		shell.menuInput(cl)
	}
	enter := input.Token{Kind: input.TokenEdit, Key: input.KeyEnter}
	typeText := func(text string) {
		for _, r := range text {
			key(input.Token{Kind: input.TokenText, Rune: r})
		}
	}
	key(enter)
	typeText("sure, one minute")
	key(enter)
	shell.pollOnline()
	capture("chat-lines")
	key(enter)
	typeText("switching to Survival now, everyone ready up")
	shell.pollOnline()
	capture("chat-typing")
	host.chatErr = relay.ErrHostedChatRate
	key(enter)
	shell.pollOnline()
	capture("chat-rate-refused")
	key(input.Token{Kind: input.TokenEdit, Key: input.KeyEscape})
	shell.pollOnline()
	if shell.online == nil || shell.online.room.chat.editing || shell.online.room.panel.TextOf(lobbyChatLine) != "" {
		t.Fatal("Escape did not drop the chat line, or left the room")
	}
	capture("chat-dropped")
	shell.leaveOnlineLobby("")
	// The same room as a guest sees it, read-only, under Community 3.9.
	settings := onlineSettingsFromSetup(shell.setup, session.CommunityRuleSetName)
	community, err := onlineConfig(cs, cat, settings, onlinePlaceholderSeats(nil), onlineFrozenOf(cs, base.Request()))
	if err != nil {
		t.Fatal(err)
	}
	guest := newFakeOnlineLobby(1, 0, 1, 2)
	guest.code = "K7M2QX"
	for i, name := range []string{"Daniel", "Commander Keen99", "Ann"} {
		guest.state.Seats[i].Name, guest.state.Seats[i].Chat = name, true
	}
	guest.state.Seats[0].Ready = true
	shell.openOnlineLobby(guest, cat, community, "wss://relay.nanolathe.gg/relay", nil, nil)
	guest.inbox = append(guest.inbox, relay.HostedChatLine{Seat: 0, Text: "welcome! Community rules today"})
	shell.pollOnline()
	capture("rules-guest-community")
	cl.Input().Mouse.SetPosition(360, 316)
	capture("rules-guest-community-help")
	cl.Input().Mouse.SetPosition(100, 108)
	capture("names-guest-long-help")
	cl.Input().Mouse.SetPosition(0, 0)
	shell.leaveOnlineLobby("")
}

// Two clients through a real local relay with the modern window's
// asynchronous simulation: each host step joins the pump the previous step
// launched, takes input, and launches the next, and one seat composes a frame
// while its pump runs, as a window's Draw does. Both replicas reach the same
// tick in agreement, with an order from each seat on the way.
func TestOnlineLobbyTwoClientsAsyncRetail(t *testing.T) {
	shells := onlineRetailRoom(t, 2, false, []uint8{0, 0})
	clients := make([]*client.Client, len(shells))
	for i, g := range shells {
		cl, err := client.New(client.Options{Buffer: g.battle.sess.Snapshot, Width: retailScreenW, Height: retailScreenH})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cl.Close() })
		installBattleClient(cl, g.battle)
		cl.PrepareBattlePresentation()
		cl.SetAsyncSimulation(true)
		g.battle.cl = cl
		clients[i] = cl
	}
	t.Cleanup(func() {
		for i, g := range shells {
			g.battle.stopSimulation(clients[i])
		}
	})
	const ticks = 240
	ordered := false
	end := time.Now().Add(60 * time.Second)
	for {
		done := true
		for i, g := range shells {
			b, cl := g.battle, clients[i]
			b.joinSimulation(cl)
			b.syncSimulationMode(cl)
			if b.sim == nil {
				t.Fatal("online battle stepped on the game goroutine")
			}
			b.pumpLocalMultiplayer(cl)
			if mp := b.multiplayer; mp == nil || mp.failure != nil {
				t.Fatalf("multiplayer stopped: %v", mp.failure)
			}
			if !ordered && b.sess.Clock.GlobalTick >= 60 {
				for _, u := range b.sess.Units.IterSliced() {
					if u.Alive && u.Owner == b.sess.LocalOwner {
						if _, err := b.submitLocalMultiplayer(session.HumanCommand{Kind: session.HumanStop, Stop: session.HumanStopCommand{Handles: []pool.Handle{u.Handle}}}); err != nil {
							t.Fatal(err)
						}
						break
					}
				}
				ordered = i == len(shells)-1
			}
			b.launchSimulation(cl)
			if i == 0 {
				_ = cl.ComposeFrame()
			}
			done = done && b.sess != nil && b.sim != nil && b.sim.observedValid && b.sim.observedTick >= ticks
		}
		if done {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("ticks %d of %d", shells[0].battle.sim.observedTick, ticks)
		}
		time.Sleep(2 * time.Millisecond)
	}
	for i, g := range shells {
		g.battle.stopSimulation(clients[i])
	}
	// Each replica stops wherever its last pump left it; compare at the same
	// tick by pumping the one behind on this goroutine.
	for range 1000 {
		a, b := shells[0].battle.sess.Clock.GlobalTick, shells[1].battle.sess.Clock.GlobalTick
		if a == b {
			break
		}
		behind := shells[0]
		if b < a {
			behind = shells[1]
		}
		behind.battle.pumpMultiplayerTicks(nil)
		time.Sleep(2 * time.Millisecond)
	}
	a, b := shells[0].battle.sess, shells[1].battle.sess
	if a.Clock.GlobalTick != b.Clock.GlobalTick || a.UnitStateChecksum() != b.UnitStateChecksum() {
		t.Fatalf("replicas disagree: ticks %d/%d", a.Clock.GlobalTick, b.Clock.GlobalTick)
	}
}
