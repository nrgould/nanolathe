package main

import (
	"github.com/nanolathe-gg/nanolathe/internal/frame"
	"github.com/nanolathe-gg/nanolathe/internal/relay"
)

// onlineSpeedLink is the hosted relay connection's game speed
// (relay.LocalClient, hosted protocol version 9). The relay owns the room's
// speed: a seat asks for one, and every seat learns it from the relay's note
// (DESIGN_MULTIPLAYER §4.4). Speed is pacing, never a tick input.
type onlineSpeedLink interface {
	RequestSpeed(speed uint8) error
	Speed() uint8
	TakeSpeedNote() (relay.HostedSpeedNote, bool)
}

// onlineSpeedLink is the battle's speed link: the same connection as its chat
// link, or nil offline, in the loopback play test and in replay playback.
func (b *battleSession) onlineSpeedLink() onlineSpeedLink {
	link, _ := b.onlineChatLink().(onlineSpeedLink)
	return link
}

// requestOnlineSpeed asks the relay for the room's speed moved by delta, on
// retail's 1..20 scale [01 §4.3]. Nothing changes here until the relay's note
// arrives, so every seat changes together.
func (b *battleSession) requestOnlineSpeed(delta int) {
	link := b.onlineSpeedLink()
	if link == nil {
		return
	}
	cur := int(link.Speed())
	next := min(max(cur+delta, relay.HostedMinSpeed), relay.HostedMaxSpeed)
	if next == cur {
		return
	}
	if err := link.RequestSpeed(uint8(next)); err != nil {
		b.onlineNotice("Game speed unavailable: " + err.Error())
	}
}

// drainOnlineSpeed paces the driver at the room's speed and announces a change
// the way a local one is announced: the message ring's silent speed line
// [07 R-CAM-01 §3]. It runs on the host step, never inside a tick.
func (b *battleSession) drainOnlineSpeed() {
	link := b.onlineSpeedLink()
	if link == nil || b.multiplayer == nil {
		return
	}
	if d, ok := b.multiplayer.driver.(interface{ SetSpeed(uint8) }); ok {
		d.SetSpeed(link.Speed())
	}
	if note, ok := link.TakeSpeedNote(); ok {
		if ring := b.messageRing(); ring != nil {
			ring.PostSilent(frame.SpeedAnnouncement(int(note.Speed)), frame.MessageClassSpeed, b.currentTick())
		}
	}
}

// onlineRoomSpeed is the room's speed on retail's 1..20 scale while this
// battle runs online, as the relay last announced it.
func (b *battleSession) onlineRoomSpeed() (int, bool) {
	if b == nil || !b.onlineBattle() {
		return 0, false
	}
	link := b.onlineSpeedLink()
	if link == nil {
		return 0, false
	}
	return int(link.Speed()), true
}
