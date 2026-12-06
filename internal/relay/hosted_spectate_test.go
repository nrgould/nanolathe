package relay

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func spectateTest(address, room string) (*HostedLobby, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return SpectateHostedRoom(ctx, address, room, localTestHello(1), HostedDialOptions{InsecureLoopback: true})
}

// A spectator (DESIGN_MULTIPLAYER §16.9) joins a lobby without a seat, learns
// the configuration and the players' state, and once Started reads the same
// grants and speed notes the players read. It sends nothing, and the players'
// lobby never shows it.
func TestHostedSpectatorFollowsLobbyAndStream(t *testing.T) {
	s := listenHostedTest(t, HostedConfig{InsecureLoopback: true}, hostedDefaultTimeouts)
	options := HostedDialOptions{InsecureLoopback: true}
	config := []byte("spectated room")
	host := openLobbyTest(t, s.Addr(), "", 0, config, options)
	joiner := openLobbyTest(t, s.Addr(), host.Code(), 1, nil, options)
	awaitLobby(t, host, "the joiner", present(true))
	before, _ := host.State()

	spectator, err := spectateTest(s.Addr(), host.Code())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spectator.Close() })
	if spectator.Seat() != hostedAnySeat {
		t.Fatalf("spectator seat %d, want none", spectator.Seat())
	}
	awaitLobby(t, spectator, "the players", present(true))
	if !bytes.Equal(spectator.Configuration(), config) {
		t.Fatalf("spectator configuration %q, want %q", spectator.Configuration(), config)
	}
	if err := spectator.SetReady(true, [32]byte{}, [32]byte{}); !errors.Is(err, ErrHostedSpectator) {
		t.Fatalf("spectator ready: %v, want ErrHostedSpectator", err)
	}
	if after, _ := host.State(); after.Size != before.Size || after.Seats != before.Seats {
		t.Fatalf("a spectator changed the players' lobby: %+v -> %+v", before, after)
	}

	readyAll(t, host, host, joiner)
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	for _, l := range []*HostedLobby{host, joiner, spectator} {
		awaitLobby(t, l, "Started", func(s HostedLobbyState, err error) bool { return err == nil && s.Started })
	}
	if st, _ := spectator.State(); st.Slot != 0 {
		t.Fatalf("spectator composes as slot %d, want 0", st.Slot)
	}
	battles := [2]*LocalClient{openingBattleTest(t, host), openingBattleTest(t, joiner)}
	watch := openingBattleTest(t, spectator)
	if battles[0] == nil || battles[1] == nil || watch == nil || !watch.Spectator() {
		t.Fatal("started lobby did not hand over its connections")
	}
	for _, c := range append(battles[:], watch) {
		_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	}
	if err := watch.RequestSpeed(HostedMaxSpeed); !errors.Is(err, ErrHostedSpectator) {
		t.Fatalf("spectator speed request: %v, want ErrHostedSpectator", err)
	}
	// A speed request waits until the opening has passed, as the seats' does.
	for i := range 6 {
		if i == 1 {
			if err := battles[1].RequestSpeed(HostedMaxSpeed); err != nil {
				t.Fatal(err)
			}
		}
		g := readLocalPair(t, battles)
		w, err := watch.ReadGrant()
		if err != nil {
			t.Fatal(err)
		}
		if w.Tick != g.Tick || w.Position != g.Position || len(w.Commands) != len(g.Commands) {
			t.Fatalf("spectator grant %+v, players %+v", w, g)
		}
	}
	if n, ok := watch.TakeSpeedNote(); !ok || n.Seat != 1 || n.Speed != HostedMaxSpeed {
		t.Fatalf("spectator speed note %+v %v, want seat 1 at speed 20", n, ok)
	}

	// Done reaches the spectator as it reaches the players.
	for _, c := range battles {
		_ = c.Close()
	}
	if err := hostedReadError(t, watch); err == nil {
		t.Fatal("spectator read past the room's end")
	}
	_ = watch.Close()
	awaitHostedCapacity(t, s, 0, 0)
}

// A spectator that sends a frame is dropped alone: the players' stream keeps
// running.
func TestHostedSpectatorFrameDropsOnlyIt(t *testing.T) {
	s := listenHostedTest(t, HostedConfig{InsecureLoopback: true}, hostedDefaultTimeouts)
	clients, code := hostedPairInLobby(t, s)
	spectator, err := spectateTest(s.Addr(), code)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spectator.Close() })
	awaitLobby(t, spectator, "the players", present(true))
	// Bypass the client's refusal to write the frame a spectator must not send.
	if err := writeLocalFrame(spectator.client.conn, []byte{hostedReadyMessage, 0}); err != nil {
		t.Fatal(err)
	}
	_, err = awaitLobby(t, spectator, "its removal", func(_ HostedLobbyState, err error) bool { return err != nil })
	if err == nil {
		t.Fatal("spectator survived a frame")
	}
	readyAll(t, clients[0], clients[0], clients[1])
	if err := clients[0].Start(); err != nil {
		t.Fatal(err)
	}
	battles := [2]*LocalClient{}
	for i, l := range clients {
		awaitLobby(t, l, "Started", func(s HostedLobbyState, err error) bool { return err == nil && s.Started })
		battles[i] = openingBattleTest(t, l)
		_ = battles[i].conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	}
	if g := readLocalPair(t, battles); g.Tick != 1 {
		t.Fatalf("first grant after a dropped spectator: %+v", g)
	}
}

// Spectators join only a lobby, at most HostedMaxSpectators of them, and
// never a room that starts itself.
func TestHostedSpectatorRefusals(t *testing.T) {
	s := listenHostedTest(t, HostedConfig{InsecureLoopback: true}, hostedDefaultTimeouts)
	clients, code := hostedPairInLobby(t, s)
	for i := range HostedMaxSpectators {
		l, err := spectateTest(s.Addr(), code)
		if err != nil {
			t.Fatalf("spectator %d: %v", i, err)
		}
		t.Cleanup(func() { _ = l.Close() })
	}
	if l, err := spectateTest(s.Addr(), code); err == nil {
		_ = l.Close()
		t.Fatalf("spectator %d was admitted", HostedMaxSpectators+1)
	}

	readyAll(t, clients[0], clients[0], clients[1])
	if err := clients[0].Start(); err != nil {
		t.Fatal(err)
	}
	awaitLobby(t, clients[0], "Started", func(s HostedLobbyState, err error) bool { return err == nil && s.Started })
	other := listenHostedTest(t, HostedConfig{InsecureLoopback: true}, hostedDefaultTimeouts)
	late, lateCode := hostedPairInLobby(t, other)
	readyAll(t, late[0], late[0], late[1])
	if err := late[0].Start(); err != nil {
		t.Fatal(err)
	}
	awaitLobby(t, late[0], "Started", func(s HostedLobbyState, err error) bool { return err == nil && s.Started })
	if l, err := spectateTest(other.Addr(), lateCode); err == nil {
		_ = l.Close()
		t.Fatal("a spectator joined a started room")
	}

	// A room without a lobby (DialHosted) starts itself, so it has no lobby
	// to spectate even before its second seat arrives.
	_, auto := dialHostedTest(t, s, "", 0)
	if l, err := spectateTest(s.Addr(), auto); err == nil {
		_ = l.Close()
		t.Fatal("a spectator joined a self-starting room")
	}
}

// A spectating hello is version 9's and only a joiner's.
func TestHostedSpectateHelloVersion(t *testing.T) {
	h := localTestHello(hostedAnySeat)
	code := strings.Repeat(string(hostedCodeAlphabet[0]), hostedCodeLength)
	if _, err := encodeHostedHelloVersion(hostedSpeedVersion-1, code, hostedSpectate, 0, h, nil, ""); err == nil {
		t.Fatal("version 8 encoded a spectating hello")
	}
	if _, err := encodeHostedHelloVersion(hostedVersion, "", hostedSpectate, 2, localTestHello(0), []byte("c"), ""); err == nil {
		t.Fatal("a creator encoded a spectating hello")
	}
	body, err := encodeHostedHelloVersion(hostedVersion, code, hostedSpectate, 0, h, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decodeHostedHello(body); err != nil || got.flags != hostedSpectate {
		t.Fatalf("decoded spectating hello %+v %v", got, err)
	}
}

func hostedPairInLobby(t *testing.T, s *HostedServer) ([2]*HostedLobby, string) {
	t.Helper()
	options := HostedDialOptions{InsecureLoopback: true}
	host := openLobbyTest(t, s.Addr(), "", 0, []byte("lobby"), options)
	joiner := openLobbyTest(t, s.Addr(), host.Code(), 1, nil, options)
	awaitLobby(t, host, "the joiner", present(true))
	return [2]*HostedLobby{host, joiner}, host.Code()
}
