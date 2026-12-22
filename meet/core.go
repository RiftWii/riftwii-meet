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
	"fmt"
	"net/netip"
	"sync"
	"time"

	"log/slog"

	"github.com/RiftWii/riftwii-meet/proto"
)

// Config holds every limit. Zero values are replaced by defaults.
type Config struct {
	MaxRooms          int // rooms in total
	MaxRoomsPerIP     int // rooms one address may host
	MaxMembers        int // seats in a room, host included (2..8)
	MaxPerIPPerRoom   int // seats one public address may hold in one room (0 = MaxMembers)
	FailBudget        int // failed joins, all addresses together, per FailInterval
	FailInterval      time.Duration
	ListMax           int           // entries in the public room list
	SnapshotEvery     time.Duration // the list and counts are rebuilt at most this often
	MemberTimeout     time.Duration // silence after which a member is dropped
	RoomMaxAge        time.Duration // a room never lives longer than this
	CreateBurst       int
	CreateEvery       time.Duration // one create token per this long
	JoinBurst         int
	JoinEvery         time.Duration
	JoinFailCost      float64 // extra tokens a failed code guess costs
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
	set(&c.MaxPerIPPerRoom, c.MaxMembers) // 0 = no limit beyond the room's size
	set(&c.FailBudget, 100)
	set(&c.ListMax, 200)
	setd(&c.SnapshotEvery, 3*time.Second)
	setd(&c.FailInterval, 10*time.Second)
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
	public  bool
	created time.Time
	members []*member // members[0] is always the host
	nextID  int       // member ids are never reused within a room
	gen     uint16    // roster generation: changes with every join and leave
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

	// For Report: cumulative since New, like stats.
	instance string // random, so a collector can tell a restart from a count
	started  time.Time
	refused  map[refusalKey]uint64 // every refused Create and Join
	games    map[gameKey]uint64    // rooms created, at most maxGameKeys entries plus one "other" per mode

	snapMu     sync.Mutex
	snap       *Snapshot
	failStart  time.Time // start of the current failed-join window
	failCount  int
	failLogged bool
	limSweep   time.Time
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
	var id [8]byte
	randBytes(id[:])
	c.instance = hex.EncodeToString(id[:])
	c.started = cfg.Now()
	c.refused = map[refusalKey]uint64{}
	c.games = map[gameKey]uint64{}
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

func (c *Core) cookie(a netip.AddrPort, kind byte, window int64) proto.Cookie {
	h := hmac.New(sha256.New, c.secret[:])
	ip := a.Addr().As4()
	h.Write([]byte("cookie"))
	h.Write(ip[:])
	var b [11]byte
	binary.BigEndian.PutUint16(b[:2], a.Port())
	b[2] = kind // a Join cookie is no good for a Create, and the other way round
	binary.BigEndian.PutUint64(b[3:], uint64(window))
	h.Write(b[:])
	var out proto.Cookie
	copy(out[:], h.Sum(nil))
	return out
}

func (c *Core) window(now time.Time) int64 { return now.UnixNano() / int64(c.cfg.CookieLife) }

func (c *Core) cookieValid(a netip.AddrPort, kind byte, ck proto.Cookie, now time.Time) bool {
	w := c.window(now)
	for _, win := range [2]int64{w, w - 1} {
		want := c.cookie(a, kind, win)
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

// pair is the secret two members of a room share (it is a keyed hash, so
// it needs no storage): a Punch must carry it, which ties the Punch to this
// room and to this pair, whatever address or member id it claims.
func (c *Core) pair(r *room, a, b uint8) [8]byte {
	if a > b {
		a, b = b, a
	}
	h := hmac.New(sha256.New, c.secret[:])
	var buf [10]byte
	binary.BigEndian.PutUint64(buf[:8], r.serial)
	buf[8], buf[9] = a, b
	h.Write([]byte("pair"))
	h.Write(buf[:])
	var out [8]byte
	copy(out[:], h.Sum(nil))
	return out
}

// entryFor describes m to the member to (nil: nobody in particular, as in a
// "gone" push). m's local address goes only to a recipient behind the same
// public address; everyone else gets it zeroed. The pair secret goes only
// to the two members it belongs to.
func (c *Core) entryFor(r *room, m *member, host bool, to *member) proto.PeerEntry {
	e := proto.PeerEntry{ID: m.id}
	e.PubIP = m.addr.Addr().As4()
	e.PubPort = m.addr.Port()
	if host {
		e.Flags |= proto.PeerHost
	}
	if to != nil {
		e.Pair = c.pair(r, m.id, to.id)
		if to.addr.Addr() == m.addr.Addr() {
			e.Flags |= proto.PeerSameNAT
			e.Local = m.local
		}
	}
	return e
}

func (c *Core) peersFor(r *room, to *member) []proto.PeerEntry {
	var out []proto.PeerEntry
	for i, m := range r.members {
		if m != to {
			out = append(out, c.entryFor(r, m, i == 0, to))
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

func clampS(d time.Duration) uint16 {
	if s := d / time.Second; s >= 1 {
		if s > 65535 {
			return 65535
		}
		return uint16(s)
	}
	return 1
}

func (c *Core) timeoutS() uint16 { return clampS(c.cfg.MemberTimeout) }

// Validate checks settings that would otherwise wrap or round to zero on
// the wire. The server refuses to start with a bad value.
func (c Config) Validate() error {
	if c.MemberTimeout != 0 && (c.MemberTimeout < 3*time.Second || c.MemberTimeout > 65535*time.Second) {
		return fmt.Errorf("member timeout %v out of range: 3s to 65535s", c.MemberTimeout)
	}
	if c.MaxMembers != 0 && (c.MaxMembers < 2 || c.MaxMembers > proto.MaxPeers+1) {
		return fmt.Errorf("max members %d out of range: 2 to %d", c.MaxMembers, proto.MaxPeers+1)
	}
	return nil
}
func (c *Core) keepaliveS() uint16 {
	return clampS(c.cfg.MemberTimeout / 3)
}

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
		if verified = c.cookieValid(src, proto.KindCreate, m.Cookie, now); verified {
			outs = c.doCreate(src, m, now)
		}
	case *proto.Join:
		if verified = c.cookieValid(src, proto.KindJoin, m.Cookie, now); verified {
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
			ck := c.cookie(src, msg.Kind(), c.window(now))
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
	// Validate first: an invalid request is never a retry, and still costs a token.
	if (m.Mode != proto.ModeLAN && m.Mode != proto.ModeNetplay) ||
		(m.Mode == proto.ModeLAN && m.PackHash != 0) ||
		int(m.MaxPlayers) < 2 || int(m.MaxPlayers) > c.cfg.MaxMembers || !localOK(m.Local) {
		c.create.allow(ip, now)
		return c.refuse(src, proto.KindCreate, proto.ErrBadRequest)
	}
	// A retransmitted Create (its reply was lost) from the host of an open
	// room with the same settings gets the same Created, free of charge.
	old := c.byAddr[src]
	oldHost := old != nil && old.members[0].addr == src
	if oldHost && old.mode == m.Mode && old.game == m.Game && old.rev == m.DiscRev &&
		old.hash == m.PackHash && old.max == int(m.MaxPlayers) && old.members[0].local == m.Local &&
		old.public == (m.Flags&proto.CreatePublic != 0) {
		old.members[0].lastSeen = now
		return []Out{{src, c.created(old, m)}}
	}
	// A host with guests keeps its room: a Create (or Join) delayed on the
	// network, still carrying a valid cookie, must not be able to replace a
	// newer room and drop the guests in it. To start another, Leave first.
	if oldHost && len(old.members) > 1 {
		return c.refuse(src, proto.KindCreate, proto.ErrHostingGuests)
	}
	if !c.create.allow(ip, now) {
		return c.refuse(src, proto.KindCreate, proto.ErrRateLimited)
	}
	// Every refusal comes before the console leaves its current room. If it
	// hosts that room, the room is about to close, so it frees a slot.
	hosted, rooms := c.hosted[ip], len(c.rooms)
	if oldHost {
		hosted--
		rooms--
	}
	if hosted >= c.cfg.MaxRoomsPerIP {
		return c.refuse(src, proto.KindCreate, proto.ErrAddressRooms)
	}
	if rooms >= c.cfg.MaxRooms {
		return c.refuse(src, proto.KindCreate, proto.ErrServerBusy)
	}
	code, ok := c.newCode()
	if !ok {
		return c.refuse(src, proto.KindCreate, proto.ErrServerBusy)
	}
	outs := c.removeAddr(src) // a console is in one room at a time
	c.serial++
	h := &member{id: 0, addr: src, local: m.Local, lastSeen: now}
	randBytes(h.token[:])
	r := &room{serial: c.serial, code: code, mode: m.Mode, game: m.Game, rev: m.DiscRev,
		hash: m.PackHash, max: int(m.MaxPlayers), public: m.Flags&proto.CreatePublic != 0, created: now, members: []*member{h}, nextID: 1}
	c.rooms[code] = r
	c.byAddr[src] = r
	c.hosted[ip]++
	c.stats.Created++
	c.countGame(m.Mode, string(m.Game[:]))
	c.cfg.Logger.Info("room created", "room", r.serial, "mode", m.Mode, "game", string(m.Game[:]),
		"max", r.max, "public", r.public, "host", c.tag(src))
	return append(outs, Out{src, c.created(r, m)})
}

// created answers the Create req for room r. A Create that carried an
// attempt nonce gets the long Created, echoing that request's nonce (not
// one stored with the room: a retry under a new attempt names the new one)
// and the room's public flag. A Create without one gets the short reply
// the first clients decode.
func (c *Core) created(r *room, req *proto.Create) []byte {
	h := r.members[0]
	out := &proto.Created{
		Code: r.code, Token: h.token, MemberID: 0, MaxPlayers: uint8(r.max),
		TimeoutS: c.timeoutS(), KeepaliveS: c.keepaliveS(),
		PubIP: h.addr.Addr().As4(), PubPort: h.addr.Port()}
	if req.HasNonce {
		out.HasNonce, out.Nonce = true, req.Nonce
		if r.public {
			out.Flags = proto.CreatePublic
		}
	}
	return proto.Encode(out)
}

func (c *Core) doJoin(src netip.AddrPort, m *proto.Join, now time.Time) []Out {
	ip := src.Addr()
	// An exact retry from a console already seated here (its Joined was
	// lost) is answered before any limit: it asks for nothing new. Only a
	// request that matches the room and the seat's own local hint counts.
	if r := c.rooms[m.Code]; r != nil && localOK(m.Local) && m.Mode == r.mode && m.Game == r.game &&
		m.DiscRev == r.rev && m.PackHash == r.hash {
		for _, mm := range r.members {
			if mm.addr == src && mm.local == m.Local {
				mm.lastSeen = now
				return []Out{{src, c.joined(r, mm)}}
			}
		}
	}
	if !c.join.allow(ip, now) {
		return c.refuse(src, proto.KindJoin, proto.ErrRateLimited)
	}
	// Past the global budget of failed joins nobody may try for a moment:
	// the guard against guessing codes from many addresses at once.
	if now.Sub(c.failStart) >= c.cfg.FailInterval {
		c.failStart, c.failCount, c.failLogged = now, 0, false
	}
	if c.failCount >= c.cfg.FailBudget {
		if !c.failLogged {
			c.failLogged = true
			c.cfg.Logger.Warn("too many failed joins, refusing joins briefly", "budget", c.cfg.FailBudget)
		}
		return c.refuse(src, proto.KindJoin, proto.ErrServerBusy)
	}
	// fail refuses a join. guess is true for refusals a code-guesser earns
	// (no such room, mismatches); a full room or a seat limit is not one.
	fail := func(code uint8, guess bool) []Out {
		if guess {
			c.join.penalize(ip, now, c.cfg.JoinFailCost)
			c.failCount++
		}
		c.stats.Refused++
		c.cfg.Logger.Info("join refused", "reason", code, "from", c.tag(src))
		return c.refuse(src, proto.KindJoin, code)
	}
	if !localOK(m.Local) {
		return fail(proto.ErrBadRequest, true)
	}
	r := c.rooms[m.Code]
	if r == nil {
		return fail(proto.ErrNoSuchRoom, true)
	}
	switch {
	case m.Mode != r.mode:
		return fail(proto.ErrModeMismatch, true)
	case m.Game != r.game:
		return fail(proto.ErrGameMismatch, true)
	case m.DiscRev != r.rev:
		return fail(proto.ErrRevisionMismatch, true)
	case m.PackHash != r.hash:
		return fail(proto.ErrPackMismatch, true)
	}
	// Seated here with a different local hint: the seat keeps its own.
	for _, mm := range r.members {
		if mm.addr == src {
			mm.lastSeen = now
			return []Out{{src, c.joined(r, mm)}}
		}
	}
	// Every check of the target room comes before the console leaves the
	// room it is in now, so a refused join costs it nothing.
	if len(r.members) >= r.max {
		return fail(proto.ErrRoomFull, false)
	}
	same := 0
	for _, mm := range r.members {
		if mm.addr.Addr() == ip {
			same++
		}
	}
	if same >= c.cfg.MaxPerIPPerRoom {
		return fail(proto.ErrAddressMembers, false)
	}
	// Ids are never reused in a room, so a delayed "gone" for an old member
	// can never be taken for a newcomer. A room that has used all 255 is spent.
	if r.nextID > 255 {
		return fail(proto.ErrRoomFull, false)
	}
	if cur := c.byAddr[src]; cur != nil && cur != r && cur.members[0].addr == src && len(cur.members) > 1 {
		return fail(proto.ErrHostingGuests, false) // see doCreate
	}
	outs := c.removeAddr(src) // a console is in one room at a time
	id := uint8(r.nextID)
	r.nextID++
	nm := &member{id: id, addr: src, local: m.Local, lastSeen: now}
	randBytes(nm.token[:])
	// Introduce the newcomer to everyone already in the room, and only them.
	r.gen++
	r.members = append(r.members, nm)
	for _, mm := range r.members[:len(r.members)-1] {
		outs = append(outs, Out{mm.addr, proto.Encode(&proto.Peer{Code: r.code, Gen: r.gen, Entry: c.entryFor(r, nm, false, mm)})})
	}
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
		Gen: r.gen, Peers: c.peersFor(r, m)})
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
	return []Out{{src, proto.Encode(&proto.Room{Code: r.code, Gen: r.gen, Peers: c.peersFor(r, m)})}}, true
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
	r.gen++
	gone := c.entryFor(r, m, false, nil)
	gone.Flags |= proto.PeerGone
	for _, o := range r.members {
		e := gone
		if o.addr.Addr() == m.addr.Addr() {
			e.Flags |= proto.PeerSameNAT
		}
		outs = append(outs, Out{o.addr, proto.Encode(&proto.Peer{Code: r.code, Gen: r.gen, Entry: e})})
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
			outs = append(outs, Out{r.members[0].addr, proto.Encode(&proto.Closed{Code: r.code, Reason: proto.ClosedExpired})})
			outs = append(outs, c.removeMember(r, r.members[0], proto.ClosedExpired)...)
			continue
		}
		host := r.members[0]
		if now.Sub(host.lastSeen) > c.cfg.MemberTimeout {
			c.stats.Expired++
			outs = append(outs, Out{host.addr, proto.Encode(&proto.Closed{Code: r.code, Reason: proto.ClosedHostTimeout})})
			outs = append(outs, c.removeMember(r, host, proto.ClosedHostTimeout)...)
			continue
		}
		for _, m := range append([]*member(nil), r.members[1:]...) {
			if now.Sub(m.lastSeen) > c.cfg.MemberTimeout {
				outs = append(outs, Out{m.addr, proto.Encode(&proto.Closed{Code: r.code, Reason: proto.ClosedRemoved})})
				outs = append(outs, c.removeMember(r, m, 0)...)
			}
		}
	}
	if now.Sub(c.limSweep) >= time.Second { // limiter tables are swept here only, never per packet
		c.limSweep = now
		c.create.sweep(now, c.cfg.Logger, "create")
		c.join.sweep(now, c.cfg.Logger, "join")
	}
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
