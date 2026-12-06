package relay

import (
	"sync/atomic"
	"time"

	"github.com/nanolathe-gg/nanolathe/internal/netproto"
)

// Online game speed, hosted protocol version 9 (DESIGN_MULTIPLAYER §4.4). The
// relay owns pacing: a seat asks for a speed, the relay changes its grant
// rate and tells every seat the new speed before the next grant, and each
// client plays grants at that rate. Speed is pacing, never world state: no
// tick reads it, so it is never a submit, grant, acknowledgement or checksum.
// This is Nanolathe online policy, not a retail mechanic.

const (
	// Speeds use retail's 1..20 scale, where 10 is normal: thirty ticks a
	// second, scaled by speed/10 [01 §4.2] [01 §4.3].
	HostedMinSpeed    = 1
	HostedMaxSpeed    = 20
	HostedNormalSpeed = 10
	// A seat may change speed in a burst of hostedChatBurst requests, then
	// one each hostedSpeedInterval: a player holding the key steps quickly,
	// a stuck key cannot flood the room.
	hostedSpeedInterval = time.Second / 4
)

// hostedTickInterval is the grant period at speed: one normal tick interval
// scaled by 10/speed, rounded up so a room never seals faster than its speed.
func hostedTickInterval(speed uint8) time.Duration {
	if speed < HostedMinSpeed || speed > HostedMaxSpeed {
		speed = HostedNormalSpeed
	}
	per := 30 * time.Duration(speed)
	return (time.Second*HostedNormalSpeed + per - 1) / per
}

func validHostedSpeed(speed uint8) bool {
	return speed >= HostedMinSpeed && speed <= HostedMaxSpeed
}

// encodeHostedSpeedRequest is a client's request for an absolute speed.
func encodeHostedSpeedRequest(speed uint8) []byte {
	var w netproto.Writer
	w.U8(hostedSpeedMessage)
	w.U8(speed)
	return w.Bytes()
}

func decodeHostedSpeedRequest(body []byte) (uint8, error) {
	r := netproto.NewReader(body, hostedError)
	if r.U8() != hostedSpeedMessage {
		r.Abort(hostedError("speed request", "a speed message"))
	}
	speed := r.U8()
	if err := r.End(); err != nil {
		return 0, err
	}
	if !validHostedSpeed(speed) {
		return 0, hostedError("speed request", "a speed from 1 to 20")
	}
	return speed, nil
}

// HostedSpeedNote is the relay's announcement of a room speed change: the
// seat that asked for it and the speed every grant after it runs at.
type HostedSpeedNote struct {
	Seat  uint8
	Speed uint8
}

func encodeHostedSpeedNote(n HostedSpeedNote) []byte {
	var w netproto.Writer
	w.U8(hostedSpeedMessage)
	w.U8(n.Seat)
	w.U8(n.Speed)
	return w.Bytes()
}

func decodeHostedSpeedNote(body []byte) (HostedSpeedNote, error) {
	r := netproto.NewReader(body, hostedError)
	if r.U8() != hostedSpeedMessage {
		r.Abort(hostedError("speed note", "a speed message"))
	}
	n := HostedSpeedNote{Seat: r.U8(), Speed: r.U8()}
	if err := r.End(); err != nil {
		return HostedSpeedNote{}, err
	}
	if n.Seat >= HostedMaxSeats || !validHostedSpeed(n.Speed) {
		return HostedSpeedNote{}, hostedError("speed note", "a seat below 10 and a speed from 1 to 20")
	}
	return n, nil
}

// RequestSpeed asks the relay to run the battle at speed, 1..20 with 10
// normal. The relay ignores a request while any playing seat's client cannot
// follow a speed change. The relay seals at the new rate from its note on;
// each client paces itself to it once the note arrives (Speed, TakeSpeedNote).
func (c *LocalClient) RequestSpeed(speed uint8) error {
	if c == nil {
		return localError("client", "a connected client")
	}
	if c.version < hostedSpeedVersion {
		return hostedError("speed", "a hosted relay connection that supports game speed")
	}
	if !validHostedSpeed(speed) {
		return hostedError("speed request", "a speed from 1 to 20")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeFrame(encodeHostedSpeedRequest(speed))
}

// Speed is the room's speed as of the latest note this client has read: 10
// until a note changes it.
func (c *LocalClient) Speed() uint8 {
	if c == nil {
		return HostedNormalSpeed
	}
	if s := uint8(c.speed.Load()); validHostedSpeed(s) {
		return s
	}
	return HostedNormalSpeed
}

// TakeSpeedNote returns the latest speed note not yet taken, if any. It never
// waits for the reader.
func (c *LocalClient) TakeSpeedNote() (HostedSpeedNote, bool) {
	if c == nil {
		return HostedSpeedNote{}, false
	}
	v := c.speedNote.Swap(0)
	if v == 0 {
		return HostedSpeedNote{}, false
	}
	return HostedSpeedNote{Seat: uint8(v >> 8), Speed: uint8(v)}, true
}

// recordSpeed keeps a received note. The relay sends notes only when every
// playing seat speaks version 9, so a note on another connection is a
// protocol error.
func (c *LocalClient) recordSpeed(body []byte) error {
	if c.version < hostedSpeedVersion {
		return hostedError("server message", "no speed note to a seat that cannot follow it")
	}
	n, err := decodeHostedSpeedNote(body)
	if err != nil {
		return err
	}
	c.speed.Store(uint32(n.Speed))
	// Bit 16 marks a note present, so seat 0 at any speed is never zero.
	c.speedNote.Store(1<<16 | uint32(n.Seat)<<8 | uint32(n.Speed))
	return nil
}

// hostedSpeedState is the client's received speed, read by the battle host.
type hostedSpeedState struct {
	speed     atomic.Uint32
	speedNote atomic.Uint32
}
