package main

// The online screen's work: Create, Join, Ready and the battle Start enters
// (DESIGN_MULTIPLAYER §16.6.2). Compiling, composing, rehearsing and every
// network call that can wait run on a job goroutine; the game goroutine polls
// the jobs and the lobby's never-blocking state from the shell's step.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nanolathe-gg/nanolathe/internal/client"
	"github.com/nanolathe-gg/nanolathe/internal/content"
	"github.com/nanolathe-gg/nanolathe/internal/lockstep"
	"github.com/nanolathe-gg/nanolathe/internal/modfetch"
	"github.com/nanolathe-gg/nanolathe/internal/netproto"
	"github.com/nanolathe-gg/nanolathe/internal/platform/ebitenapp"
	"github.com/nanolathe-gg/nanolathe/internal/relay"
	"github.com/nanolathe-gg/nanolathe/internal/replay"
	"github.com/nanolathe-gg/nanolathe/internal/session"
	"github.com/nanolathe-gg/nanolathe/internal/settings"
)

// onlineRelay is the hosted relay as the online screen uses it. Tests
// substitute a fake; production uses the relay package.
type onlineRelay interface {
	Describe(ctx context.Context, address, room string, options relay.HostedDialOptions) (relay.HostedRoomDescription, error)
	Open(ctx context.Context, address, room string, hello relay.LocalHello, config []byte, size int, options relay.HostedDialOptions) (onlineLobby, error)
	// Spectate joins room's lobby as a spectator, with no seat (§16.9).
	Spectate(ctx context.Context, address, room string, hello relay.LocalHello, options relay.HostedDialOptions) (onlineLobby, error)
}

// onlineLobby is one seat's room before Start (relay.HostedLobby).
type onlineLobby interface {
	Code() string
	Seat() uint8
	State() (relay.HostedLobbyState, error)
	Configuration() []byte
	SetConfiguration(config []byte) error
	SetTeam(team uint8) error
	SetSide(side uint8) error
	// SetColor chooses this seat's player colour, 0..relay.HostedColors-1.
	// A colour another present seat holds, or any change while ready,
	// changes nothing; otherwise every seat's ready clears.
	SetColor(color uint8) error
	// SetReady reports readiness with this seat's configuration-identity and
	// rehearsal digests; not ready carries zero digests (§16.6.1, §16.7).
	SetReady(ready bool, identity, rehearsal [32]byte) error
	Start() error
	// SendChat sends a chat line to the seats recipients names, bit n naming
	// seat n (relay.HostedLobby.SendChat); relay.ErrHostedChatRate refuses a
	// line beyond the sender's rate.
	SendChat(recipients uint16, text string) error
	// DrainChat appends the lines received since the last call. The battle
	// client Battle returns shares the inbox, so a line the lobby has not
	// drained when the room starts reaches the battle.
	DrainChat(dst []relay.HostedChatLine) []relay.HostedChatLine
	// Battle is the grant stream once Started, nil before.
	Battle() lockstep.Client
	Close() error
}

type hostedOnlineRelay struct{}

func (hostedOnlineRelay) Describe(ctx context.Context, address, room string, options relay.HostedDialOptions) (relay.HostedRoomDescription, error) {
	return relay.DescribeHostedRoom(ctx, address, room, options)
}

func (hostedOnlineRelay) Open(ctx context.Context, address, room string, hello relay.LocalHello, config []byte, size int, options relay.HostedDialOptions) (onlineLobby, error) {
	l, err := relay.OpenHostedLobby(ctx, address, room, hello, config, size, options)
	if err != nil {
		return nil, err
	}
	return hostedOnlineLobby{l}, nil
}

func (hostedOnlineRelay) Spectate(ctx context.Context, address, room string, hello relay.LocalHello, options relay.HostedDialOptions) (onlineLobby, error) {
	l, err := relay.SpectateHostedRoom(ctx, address, room, hello, options)
	if err != nil {
		return nil, err
	}
	return hostedOnlineLobby{l}, nil
}

type hostedOnlineLobby struct{ *relay.HostedLobby }

// Battle keeps a nil client a nil interface.
func (l hostedOnlineLobby) Battle() lockstep.Client {
	if c := l.HostedLobby.Battle(); c != nil {
		return c
	}
	return nil
}

var onlineRelayService onlineRelay = hostedOnlineRelay{}

// rehearsalDigest runs the pre-start rehearsal on the frozen inputs and
// configuration a seat composed its match from (DESIGN_MULTIPLAYER §16.7).
// Tests substitute one.
var rehearsalDigest = session.RehearsalDigest

// onlineClipboardWrite is the host clipboard's write; tests substitute one so
// they never replace the player's clipboard.
var onlineClipboardWrite = ebitenapp.WriteHostClipboard

// Network waits are host bounds, not simulation inputs.
const (
	onlineDescribeTimeout = 10 * time.Second
	onlineOpenTimeout     = 15 * time.Second
)

// onlineWork counts running jobs. A content reload waits for them before it
// closes the content they read.
var onlineWork sync.WaitGroup

type onlineJob struct {
	cancel context.CancelFunc
	done   chan onlineJobResult
}

// onlineRoom is a room the player is joining: where it is and the base
// configuration the relay described.
type onlineRoom struct {
	address string
	options relay.HostedDialOptions
	code    string
	config  []byte
	// spectate joins without a seat (§16.9).
	spectate bool
}

type onlineJobResult struct {
	described *onlineRoom // a Describe that succeeded
	// An opened room: its lobby, the catalog compiled for it, its base
	// configuration and its server.
	lobby   onlineLobby
	cat     *content.Catalog
	base    session.EffectiveMatchConfig
	address string
	// archives are this install's base archives, hashed on the job's
	// goroutine for the room content (§16.8), and known the official
	// add-ons it can name.
	archives []localArchive
	known    []knownAddon
	// modEntry is the catalogue's copy of the described room's mod, which
	// the join downloads (Q14); refusal is a plain-words reason to stop.
	modEntry *modfetch.Entry
	refusal  string
	err      error
}

func (s *onlineScreen) run(work func(context.Context) onlineJobResult) {
	ctx, cancel := context.WithCancel(context.Background())
	job := &onlineJob{cancel: cancel, done: make(chan onlineJobResult, 1)}
	s.job = job
	onlineWork.Add(1)
	go func() {
		defer onlineWork.Done()
		job.done <- work(ctx)
	}()
}

// cancelJob abandons the running job. A room it opens anyway is closed.
func (s *onlineScreen) cancelJob() {
	job := s.job
	if job == nil {
		return
	}
	s.job = nil
	job.cancel()
	go func() {
		if r := <-job.done; r.lobby != nil {
			_ = r.lobby.Close()
		}
	}()
}

// onlineFail returns the screen to idle with a plain-words reason.
func (g *gameShell) onlineFail(err error) {
	if g.online != nil {
		fmt.Fprintf(os.Stderr, "nanolathe: online: %v\n", err)
		g.onlineIdleStatus(onlineRefusalText(err))
	}
}

func (g *gameShell) onlineIdleStatus(status string) {
	s := g.online
	if s == nil {
		return
	}
	s.phase, s.status = onlineIdle, status
	g.refreshOnlinePanel()
}

// onlineServerChoice is the server the player chose (Server on the
// chooser), or the default.
func (g *gameShell) onlineServerChoice() (string, relay.HostedDialOptions, bool) {
	address, options, err := onlineServerAddress(g.onlineServer)
	if err != nil {
		g.onlineIdleStatus(onlineRefusalText(err) + " Choose Server to change it.")
		return "", options, false
	}
	// The hello carries the player's display name to the room's seats.
	options.Name = g.online.name
	g.online.detail = "Server " + address
	return address, options, true
}

// onlineHello is a lobby hello. The relay compares only the protocol before
// Ready, when the identity digest compares the rest; a joiner asks for any
// seat. The rule name is the room's rule set as the hello knows it — the
// host's choice when it creates the room, the described base's when a seat
// joins — for the hello's encoding.
func onlineHello(seat uint8, rules string) relay.LocalHello {
	return relay.LocalHello{Seat: seat, Identity: netproto.Identity{Protocol: netproto.CommandSchemaVersion, Rules: netproto.RuleIdentity{Name: onlineRulesName(rules)}}}
}

// startOnlineCreate opens a ten-seat room at once with the host's defaults: a
// skirmish on its current skirmish map with its skirmish options, its mod,
// mutators and restrictions, and a fresh seed pair (§16.6).
func (g *gameShell) startOnlineCreate() {
	s := g.online
	if s == nil || s.job != nil || s.phase != onlineIdle {
		return
	}
	address, options, ok := g.onlineServerChoice()
	if !ok {
		return
	}
	if err := onlineContentRefusal(g.cs); err != nil {
		g.onlineFail(err)
		return
	}
	if g.cs.mod != nil && matchModOf(g.cs.mod).Archive == ([32]byte{}) {
		// Configuration field 8 names a mod by its archive digest, which a
		// folder install does not have.
		g.onlineFail(localMultiplayerError("mod", "a mod installed from its archive, with an archive digest to send"))
		return
	}
	if strings.TrimSpace(g.setup.MapName) == "" {
		g.onlineIdleStatus("Choose a skirmish map first.")
		return
	}
	sim, crt, err := drawOnlineSeeds()
	if err != nil {
		g.onlineFail(err)
		return
	}
	settings := onlineSettingsFromSetup(g.setup, onlineRoomRules(g.gameplay, g.cs))
	cs, mutators, restrictions := g.cs, g.opts.Mutators, g.opts.Restrictions
	s.phase, s.status = onlineConnecting, "Opening a room on "+g.onlineServerLabel()+"..."
	s.run(func(ctx context.Context) onlineJobResult {
		archives, err := baseArchives(cs)
		if err != nil {
			return onlineJobResult{err: err}
		}
		known := onlineKnownAddons(ctx, func(known []knownAddon) bool { return hostNeedsAddonCatalogue(archives, known) })
		roomContent, err := onlineRoomContent(cs, archives, known, settings.mapName)
		if err != nil {
			return onlineJobResult{err: err}
		}
		// The lobby's catalog is the host's whole content, every map it can
		// choose included. Field 12's definition IDs index the room's own
		// catalog, the one every seat's battle compiles; a map package adds
		// no unit, so a later map leaves them valid.
		cat, err := cs.compileCatalog(nil)
		if err != nil {
			return onlineJobResult{err: err}
		}
		roomCat, err := roomCatalog(cs, archives, known, roomContent)
		if err != nil {
			return onlineJobResult{err: err}
		}
		records, err := onlineMatchRestrictions(restrictions, roomCat)
		if err != nil {
			return onlineJobResult{err: err}
		}
		frozen := onlineCreationFrozen(cs, [2]uint32{sim, crt}, mutators, restrictions, records, roomContent)
		frozen.room.GeneratedMap = cs.generatedRecipeRecord(settings.mapName)
		base, err := onlineBaseConfig(cs, cat, settings, frozen)
		if err != nil {
			return onlineJobResult{err: err}
		}
		encoded, err := session.EncodeMatchConfig(base)
		if err != nil {
			return onlineJobResult{err: err}
		}
		dial, cancel := context.WithTimeout(ctx, onlineOpenTimeout)
		defer cancel()
		lobby, err := onlineRelayService.Open(dial, address, "", onlineHello(0, settings.rules), encoded, relay.HostedMaxSeats, options)
		if err != nil {
			return onlineJobResult{err: err}
		}
		return onlineJobResult{lobby: lobby, cat: cat, base: base, address: address, archives: archives, known: known}
	})
	g.refreshOnlinePanel()
}

// onlineCodeHint says why a normalized code is not one: the first character
// codes never use, such as O or 1, or else its length.
func onlineCodeHint(code string) string {
	for _, r := range code {
		if !strings.ContainsRune(relay.RoomCodeAlphabet, r) {
			return fmt.Sprintf("Room codes never use %q. Check the code your friend sent.", r)
		}
	}
	return "Room codes are six letters and digits. Check the code your friend sent."
}

// startOnlineJoin asks the relay for the typed room's configuration.
func (g *gameShell) startOnlineJoin() {
	s := g.online
	if s == nil || s.job != nil || s.phase != onlineIdle {
		return
	}
	code, ok := relay.NormalizeRoomCode(s.panel.TextOf("ADDRESS"))
	if !ok {
		g.onlineIdleStatus(onlineCodeHint(code))
		return
	}
	address, options, ok := g.onlineServerChoice()
	if !ok {
		return
	}
	if err := onlineContentRefusal(g.cs); err != nil {
		g.onlineFail(err)
		return
	}
	s.phase, s.status = onlineDescribing, "Looking for game "+code+"..."
	spectate := s.spectate
	s.run(func(ctx context.Context) onlineJobResult {
		ctx, cancel := context.WithTimeout(ctx, onlineDescribeTimeout)
		defer cancel()
		d, err := onlineRelayService.Describe(ctx, address, code, options)
		if err == nil && len(d.Config) == 0 {
			err = localMultiplayerError("room configuration", "the host's configuration")
		}
		if err != nil {
			return onlineJobResult{err: err}
		}
		return onlineJobResult{described: &onlineRoom{address: address, options: options, code: code, config: d.Config, spectate: spectate}}
	})
	g.refreshOnlinePanel()
}

// adoptOnlineRoom checks that this install can play the described room and
// joins it. The room's mod is fixed; one that is installed but not mounted is
// mounted through the ordinary content reload, which resumes the join on the
// new shell (resumeOnlineJoin). The room's map may change until Start, so a
// missing map is reported in the lobby instead.
func (g *gameShell) adoptOnlineRoom(room onlineRoom, remounted bool) {
	s := g.online
	if s == nil {
		return
	}
	base, err := session.DecodeMatchConfig(room.config)
	if err != nil {
		fmt.Fprintf(os.Stderr, "nanolathe: online: %v\n", err)
		g.onlineIdleStatus("This game's settings could not be read. The host may be running a different release.")
		return
	}
	if want := base.Request().Mod; want != matchModOf(g.cs.mod) {
		if remounted {
			g.onlineIdleStatus("This game's mod " + onlineModName(want) + " could not be selected.")
			return
		}
		selector, refusal, fetch := g.onlineModPlan(want)
		if fetch {
			g.startOnlineModFetch(room, want)
			return
		}
		if refusal != "" {
			g.onlineIdleStatus(refusal)
			return
		}
		s.phase, s.status = onlineConnecting, "Loading "+onlineModName(want)+" for this game..."
		g.refreshOnlinePanel()
		pendingContentReload = &contentReloadRequest{
			selector: selector,
			mod:      settings.ModSelection{ID: want.ID, Version: want.Version},
			mutators: g.opts.Mutators,
			online:   &room,
		}
		return
	}
	cs := g.cs
	s.phase = onlineConnecting
	if !remounted {
		s.status = "Joining game " + room.code + "..."
		if room.spectate {
			s.status = "Spectating game " + room.code + "..."
		}
	}
	// The name the player has now, which a content reload carried through.
	options := room.options
	options.Name = s.name
	s.run(func(ctx context.Context) onlineJobResult {
		cat, err := cs.compileCatalog(nil)
		if err != nil {
			return onlineJobResult{err: err}
		}
		archives, err := baseArchives(cs)
		if err != nil {
			return onlineJobResult{err: err}
		}
		// The catalogue is asked only for a listed add-on this seat can
		// neither mount nor name, which it may have to fetch (§16.8).
		known := onlineKnownAddons(ctx, func(known []knownAddon) bool { return roomAddonsUnknown(cs, known, base.Request().RoomContent) })
		dial, cancel := context.WithTimeout(ctx, onlineOpenTimeout)
		defer cancel()
		var lobby onlineLobby
		if room.spectate {
			lobby, err = onlineRelayService.Spectate(dial, room.address, room.code, onlineHello(1, base.Request().RuleName), options)
		} else {
			lobby, err = onlineRelayService.Open(dial, room.address, room.code, onlineHello(1, base.Request().RuleName), nil, 0, options)
		}
		if err != nil {
			return onlineJobResult{err: err}
		}
		return onlineJobResult{lobby: lobby, cat: cat, base: base, address: room.address, archives: archives, known: known}
	})
	g.refreshOnlinePanel()
}

// onlineModPlan is the content reload that mounts want, or why it cannot;
// fetch asks for the catalogue download of a mod this install lacks (Q14).
func (g *gameShell) onlineModPlan(want session.MatchMod) (selector, refusal string, fetch bool) {
	if onlineContentRefusal(g.cs) != nil {
		return "", onlineRefusalText(onlineContentRefusal(g.cs)), false
	}
	name := onlineModName(want)
	if want.ID == "" {
		return "none", "", false
	}
	lib, err := openModLibrary()
	if err != nil {
		return "", "This game needs the mod " + name + ", but the mod library is unavailable.", false
	}
	mod, ok, err := lib.Lookup(want.ID, want.Version)
	if err != nil || !ok {
		return "", "", true
	}
	if sameMod(&mod, g.cs.mod) || want.Archive != ([32]byte{}) && matchModOf(&mod).Archive != want.Archive {
		return "", "This game needs a different copy of " + name + " than the one installed.", false
	}
	if missing := unmetModRequirements(g.cs.baseRoots, mod); len(missing) > 0 {
		return "", "This game needs " + name + ", which needs " + missing[0] + " from the base install.", false
	}
	return modSelectorOf(mod.ID, mod.Version), "", false
}

// resumeOnlineJoin continues a join on the shell a content reload built for
// the room's mod.
func (g *gameShell) resumeOnlineJoin(room onlineRoom) {
	if err := g.openOnlineScreen(); err != nil {
		reportRetailMessageError(g.showRetailMessage(err.Error()))
		return
	}
	s := g.online
	s.spectate = room.spectate
	if err := g.showOnlineView(onlineCodeEntry); err != nil {
		reportRetailMessageError(g.showRetailMessage(err.Error()))
		return
	}
	s.panel.SetText("ADDRESS", room.code)
	s.detail = "Server " + room.address
	mod := "the base game"
	if g.cs.mod != nil {
		mod = g.cs.mod.Name + " " + g.cs.mod.Version
	}
	s.status = "Switched to " + mod + " for this game. Joining..."
	g.adoptOnlineRoom(room, true)
}

// hasSkirmishMap reports whether the census lists name.
func (g *gameShell) hasSkirmishMap(name string) bool {
	for _, m := range g.maps {
		if strings.EqualFold(m, name) {
			return true
		}
	}
	return false
}

// pollOnline takes a finished job and follows the lobby. It runs every shell
// step; nothing in it waits.
func (g *gameShell) pollOnline() {
	s := g.online
	if s == nil {
		return
	}
	if job := s.job; job != nil {
		select {
		case r := <-job.done:
			s.job = nil
			job.cancel()
			g.finishOnlineJob(r)
		default:
		}
	}
	g.syncOnlineCodeField()
	g.pollOnlineModFetch()
	if s = g.online; s != nil && s.phase == onlineInLobby && s.room.lobby != nil {
		g.pollOnlineLobby()
	}
}

func (g *gameShell) finishOnlineJob(r onlineJobResult) {
	switch {
	case r.err != nil:
		g.onlineFail(r.err)
	case r.refusal != "":
		g.onlineIdleStatus(r.refusal)
	case r.modEntry != nil && r.described != nil:
		g.beginOnlineModDownload(*r.described, *r.modEntry)
	case r.described != nil:
		g.adoptOnlineRoom(*r.described, false)
	case r.lobby != nil:
		g.openOnlineLobby(r.lobby, r.cat, r.base, r.address, r.archives, r.known)
	default:
		g.onlineIdleStatus("")
	}
}

// ---------------------------------------------------------------------------
// Ready.

// onlinePrepared is this seat's final configuration, composed and prepared
// for its first grant, with what Ready reports and the room key it was
// composed for.
type onlinePrepared struct {
	sess      *session.Session
	inputs    *content.SimulationInputs
	config    session.EffectiveMatchConfig
	detail    *client.DetailArt
	slot      uint8
	key       onlineRoomKey
	identity  [32]byte
	rehearsal [32]byte
	// parts are the identity's fields, which Ready writes to the log so two
	// seats' logs show which one differs (§16.8).
	parts netproto.Identity
	// roomFS is the room content's overlay the battle was frozen from, nil
	// when it composed from this seat's own content. The battle takes it at
	// Start; a battle never entered closes it (close).
	roomFS io.Closer
}

// close releases a prepared battle that will not be entered.
func (p *onlinePrepared) close() {
	if p != nil && p.roomFS != nil {
		_ = p.roomFS.Close()
		p.roomFS = nil
	}
}

type onlineReadyJob struct {
	cancel context.CancelFunc
	done   chan onlineReadyResult
}

// abandon stops a Ready check nobody will collect, and releases the battle
// it prepared if it finishes anyway.
func (j *onlineReadyJob) abandon() {
	j.cancel()
	go func() {
		if result := <-j.done; result.prepared != nil {
			result.prepared.close()
		}
	}()
}

type onlineReadyResult struct {
	prepared *onlinePrepared
	err      error
}

// setOnlineReady reports this seat ready, composing, preparing and
// rehearsing the final configuration first unless the room is unchanged
// since the last time; or not ready, with zero digests.
func (g *gameShell) setOnlineReady(ready bool) {
	r := &g.online.room
	if !ready {
		if r.readyJob != nil {
			r.readyJob.abandon()
			r.readyJob = nil
		}
		if r.ready {
			if err := r.lobby.SetReady(false, [32]byte{}, [32]byte{}); err != nil {
				g.leaveOnlineLobby(onlineRefusalText(err))
				return
			}
		}
		r.ready, r.notice = false, ""
		g.refreshOnlineLobby()
		return
	}
	if r.ready || r.readyJob != nil || g.onlineLobbyBlock() != "" {
		return
	}
	if p := r.prepared; p != nil && p.key == r.key() {
		g.reportOnlineReady(p)
		return
	}
	r.prepared.close()
	r.prepared, r.readyErr, r.notice = nil, nil, ""
	seats, slot, ok := onlineSeatsOf(r.state, r.lobby.Seat(), r.settings.survival)
	if !ok {
		return
	}
	key, base, settings, cat, cs, opts, plan := r.key(), r.base, r.settings, r.cat, g.cs, g.opts, r.content
	ctx, cancel := context.WithCancel(context.Background())
	job := &onlineReadyJob{cancel: cancel, done: make(chan onlineReadyResult, 1)}
	r.readyJob = job
	onlineWork.Add(1)
	go func() {
		defer onlineWork.Done()
		job.done <- composeOnlineReady(ctx, cs, cat, opts, base, settings, seats, slot, key, plan, true)
	}()
	g.refreshOnlineLobby()
}

// prepareOnlineSpectator composes a spectator's battle ahead of Start, once
// every present seat is ready and their checks agree, so watching begins with
// the players' first grant (§16.9). It composes as slot 0, as replay playback
// composes as its recording seat: every client runs every seat (§6.6). It
// runs no rehearsal and reports nothing; the relay starts without it. It
// reports a composition it started.
func (g *gameShell) prepareOnlineSpectator() bool {
	r := &g.online.room
	if r.readyJob != nil || r.readyErr != nil || r.state.Mismatch || g.onlineLobbyBlock() != "" {
		return false
	}
	if p := r.prepared; p != nil && p.key == r.key() {
		return false
	}
	present := r.presentSeats()
	for _, i := range present {
		if !r.state.Seats[i].Ready {
			return false
		}
	}
	return len(present) > 0 && g.startOnlineSpectatorCompose()
}

// startOnlineSpectatorCompose composes the room as it stands now for a
// spectator, at slot 0.
func (g *gameShell) startOnlineSpectatorCompose() bool {
	r := &g.online.room
	r.prepared.close()
	r.prepared = nil
	seats, _, _ := onlineSeatsOf(r.state, r.lobby.Seat(), r.settings.survival)
	if len(seats) == 0 {
		return false
	}
	key, base, settings, cat, cs, opts, plan := r.key(), r.base, r.settings, r.cat, g.cs, g.opts, r.content
	ctx, cancel := context.WithCancel(context.Background())
	job := &onlineReadyJob{cancel: cancel, done: make(chan onlineReadyResult, 1)}
	r.readyJob = job
	onlineWork.Add(1)
	go func() {
		defer onlineWork.Done()
		job.done <- composeOnlineReady(ctx, cs, cat, opts, base, settings, seats, 0, key, plan, false)
	}()
	return true
}

// startOnlineSpectating enters a spectated battle once Started: with the
// battle prepared for the room as it started, or after composing it now. The
// relay's grants wait in the connection meanwhile; the players never wait.
func (g *gameShell) startOnlineSpectating(state relay.HostedLobbyState) {
	r := &g.online.room
	r.state = state
	if job := r.readyJob; job != nil {
		select {
		case result := <-job.done:
			r.readyJob = nil
			g.finishOnlineReady(result)
		default:
			return
		}
	}
	if r.readyErr != nil {
		g.leaveOnlineLobby("Your copy of the game could not be prepared: " + onlineRefusalText(r.readyErr))
		return
	}
	p := r.prepared
	if p == nil || p.key != r.key() {
		if !g.startOnlineSpectatorCompose() {
			g.leaveOnlineLobby("The game could not start.")
		}
		return
	}
	conn := r.lobby.Battle()
	if conn == nil {
		g.leaveOnlineLobby("The game could not start.")
		return
	}
	r.prepared = nil
	if err := g.enterOnlineBattle(p, conn, r.lobby.Code(), onlineHumanCount(p.config.Request())); err != nil {
		p.close()
		fmt.Fprintf(os.Stderr, "nanolathe: online: %v\n", err)
		g.leaveOnlineLobby("The game could not start: " + noticeReason(err))
		return
	}
	g.online = nil
}

// composeOnlineReady composes the final configuration — the base plus the
// present seats as slots with their teams, sides, colours and names, then the
// base's computers — prepares this seat's battle at its slot and rehearses it
// (§16.6, §16.7). A room that names its content composes the battle's
// simulation from plan's mount of it (§16.8), which the prepared battle then
// owns.
func composeOnlineReady(ctx context.Context, cs *contentSet, cat *content.Catalog, opts Options, base session.EffectiveMatchConfig, settings onlineSettings, seats []session.OnlineSeat, slot uint8, key onlineRoomKey, plan roomContentPlan, rehearse bool) onlineReadyResult {
	frozen := onlineFrozenOf(cs, base.Request())
	simFS, roomFS := cs.fs, io.Closer(nil)
	fail := func(err error) onlineReadyResult {
		if roomFS != nil {
			_ = roomFS.Close()
		}
		return onlineReadyResult{err: err}
	}
	if len(base.Request().RoomContent) > 0 {
		mounted, view, err := roomContentFS(cs, plan)
		if err != nil {
			return onlineReadyResult{err: err}
		}
		simFS, roomFS = view, mounted
		// The final configuration and the battle read the room's own
		// catalog, compiled under the room's limits, so the lobby's catalog
		// of this seat's whole install never reaches either.
		if cat, err = content.CompileWithOptions(view, content.Options{Limits: frozen.options.ContentLimits}); err != nil {
			return fail(err)
		}
	}
	config, err := onlineConfigOn(simFS, cat, settings, seats, frozen)
	if err != nil {
		return fail(err)
	}
	sess, inputs, identity, err := composeOnlineMatchOn(cs, simFS, cat, config, slot)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	// A spectator reports no Ready, so it runs no rehearsal (§16.9).
	var rehearsal [32]byte
	if rehearse {
		if rehearsal, err = rehearsalDigest(inputs, config); err != nil {
			return fail(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	// Optional load-time art, prepared here as the loading screen's goroutine
	// prepares it (DESIGN_GPU_RENDERER §14.4).
	detail := detailArtFor(opts, cs, sess.World, nil)
	return onlineReadyResult{prepared: &onlinePrepared{sess: sess, inputs: inputs, config: config, detail: detail, slot: slot, key: key,
		identity: onlineIdentityDigest(identity), rehearsal: rehearsal, parts: identity, roomFS: roomFS}}
}

// finishOnlineReady reports Ready once the check passed for the room as it
// still is; a room that changed meanwhile needs another Ready.
func (g *gameShell) finishOnlineReady(result onlineReadyResult) {
	r := &g.online.room
	switch {
	case result.err != nil:
		if errors.Is(result.err, context.Canceled) {
			return
		}
		fmt.Fprintf(os.Stderr, "nanolathe: online ready: %v\n", result.err)
		r.readyErr = result.err
	case result.prepared.key != r.key():
		result.prepared.close()
		if !r.spectating() {
			r.notice = "The game changed while it was being checked. Choose Ready again."
		}
	case r.spectating():
		r.prepared = result.prepared
	default:
		r.prepared = result.prepared
		g.reportOnlineReady(result.prepared)
	}
}

func (g *gameShell) reportOnlineReady(p *onlinePrepared) {
	r := &g.online.room
	// Each seat logs what it reports, so two logs show which part of the
	// check differs (§16.8).
	id := p.parts
	fmt.Fprintf(os.Stderr, "nanolathe: online ready: content=%x map=%x rules=%s/%d/%x mod=%q/%q/%x configuration=%x identity=%x rehearsal=%x\n",
		id.Content, id.Map, id.Rules.Name, id.Rules.Base, id.Rules.Community, id.Mod.ID, id.Mod.Version, id.Mod.Archive, id.Configuration, p.identity, p.rehearsal)
	if err := r.lobby.SetReady(true, p.identity, p.rehearsal); err != nil {
		g.leaveOnlineLobby(onlineRefusalText(err))
		return
	}
	r.ready, r.notice = true, ""
	g.refreshOnlineLobby()
}

// ---------------------------------------------------------------------------
// The battle.

// startOnlineBattle enters the prepared battle with the stream the lobby
// handed over. The relay's slot for this seat must be the slot it composed.
func (g *gameShell) startOnlineBattle(state relay.HostedLobbyState) {
	r := &g.online.room
	p := r.prepared
	conn := r.lobby.Battle()
	switch {
	case conn == nil:
		g.leaveOnlineLobby("The game could not start.")
		return
	case p == nil || !r.ready || p.slot != state.Slot:
		_ = conn.Close()
		g.leaveOnlineLobby("The game started without your prepared battle. Join again.")
		return
	}
	// The players are the human rows; the host's computers and Survival's
	// attacker are rows every client runs, not seats.
	humans := onlineHumanCount(p.config.Request())
	code := r.lobby.Code()
	if err := g.enterOnlineBattle(p, conn, code, humans); err != nil {
		fmt.Fprintf(os.Stderr, "nanolathe: online: %v\n", err)
		g.leaveOnlineLobby("The game could not start: " + noticeReason(err))
		return
	}
	// The battle's chat addresses relay seats, which keep their numbers; a
	// seat vacated before Start leaves slots and seats apart.
	g.battle.adoptOnlineChatSeats(state)
	// The battle owns the connection now, and the lobby's Close does nothing.
	// The lobby window stays under the battle until it returns to the menu.
	g.online = nil
}

// enterOnlineBattle adopts a prepared online battle and drives it from conn,
// as the command-line path does after its dial (startHostedMultiplayer). The
// relay waits for every seat's opening readiness before granting tick one
// (§16.6.1). The driver is made before the presentation
// so a failure closes the connection with nothing adopted.
func (g *gameShell) enterOnlineBattle(p *onlinePrepared, conn lockstep.Client, code string, humans int) error {
	if p == nil || p.sess == nil {
		_ = conn.Close()
		return localMultiplayerError("battle", "a prepared online battle")
	}
	sess := p.sess
	// A spectator watches with the replay's view chooser and records
	// nothing; it has no seat for a recording to name (§10, §16.9).
	var views *seatViews
	if c, ok := conn.(interface{ Spectator() bool }); ok && c.Spectator() {
		h, err := replay.OnlineHeader(sess, p.config, p.parts)
		if err != nil {
			_ = conn.Close()
			return err
		}
		v := newSeatViews(h.Seats, sess.LocalOwner)
		views = &v
	} else {
		// Every online seat records the stream it executes (DESIGN_MULTIPLAYER
		// §10); a battle that cannot be recorded keeps conn as it is.
		conn = g.recordOnlineReplay(p, conn)
	}
	var openingReady func() error
	if c, ok := conn.(interface{ OpeningReady() error }); ok {
		openingReady = c.OpeningReady
	}
	stats := newOnlineNetStats(conn, sess.LocalOwner, humans)
	stats.watchPhases(sess)
	driver, err := lockstep.NewPacedDriver(sess, stats)
	if err != nil {
		_ = conn.Close()
		return err
	}
	if g.audioOwner != nil {
		sess.Audio = g.audioOwner
	}
	// The loading transition's second half: the battle takes the chosen
	// display size before its HUD opens [07 "The loading screen"].
	g.applyDisplayMode(clPtr)
	// The battle draws from the room's content, which it holds until
	// teardown: a stream that stops leaves the battle on screen, still
	// drawing from it (§16.8).
	battle, err := composeBattleEntryFrom(sess, sess.Catalog, g.cs, roomModelMount(p.roomFS), g, nil)
	if err != nil {
		_ = driver.Close()
		g.applyDisplaySize(clPtr, retailScreenW, retailScreenH)
		return err
	}
	g.importedRetailBattle, g.lastBattleSurvival = false, false
	g.pendingDetail = p.detail
	g.commitBattleCandidate(battle)
	battle.multiplayer = &battleMultiplayer{driver: driver, completed: driver.Completed, net: stats, room: code, openingReady: openingReady, views: views}
	battle.roomContent, p.roomFS = p.roomFS, nil
	if views != nil {
		// A spectator's result is no seat's: the overlay stays down, as in a
		// replay playback, and the battle menu leaves.
		battle.battleState().Input.ResultDismissed = true
	}
	battle.returnToMenu = g.returnFromOnlineBattle
	battle.returnToSkirmish = g.returnFromOnlineBattle
	if clPtr != nil {
		clPtr.PrepareBattlePresentation()
		battle.beginBattleArrival(g.opts, clPtr, false)
	}
	if views != nil {
		battle.onlineNotice(fmt.Sprintf("Spectating online game %s: %d players. Home changes the view.", code, humans))
		return nil
	}
	battle.onlineNotice(onlineEntryNotice(code, p.config.Request(), sess.LocalOwner, humans))
	return nil
}

// onlineEntryNotice is the battle's first message: the room, and which of the
// human players this seat is, by its display name when it has one.
func onlineEntryNotice(code string, r session.MatchConfigRequest, slot uint8, humans int) string {
	name := ""
	if int(slot) < len(r.Seats) {
		name = r.Seats[slot].Nickname
	}
	if name == "" || name == onlineDefaultName(int(slot)) {
		return fmt.Sprintf("Online game %s: you are player %d of %d", code, slot+1, humans)
	}
	return fmt.Sprintf("Online game %s: you are %s, player %d of %d", code, name, slot+1, humans)
}

// returnFromOnlineBattle leaves an online battle, or its result, for the
// online screen, saying how the game ended. A seat whose result is final may
// leave while the others play on (§16.6).
func (g *gameShell) returnFromOnlineBattle(cl *client.Client) {
	message := "You left the game."
	if b := g.battle; b != nil {
		switch {
		case b.multiplayer != nil && b.multiplayer.failure != nil:
			message = "The game stopped: " + onlineRefusalText(b.multiplayer.failure)
		case b.multiplayer != nil && b.multiplayer.views != nil:
			message = "You stopped spectating."
		case b.sess != nil && b.sess.OnlineBattleEnded():
			message = "The game has ended."
		case b.sess != nil && b.sess.ResultForSeat(b.sess.LocalOwner).Ended:
			message = "You left after your defeat; the others play on."
		}
	}
	g.returnFromBattle(cl)
	if err := g.openOnlineScreen(); err != nil {
		reportRetailMessageError(g.showRetailMessage(err.Error()))
		return
	}
	g.online.status = message
	g.refreshOnlinePanel()
}
