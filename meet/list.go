// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"sort"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

// RoomInfo is one public room in the list. It holds nothing about any
// member: no address, id, token or pack hash, and no text a player typed.
type RoomInfo struct {
	Code        string `json:"code"`
	Game        string `json:"game"`
	Rev         int    `json:"rev"`
	Mode        string `json:"mode"`
	Players     int    `json:"players"`
	Max         int    `json:"max"`
	OpenSeconds int    `json:"open_seconds"`
}

// Totals are counts only.
type Totals struct {
	RoomsOpen      int `json:"rooms_open"`
	RoomsPublic    int `json:"rooms_public"`
	RoomsPrivate   int `json:"rooms_private"`
	Players        int `json:"players"`
	PlayersPublic  int `json:"players_public"`
	PlayersPrivate int `json:"players_private"`
}

// Snapshot is the list as of At. It is never changed after it is built.
type Snapshot struct {
	At     time.Time
	Rooms  []RoomInfo // public rooms, rooms with a free seat first, then oldest first; at most ListMax
	Totals Totals
}

// Snapshot returns the public room list and the counts, rebuilt at most
// once per SnapshotEvery however often it is asked for, so polling the
// HTTP list takes the room lock only once in a while.
func (c *Core) Snapshot() *Snapshot {
	c.snapMu.Lock()
	defer c.snapMu.Unlock()
	now := c.cfg.Now()
	if c.snap != nil {
		if age := now.Sub(c.snap.At); age >= 0 && age < c.cfg.SnapshotEvery {
			return c.snap
		}
	}
	type entry struct {
		info    RoomInfo
		created time.Time
		serial  uint64
	}
	var pub []entry
	var t Totals
	c.mu.Lock()
	for _, r := range c.rooms {
		n := len(r.members)
		t.RoomsOpen++
		t.Players += n
		if !r.public {
			t.RoomsPrivate++
			t.PlayersPrivate += n
			continue
		}
		t.RoomsPublic++
		t.PlayersPublic += n
		if r.nextID > 255 {
			continue // every member id is used: nobody can join, so it is not offered
		}
		mode := "lan"
		if r.mode == proto.ModeNetplay {
			mode = "netplay"
		}
		pub = append(pub, entry{RoomInfo{
			Code: proto.FormatCode(r.code), Game: string(r.game[:]), Rev: int(r.rev), Mode: mode,
			Players: n, Max: r.max, OpenSeconds: int(now.Sub(r.created) / time.Second)}, r.created, r.serial})
	}
	c.mu.Unlock()
	sort.Slice(pub, func(i, j int) bool {
		fi, fj := pub[i].info.Players >= pub[i].info.Max, pub[j].info.Players >= pub[j].info.Max
		if fi != fj {
			return !fi
		}
		if !pub[i].created.Equal(pub[j].created) {
			return pub[i].created.Before(pub[j].created)
		}
		return pub[i].serial < pub[j].serial
	})
	s := &Snapshot{At: now, Totals: t, Rooms: []RoomInfo{}}
	for i, e := range pub {
		if i >= c.cfg.ListMax {
			break
		}
		s.Rooms = append(s.Rooms, e.info)
	}
	c.snap = s
	return s
}
