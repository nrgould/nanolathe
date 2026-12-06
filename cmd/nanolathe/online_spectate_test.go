package main

import (
	"strings"
	"testing"

	"github.com/nanolathe-gg/nanolathe/internal/replay"
	"github.com/nanolathe-gg/nanolathe/internal/session"
)

// A spectator's lobby (DESIGN_MULTIPLAYER §16.9) offers no Ready, says the
// player is watching, and sends no chat.
func TestOnlineSpectatorLobby(t *testing.T) {
	useOnlineSessionSeams(t, 4)
	g := onlineTestShell(t)
	fake := newFakeOnlineLobby(255, 0, 1)
	openTestLobby(t, g, fake, onlineTestCatalog())
	r := &g.online.room
	p := r.panel
	if !r.spectating() || !greyed(p, lobbyReady) || lobbyText(g, lobbyReady) != "Spectating" {
		t.Fatalf("spectator lobby: spectating %v, ready %q", r.spectating(), lobbyText(g, lobbyReady))
	}
	if !strings.Contains(lobbyText(g, lobbyStatus), "You are spectating") {
		t.Fatalf("spectator status %q", lobbyText(g, lobbyStatus))
	}
	g.activateGadget(lobbyReady)
	if len(fake.readies) != 0 {
		t.Fatal("a spectator sent Ready")
	}
	g.sendOnlineChat("hello")
	if len(fake.chats) != 0 || !strings.Contains(strings.Join(r.chat.lines, "\n"), onlineChatSpectatorText) {
		t.Fatalf("spectator chat: sent %v", fake.chats)
	}
	// The players' readiness starts the spectator's own composition, at
	// slot 0, without a Ready of its own.
	fake.state.Seats[0].Ready, fake.state.Seats[1].Ready = true, true
	g.pollOnline()
	if r.readyJob == nil {
		t.Fatal("a ready room did not start the spectator's composition")
	}
	if len(fake.readies) != 0 {
		t.Fatal("composing sent Ready")
	}
}

// Spectate on the chooser joins the code as a spectator.
func TestOnlineChooserSpectates(t *testing.T) {
	useOnlineTestRelay(t, &fakeOnlineRelay{})
	useOnlineSessionSeams(t, 0)
	useOnlineTestModCatalogue(t, nil)
	g := onlineTestShell(t)
	g.onlineServer = "relay.example.test"
	if err := g.openOnlineScreen(); err != nil {
		t.Fatal(err)
	}
	g.activateGadget("SPECTATE")
	if !g.online.spectate || g.online.view != onlineCodeEntry || g.online.panel.TextOf("OK") != "Spectate" {
		t.Fatalf("spectate entry: spectate %v view %d ok %q", g.online.spectate, g.online.view, g.online.panel.TextOf("OK"))
	}
	g.activateGadget("PREV")
	g.activateGadget("JOIN")
	if g.online.spectate {
		t.Fatal("Join kept the spectate choice")
	}
}

// A spectator's views are a playback's: every player and computer in seat
// order, then the full map, starting at the seat it composes as; the view
// key wraps through them.
func TestSpectatorSeatViews(t *testing.T) {
	seats := []replay.Seat{
		{Name: "ann", Role: session.MatchRoleHuman},
		{Role: session.MatchRoleComputer},
		{Name: "bob", Role: session.MatchRoleHuman},
	}
	v := newSeatViews(seats, 0)
	var labels []string
	for _, p := range v.Perspectives() {
		labels = append(labels, p.Label)
	}
	if got := strings.Join(labels, ","); got != "ann,Player 2 (computer),bob,Full map" {
		t.Fatalf("views %q", got)
	}
	if p, ok := v.current(); !ok || p.Seat != 0 || p.FullMap {
		t.Fatalf("first view %+v %v", p, ok)
	}
	for range len(labels) {
		v.next()
	}
	if v.Perspective() != 0 || !v.viewChanged {
		t.Fatalf("the view key did not wrap: %d %v", v.Perspective(), v.viewChanged)
	}
}
