// SPDX-License-Identifier: GPL-3.0-or-later

// Package meet is the RiftWii meeting server: rooms and introductions
// only. It never forwards game packets.
package meet

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"sync"
	"time"

	"log/slog"

	"github.com/RiftWii/riftwii-meet/proto"
)

// Config holds every limit. Zero values are replaced by defaults.
type Config struct {
	MaxRooms          int           // rooms in total
	MaxRoomsPerIP     int           // rooms one address may host
	MaxMembers        int           // seats in a room, host included (2..8)
	MaxPerIPPerRoom   int           // seats one public address may hold in one room
	MemberTimeout     time.Duration // silence after which a member is dropped
	RoomMaxAge        time.Duration // a room never lives longer than this
	CreateBurst       int
	CreateEvery       time.Duration // one create token per this long
	JoinBurst         int
	JoinEvery         time.Duration
	JoinFailCost      float64 // extra tokens a failed join costs
	MaxLimiterEntries int
	CookieLife        time.Duration // a cookie is valid for 1x to 2x this
	Logger            *slog.Logger
	// Now and Rand are for tests.
	Now func() time.Time
}

func (c *Config) defaults() {
	set := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	setd := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	set(&c.MaxRooms, 4096)
	set(&c.MaxRoomsPerIP, 2)
	set(&c.MaxMembers, 8)
	if c.MaxMembers < 2 {
		c.MaxMembers = 2
	}
	if c.MaxMembers > proto.MaxPeers+1 {
		c.MaxMembers = proto.MaxPeers + 1
	}
	set(&c.MaxPerIPPerRoom, 2)
	setd(&c.MemberTimeout, 30*time.Second)
	setd(&c.RoomMaxAge, 6*time.Hour)
	set(&c.CreateBurst, 3)
	setd(&c.CreateEvery, 30*time.Second)
	set(&c.JoinBurst, 6)
	setd(&c.JoinEvery, 6*time.Second)
	if c.JoinFailCost <= 0 {
		c.JoinFailCost = 2
	}
	set(&c.MaxLimiterEntries, 65536)
	setd(&c.CookieLife, time.Minute)
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.NewTextHandler(discard{}, nil))
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// Out is one datagram the server wants sent.
type Out struct {
	To   netip.AddrPort
	Data []byte
}

type member struct {
	id       uint8
	token    proto.Token
	addr     netip.AddrPort
	local    proto.Local
	lastSeen time.Time
}

type room struct {
	serial  uint64
	code    proto.Code
	mode    uint8
	game    proto.GameID
	rev     uint8
	hash    uint32
	max     int
	created time.Time
	members []*member // members[0] is always the host
}

// Core is the whole server state. All methods are safe for concurrent use.
type Core struct {
	mu     sync.Mutex
	cfg    Config
	secret [32]byte
	rooms  map[proto.Code]*room
	byAddr map[netip.AddrPort]*room
	hosted map[netip.Addr]int // rooms hosted per address
	create *limiter
	join   *limiter
	serial uint64
	full   bool // log full addresses (debug level only)
	stats  Stats
}

// Stats are counters for tests and the debug log.
type Stats struct {
	Dropped, Challenges, Created, Joined, Refused, Expired uint64
}

// New builds a Core with a fresh random secret.
func New(cfg Config) *Core {
	cfg.defaults()
	c := &Core{
		cfg:    cfg,
		rooms:  map[proto.Code]*room{},
		byAddr: map[netip.AddrPort]*room{},
		hosted: map[netip.Addr]int{},
		create: newLimiter(cfg.CreateBurst, cfg.CreateEvery, cfg.MaxLimiterEntries),
		join:   newLimiter(cfg.JoinBurst, cfg.JoinEvery, cfg.MaxLimiterEntries),
	}
	if _, err := rand.Read(c.secret[:]); err != nil {
		panic("meet: no randomness: " + err.Error())
	}
	c.full = cfg.Logger.Enabled(context.Background(), slog.LevelDebug)
	return c
}

// Stats returns a copy of the counters.
func (c *Core) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// RoomCount returns the number of open rooms.
func (c *Core) RoomCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.rooms)
}

// tag names an address in logs: a keyed short hash unless full addresses
// are enabled (debug level), so the default log holds no IP address.
func (c *Core) tag(a netip.AddrPort) string {
	if c.full {
		return a.String()
	}
	h := hmac.New(sha256.New, c.secret[:])
	h.Write([]byte("log"))
	ip := a.Addr().As4()
	h.Write(ip[:])
	return "h" + hex.EncodeToString(h.Sum(nil)[:3])
}

func (c *Core) cookie(a netip.AddrPort, window int64) proto.Cookie {
	h := hmac.New(sha256.New, c.secret[:])
	ip := a.Addr().As4()
	h.Write([]byte("cookie"))
	h.Write(ip[:])
	var b [10]byte
	binary.BigEndian.PutUint16(b[:2], a.Port())
	binary.BigEndian.PutUint64(b[2:], uint64(window))
	h.Write(b[:])
	var out proto.Cookie
	copy(out[:], h.Sum(nil))
	return out
}

func (c *Core) window(now time.Time) int64 { return now.UnixNano() / int64(c.cfg.CookieLife) }

func (c *Core) cookieValid(a netip.AddrPort, ck proto.Cookie, now time.Time) bool {
	w := c.window(now)
	for _, win := range [2]int64{w, w - 1} {
		want := c.cookie(a, win)
		if subtle.ConstantTimeCompare(want[:], ck[:]) == 1 {
			return true
		}
	}
	return false
}

func validSource(a netip.AddrPort) bool {
	ip := a.Addr()
	return a.Port() != 0 && ip.Is4() && !ip.IsUnspecified() && !ip.IsMulticast() &&
		ip != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// localOK accepts an all-zero (absent) local address or a private,
// link-local one. Anything else is refused so a console cannot send its
// peers to a stranger's address.
func localOK(l proto.Local) bool {
	if l.IP == [4]byte{} {
		return l.Port == 0
	}
	if l.Port == 0 {
		return false
	}
	ip := netip.AddrFrom4(l.IP)
	return ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func randBytes(b []byte) {
	if _, err := rand.Read(b); err != nil {
		panic("meet: no randomness: " + err.Error())
	}
}

func (c *Core) newCode() (proto.Code, bool) {
	for try := 0; try < 32; try++ {
		var raw [proto.CodeLen]byte
		randBytes(raw[:])
		var code proto.Code
		for i, b := range raw {
			code[i] = proto.CodeAlphabet[b&31] // 32 symbols: no bias
		}
		if _, used := c.rooms[code]; !used {
			return code, true
		}
	}
	return proto.Code{}, false
}

func errOut(to netip.AddrPort, forKind, code uint8) []Out {
	return []Out{{to, proto.Encode(&proto.Error{ForKind: forKind, Code: code})}}
}

func entryFor(m *member, host bool, to *member) proto.PeerEntry {
	e := proto.PeerEntry{ID: m.id, Local: m.local}
	a := m.addr.Addr().As4()
	e.PubIP = a
	e.PubPort = m.addr.Port()
	if host {
		e.Flags |= proto.PeerHost
	}
	if to != nil && to.addr.Addr() == m.addr.Addr() {
		e.Flags |= proto.PeerSameNAT
	}
	return e
}

func (r *room) peersFor(to *member) []proto.PeerEntry {
	var out []proto.PeerEntry
	for i, m := range r.members {
		if m != to {
			out = append(out, entryFor(m, i == 0, to))
		}
	}
	return out
}

func (r *room) find(id uint8) *member {
	for _, m := range r.members {
		if m.id == id {
			return m
		}
	}
	return nil
}

func (c *Core) timeoutS() uint16   { return uint16(c.cfg.MemberTimeout / time.Second) }
func (c *Core) keepaliveS() uint16 { return uint16(c.cfg.MemberTimeout / time.Second / 3) }

// Handle processes one datagram from src and returns what to send.
// Datagrams that are not valid requests are dropped without a reply.
func (c *Core) Handle(src netip.AddrPort, pkt []byte) []Out {
	src = netip.AddrPortFrom(src.Addr().Unmap(), src.Port())
	c.mu.Lock()
	defer c.mu.Unlock()
	if !validSource(src) || len(pkt) < proto.MinRequest {
		c.stats.Dropped++
		return nil
	}
	msg, err := proto.Decode(pkt)
	if err != nil {
		c.stats.Dropped++
		return nil
	}
	now := c.cfg.Now()
	verified := false
	var outs []Out
	switch m := msg.(type) {
	case *proto.Create:
		if verified = c.cookieValid(src, m.Cookie, now); verified {
			outs = c.doCreate(src, m, now)
		}
	case *proto.Join:
		if verified = c.cookieValid(src, m.Cookie, now); verified {
			outs = c.doJoin(src, m, now)
		}
	case *proto.Keepalive:
		outs, verified = c.doKeepalive(src, m, now)
	case *proto.Leave:
		outs, verified = c.doLeave(src, m)
	default:
		c.stats.Dropped++
		return nil
	}
	switch msg.(type) {
	case *proto.Create, *proto.Join:
		if !verified {
			c.stats.Challenges++
			ck := c.cookie(src, c.window(now))
			outs = []Out{{src, proto.Encode(&proto.Challenge{Cookie: ck})}}
		}
	}
	return c.enforce(src, len(pkt), verified, outs)
}

// enforce is the amplification rule, applied to everything Handle
// returns: until an address has proven it owns itself (a valid cookie, or
// a member's token from its registered address), nothing goes anywhere
// but back to it, and never more bytes than it sent.
func (c *Core) enforce(src netip.AddrPort, in int, verified bool, outs []Out) []Out {
	if verified {
		return outs
	}
	var kept []Out
	budget := in
	for _, o := range outs {
		if o.To == src && len(o.Data) <= budget {
			budget -= len(o.Data)
			kept = append(kept, o)
		}
	}
	return kept
}

func (c *Core) doCreate(src netip.AddrPort, m *proto.Create, now time.Time) []Out {
	ip := src.Addr()
	if !c.create.allow(ip, now) {
		return errOut(src, proto.KindCreate, proto.ErrRateLimited)
	}
	if (m.Mode != proto.ModeLAN && m.Mode != proto.ModeNetplay) ||
		(m.Mode == proto.ModeLAN && m.PackHash != 0) ||
		int(m.MaxPlayers) < 2 || int(m.MaxPlayers) > c.cfg.MaxMembers || !localOK(m.Local) {
		return errOut(src, proto.KindCreate, proto.ErrBadRequest)
	}
	// A console is in one room at a time: leaving the old one first.
	outs := c.removeAddr(src)
	if c.hosted[ip] >= c.cfg.MaxRoomsPerIP {
		return append(outs, errOut(src, proto.KindCreate, proto.ErrAddressRooms)...)
	}
	if len(c.rooms) >= c.cfg.MaxRooms {
		return append(outs, errOut(src, proto.KindCreate, proto.ErrServerBusy)...)
	}
	code, ok := c.newCode()
	if !ok {
		return append(outs, errOut(src, proto.KindCreate, proto.ErrServerBusy)...)
	}
	c.serial++
	h := &member{id: 0, addr: src, local: m.Local, lastSeen: now}
	randBytes(h.token[:])
	r := &room{serial: c.serial, code: code, mode: m.Mode, game: m.Game, rev: m.DiscRev,
		hash: m.PackHash, max: int(m.MaxPlayers), created: now, members: []*member{h}}
	c.rooms[code] = r
	c.byAddr[src] = r
	c.hosted[ip]++
	c.stats.Created++
	c.cfg.Logger.Info("room created", "room", r.serial, "mode", m.Mode, "game", string(m.Game[:]),
		"max", r.max, "host", c.tag(src))
	return append(outs, Out{src, proto.Encode(&proto.Created{
		Code: code, Token: h.token, MemberID: 0, MaxPlayers: uint8(r.max),
		TimeoutS: c.timeoutS(), KeepaliveS: c.keepaliveS(),
		PubIP: ip.As4(), PubPort: src.Port()})})
}

func (c *Core) doJoin(src netip.AddrPort, m *proto.Join, now time.Time) []Out {
	ip := src.Addr()
	if !c.join.allow(ip, now) {
		return errOut(src, proto.KindJoin, proto.ErrRateLimited)
	}
	fail := func(code uint8) []Out {
		c.join.penalize(ip, now, c.cfg.JoinFailCost)
		c.stats.Refused++
		c.cfg.Logger.Info("join refused", "reason", code, "from", c.tag(src))
		return errOut(src, proto.KindJoin, code)
	}
	if !localOK(m.Local) {
		return fail(proto.ErrBadRequest)
	}
	r := c.rooms[m.Code]
	if r == nil {
		return fail(proto.ErrNoSuchRoom)
	}
	switch {
	case m.Mode != r.mode:
		return fail(proto.ErrModeMismatch)
	case m.Game != r.game:
		return fail(proto.ErrGameMismatch)
	case m.DiscRev != r.rev:
		return fail(proto.ErrRevisionMismatch)
	case m.PackHash != r.hash:
		return fail(proto.ErrPackMismatch)
	}
	// A console already seated here asking again (its reply was lost) gets
	// the same answer. Its address and local hint are not changed.
	if old := c.byAddr[src]; old == r {
		for _, mm := range r.members {
			if mm.addr == src {
				mm.lastSeen = now
				return []Out{{src, c.joined(r, mm)}}
			}
		}
	}
	var outs []Out
	if old := c.byAddr[src]; old != nil {
		outs = c.removeAddr(src)
	}
	if len(r.members) >= r.max {
		return append(outs, fail(proto.ErrRoomFull)...)
	}
	same := 0
	for _, mm := range r.members {
		if mm.addr.Addr() == ip {
			same++
		}
	}
	if same >= c.cfg.MaxPerIPPerRoom {
		return append(outs, fail(proto.ErrAddressMembers)...)
	}
	id := uint8(0)
	for r.find(id) != nil {
		id++
	}
	nm := &member{id: id, addr: src, local: m.Local, lastSeen: now}
	randBytes(nm.token[:])
	// Introduce the newcomer to everyone already in the room, and only them.
	for _, mm := range r.members {
		outs = append(outs, Out{mm.addr, proto.Encode(&proto.Peer{Code: r.code, Entry: entryFor(nm, false, mm)})})
	}
	r.members = append(r.members, nm)
	c.byAddr[src] = r
	c.stats.Joined++
	c.cfg.Logger.Info("member joined", "room", r.serial, "id", id, "members", len(r.members), "who", c.tag(src))
	return append(outs, Out{src, c.joined(r, nm)})
}

func (c *Core) joined(r *room, m *member) []byte {
	return proto.Encode(&proto.Joined{
		Code: r.code, Token: m.token, MemberID: m.id,
		TimeoutS: c.timeoutS(), KeepaliveS: c.keepaliveS(),
		PubIP: m.addr.Addr().As4(), PubPort: m.addr.Port(),
		Peers: r.peersFor(m)})
}

func (c *Core) auth(src netip.AddrPort, code proto.Code, id uint8, tok proto.Token) (*room, *member) {
	r := c.rooms[code]
	if r == nil {
		return nil, nil
	}
	m := r.find(id)
	if m == nil || m.addr != src || subtle.ConstantTimeCompare(m.token[:], tok[:]) != 1 {
		return nil, nil
	}
	return r, m
}

func (c *Core) doKeepalive(src netip.AddrPort, k *proto.Keepalive, now time.Time) ([]Out, bool) {
	r, m := c.auth(src, k.Code, k.MemberID, k.Token)
	if m == nil {
		// Unverified: a 15-byte Closed answer to a 31-byte request.
		return []Out{{src, proto.Encode(&proto.Closed{Code: k.Code, Reason: proto.ClosedUnknown})}}, false
	}
	m.lastSeen = now
	return []Out{{src, proto.Encode(&proto.Room{Code: r.code, Peers: r.peersFor(m)})}}, true
}

func (c *Core) doLeave(src netip.AddrPort, l *proto.Leave) ([]Out, bool) {
	r, m := c.auth(src, l.Code, l.MemberID, l.Token)
	if m == nil {
		return nil, false
	}
	return c.removeMember(r, m, proto.ClosedHostLeft), true
}

// removeMember takes m out of r. When m is the host the room closes and
// every other member is told why; otherwise the others are told m is gone.
func (c *Core) removeMember(r *room, m *member, hostReason uint8) []Out {
	var outs []Out
	if m == r.members[0] {
		for _, o := range r.members[1:] {
			outs = append(outs, Out{o.addr, proto.Encode(&proto.Closed{Code: r.code, Reason: hostReason})})
		}
		for _, o := range r.members {
			delete(c.byAddr, o.addr)
		}
		delete(c.rooms, r.code)
		if c.hosted[m.addr.Addr()]--; c.hosted[m.addr.Addr()] <= 0 {
			delete(c.hosted, m.addr.Addr())
		}
		c.cfg.Logger.Info("room closed", "room", r.serial, "reason", hostReason)
		return outs
	}
	for i, o := range r.members {
		if o == m {
			r.members = append(r.members[:i], r.members[i+1:]...)
			break
		}
	}
	delete(c.byAddr, m.addr)
	gone := entryFor(m, false, nil)
	gone.Flags |= proto.PeerGone
	for _, o := range r.members {
		e := gone
		if o.addr.Addr() == m.addr.Addr() {
			e.Flags |= proto.PeerSameNAT
		}
		outs = append(outs, Out{o.addr, proto.Encode(&proto.Peer{Code: r.code, Entry: e})})
	}
	c.cfg.Logger.Info("member left", "room", r.serial, "id", m.id, "members", len(r.members))
	return outs
}

// removeAddr removes whatever seat src holds (a console is in one room at a time).
func (c *Core) removeAddr(src netip.AddrPort) []Out {
	r := c.byAddr[src]
	if r == nil {
		return nil
	}
	for _, m := range r.members {
		if m.addr == src {
			return c.removeMember(r, m, proto.ClosedHostLeft)
		}
	}
	delete(c.byAddr, src)
	return nil
}

// Sweep expires silent members and old rooms and clears limiter tables.
// Call it about once a second.
func (c *Core) Sweep() []Out {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.cfg.Now()
	var outs []Out
	for _, r := range c.snapshotRooms() {
		if now.Sub(r.created) > c.cfg.RoomMaxAge {
			c.stats.Expired++
			outs = append(outs, c.removeMember(r, r.members[0], proto.ClosedExpired)...)
			continue
		}
		host := r.members[0]
		if now.Sub(host.lastSeen) > c.cfg.MemberTimeout {
			c.stats.Expired++
			outs = append(outs, c.removeMember(r, host, proto.ClosedHostTimeout)...)
			continue
		}
		for _, m := range append([]*member(nil), r.members[1:]...) {
			if now.Sub(m.lastSeen) > c.cfg.MemberTimeout {
				outs = append(outs, c.removeMember(r, m, 0)...)
			}
		}
	}
	c.create.sweep(now)
	c.join.sweep(now)
	return outs
}

func (c *Core) snapshotRooms() []*room {
	rs := make([]*room, 0, len(c.rooms))
	for _, r := range c.rooms {
		rs = append(rs, r)
	}
	return rs
}

// Shutdown closes every room, telling every non-host member.
func (c *Core) Shutdown() []Out {
	c.mu.Lock()
	defer c.mu.Unlock()
	var outs []Out
	for _, r := range c.snapshotRooms() {
		outs = append(outs, Out{r.members[0].addr, proto.Encode(&proto.Closed{Code: r.code, Reason: proto.ClosedShutdown})})
		outs = append(outs, c.removeMember(r, r.members[0], proto.ClosedShutdown)...)
	}
	return outs
}
