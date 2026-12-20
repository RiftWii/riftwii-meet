// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

// A console behaves the way a Wii will: one UDP socket for the server and
// for its peers, the cookie round trip, keepalives, and Punch probes. It
// talks only to the server it was given and to peer addresses that server
// reported (a local address only with the same-NAT flag, and only if it is
// a private one).

const (
	punchEvery = 100 * time.Millisecond
	punchFor   = 5 * time.Second
)

type peer struct {
	entry  proto.PeerEntry
	direct bool
}

type console struct {
	name   string
	conn   *net.UDPConn
	server netip.AddrPort
	logf   func(format string, a ...any)

	replies chan proto.Message

	mu         sync.Mutex
	cookies    map[byte]proto.Cookie
	code       proto.Code
	id         uint8
	token      proto.Token
	keepaliveS uint16
	inRoom     bool
	peers      map[uint8]*peer
	gone       map[uint8]bool
	closed     *proto.Closed
	// legacyCreate sends the first clients' Create, with no attempt nonce,
	// to check that the server still answers it with the short Created.
	legacyCreate bool

	// Roster order: snapGen is the generation of the last full list applied
	// (Joined or Room), maxGen the highest generation seen in anything.
	haveGen bool
	snapGen uint16
	maxGen  uint16
}

// newerGen reports whether a is after b in wrapping 16-bit order.
func newerGen(a, b uint16) bool { return int16(a-b) > 0 }

func newConsole(name, server string, logf func(string, ...any)) (*console, error) {
	return newConsoleOn(name, server, 0, logf)
}

// newConsoleOn binds the console's one socket to port (0: any), so an
// address reported to the server can be true.
func newConsoleOn(name, server string, port uint16, logf func(string, ...any)) (*console, error) {
	sa, err := net.ResolveUDPAddr("udp4", server)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
	if err != nil {
		return nil, err
	}
	c := &console{name: name, conn: conn, logf: logf, replies: make(chan proto.Message, 16),
		server:  netip.AddrPortFrom(sa.AddrPort().Addr().Unmap(), sa.AddrPort().Port()),
		cookies: map[byte]proto.Cookie{}, peers: map[uint8]*peer{}, gone: map[uint8]bool{}}
	go c.readLoop()
	return c, nil
}

// lanLocal finds this machine's own IPv4 address on the interface that
// reaches the server (a UDP "connect" sends nothing) and pairs it with the
// socket's real port, as a Wii would. It reports nothing unless the address
// is private (or link-local).
func (c *console) lanLocal() (proto.Local, bool) {
	probe, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(c.server))
	if err != nil {
		return proto.Local{}, false
	}
	defer probe.Close()
	ua, ok := probe.LocalAddr().(*net.UDPAddr)
	if !ok {
		return proto.Local{}, false
	}
	ip, ok := netip.AddrFromSlice(ua.IP)
	if !ok || !ip.Unmap().Is4() {
		return proto.Local{}, false
	}
	ip = ip.Unmap()
	if !ip.IsPrivate() && !ip.IsLinkLocalUnicast() {
		return proto.Local{}, false
	}
	return proto.Local{IP: ip.As4(), Port: c.localPort()}, true
}

func (c *console) close()            { c.conn.Close() }
func (c *console) localPort() uint16 { return uint16(c.conn.LocalAddr().(*net.UDPAddr).Port) }

func (c *console) send(m proto.Message) { c.sendTo(c.server, proto.Encode(m)) }

func (c *console) sendTo(to netip.AddrPort, b []byte) {
	c.conn.WriteToUDPAddrPort(b, to)
}

func (c *console) readLoop() {
	buf := make([]byte, 512)
	for {
		n, from, err := c.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		m, err := proto.Decode(buf[:n])
		if err != nil {
			continue
		}
		if from == c.server {
			c.fromServer(m)
		} else if p, ok := m.(*proto.Punch); ok {
			c.onPunch(from, p)
		}
	}
}

func (c *console) fromServer(m proto.Message) {
	switch m := m.(type) {
	case *proto.Peer:
		if c.inCode(m.Code) {
			c.onPeer(m)
		}
	case *proto.Room:
		if c.inCode(m.Code) {
			c.onRoom(m)
		}
	case *proto.Closed:
		c.mu.Lock()
		if m.Code == c.code && c.inRoom {
			c.closed = m
			c.inRoom = false
		}
		c.mu.Unlock()
		c.logf("%s: room closed by the server (reason %d)", c.name, m.Reason)
	default:
		select {
		case c.replies <- m:
		default:
		}
	}
}

func (c *console) inCode(code proto.Code) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inRoom && c.code == code
}

func addrOf(ip [4]byte, port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.AddrFrom4(ip), port)
}

// targets lists where to Punch a peer: its public address, and its local
// address only with the same-NAT flag, only if private, only on its port.
func targets(e proto.PeerEntry) []netip.AddrPort {
	out := []netip.AddrPort{addrOf(e.PubIP, e.PubPort)}
	if e.Flags&proto.PeerSameNAT != 0 && e.Local.IP != [4]byte{} && e.Local.Port != 0 {
		ip := netip.AddrFrom4(e.Local.IP)
		if ip.IsPrivate() || ip.IsLinkLocalUnicast() {
			out = append(out, addrOf(e.Local.IP, e.Local.Port))
		}
	}
	return out
}

func (c *console) updateEntry(e proto.PeerEntry) {
	c.mu.Lock()
	if e.Flags&proto.PeerGone != 0 {
		delete(c.peers, e.ID)
		c.gone[e.ID] = true
		c.mu.Unlock()
		c.logf("%s: member %d is gone", c.name, e.ID)
		return
	}
	if c.gone[e.ID] {
		// An authoritative PeerGone was seen. Ids are never reused in a
		// room, so this is a late or reordered message about a member
		// who has left: ignore it.
		c.mu.Unlock()
		return
	}
	if p := c.peers[e.ID]; p != nil {
		p.entry = e
		c.mu.Unlock()
		return
	}
	c.peers[e.ID] = &peer{entry: e}
	c.mu.Unlock()
	c.logf("%s: peer %d at %s (flags %d)", c.name, e.ID, addrOf(e.PubIP, e.PubPort), e.Flags)
	go c.punchLoop(e.ID)
}

func (c *console) punchLoop(id uint8) {
	start := time.Now()
	for time.Since(start) < punchFor {
		c.mu.Lock()
		p := c.peers[id]
		if p == nil || p.direct || !c.inRoom {
			c.mu.Unlock()
			return
		}
		ts := targets(p.entry)
		pk := &proto.Punch{Code: c.code, MemberID: c.id, Token: p.entry.Pair}
		c.mu.Unlock()
		rand.Read(pk.Nonce[:])
		for _, t := range ts {
			c.sendTo(t, proto.Encode(pk))
		}
		time.Sleep(punchEvery)
	}
	c.mu.Lock()
	p := c.peers[id]
	failed := p != nil && !p.direct
	c.mu.Unlock()
	if failed {
		c.logf("%s: NO DIRECT PATH to member %d after %v", c.name, id, punchFor)
	}
}

func (c *console) onPunch(from netip.AddrPort, p *proto.Punch) {
	c.mu.Lock()
	// Only peers the server named, and only from an address the server gave
	// for that member: two members may report the same private address
	// (separate homes behind one carrier-grade NAT), so the check goes by
	// the member ID the Punch names, not by the address alone.
	id := p.MemberID
	pe := c.peers[id]
	if pe == nil || p.Code != c.code || p.Token != pe.entry.Pair || !slices.Contains(targets(pe.entry), from) {
		c.mu.Unlock()
		return
	}
	first := !pe.direct
	pe.direct = true
	me := c.id
	c.mu.Unlock()
	if p.Flags&1 == 0 {
		r := &proto.Punch{Code: p.Code, MemberID: me, Flags: 1, Token: p.Token, Nonce: p.Nonce}
		c.sendTo(from, proto.Encode(r))
	}
	if first {
		c.logf("%s: DIRECT OK %s (member %d)", c.name, from, id)
	}
}

var errNoReply = errors.New("no reply from the server")

// request sends build(cookie) and waits for the answer, doing the cookie
// round trip and retransmitting like a console would. A reply for which
// stale (if given) is true belongs to an earlier attempt and is dropped.
func (c *console) request(kind byte, build func(proto.Cookie) proto.Message, stale func(proto.Message) bool) (proto.Message, error) {
	for len(c.replies) > 0 {
		<-c.replies
	}
	for attempt := 0; attempt < 6; attempt++ {
		c.mu.Lock()
		ck := c.cookies[kind]
		c.mu.Unlock()
		c.send(build(ck))
		deadline := time.After(700 * time.Millisecond)
	wait:
		for {
			select {
			case m := <-c.replies:
				if ch, ok := m.(*proto.Challenge); ok {
					c.mu.Lock()
					c.cookies[kind] = ch.Cookie
					c.mu.Unlock()
					break wait
				}
				if stale != nil && stale(m) {
					c.logf("%s: dropped a %T for an earlier attempt", c.name, m)
					continue
				}
				return m, nil
			case <-deadline:
				break wait
			}
		}
	}
	return nil, errNoReply
}

func (c *console) doCreate(mode, rev, max uint8, game proto.GameID, hash uint32, local proto.Local, public bool) (*proto.Created, uint8, error) {
	t0 := time.Now()
	var flags uint8
	if public {
		flags = proto.CreatePublic
	}
	// One nonce per attempt: retransmits of this Create carry the same one,
	// and only a Created that echoes it (and the public flag asked for) is
	// the answer to this attempt, as a console checks it.
	var nonce [proto.NonceLen]byte
	if _, err := rand.Read(nonce[:]); err != nil { // crypto/rand
		return nil, 0, err
	}
	m, err := c.request(proto.KindCreate, func(ck proto.Cookie) proto.Message {
		return &proto.Create{Cookie: ck, Mode: mode, Game: game, DiscRev: rev, MaxPlayers: max, PackHash: hash, Local: local, Flags: flags,
			HasNonce: !c.legacyCreate, Nonce: nonce}
	}, func(m proto.Message) bool {
		cd, ok := m.(*proto.Created)
		// A version 1 console cannot tell attempts apart; a long Created can
		// only answer some other (version 2) request, so it is dropped too.
		return ok && cd.HasNonce && (c.legacyCreate || cd.Nonce != nonce || cd.Flags != flags)
	})
	if err != nil {
		return nil, 0, err
	}
	switch m := m.(type) {
	case *proto.Created:
		switch {
		case c.legacyCreate && m.HasNonce:
			return nil, 0, errors.New("a Create without a nonce got the long Created, which the first Wii clients refuse")
		case !c.legacyCreate && !m.HasNonce:
			return nil, 0, errors.New("the Created does not echo the attempt nonce (a server older than protocol version 2?)")
		case !c.legacyCreate && (m.Nonce != nonce || m.Flags != flags):
			return nil, 0, fmt.Errorf("the Created is for another attempt (nonce %x, flags %d; sent %x, %d)", m.Nonce, m.Flags, nonce, flags)
		}
		c.mu.Lock()
		c.code, c.id, c.token, c.keepaliveS, c.inRoom = m.Code, m.MemberID, m.Token, m.KeepaliveS, true
		c.peers, c.gone, c.closed = map[uint8]*peer{}, map[uint8]bool{}, nil
		c.haveGen, c.snapGen, c.maxGen = true, 0, 0 // a new room starts at generation 0
		c.mu.Unlock()
		c.logf("%s: created room %s in %v; the server sees us as %s; reporting local %s", c.name, proto.FormatCode(m.Code),
			time.Since(t0).Round(time.Millisecond), addrOf(m.PubIP, m.PubPort), localStr(local))
		return m, 0, nil
	case *proto.Error:
		return nil, m.Code, nil
	}
	return nil, 0, fmt.Errorf("unexpected reply %T", m)
}

func (c *console) doJoin(code proto.Code, mode, rev uint8, game proto.GameID, hash uint32, local proto.Local) (*proto.Joined, uint8, error) {
	t0 := time.Now()
	m, err := c.request(proto.KindJoin, func(ck proto.Cookie) proto.Message {
		return &proto.Join{Cookie: ck, Code: code, Mode: mode, Game: game, DiscRev: rev, PackHash: hash, Local: local}
	}, nil)
	if err != nil {
		return nil, 0, err
	}
	switch m := m.(type) {
	case *proto.Joined:
		c.mu.Lock()
		fresh := !c.inRoom || c.code != m.Code
		if fresh {
			c.peers, c.gone, c.closed = map[uint8]*peer{}, map[uint8]bool{}, nil
			c.haveGen = false
		}
		if !c.haveGen || !newerGen(c.snapGen, m.Gen) {
			c.snapGen = m.Gen
			if !c.haveGen || newerGen(m.Gen, c.maxGen) {
				c.maxGen = m.Gen
			}
			c.haveGen = true
		}
		c.code, c.id, c.token, c.keepaliveS, c.inRoom = m.Code, m.MemberID, m.Token, m.KeepaliveS, true
		c.mu.Unlock()
		c.logf("%s: joined %s as member %d in %v; the server sees us as %s; reporting local %s", c.name, proto.FormatCode(m.Code),
			m.MemberID, time.Since(t0).Round(time.Millisecond), addrOf(m.PubIP, m.PubPort), localStr(local))
		for _, e := range m.Peers {
			c.updateEntry(e)
		}
		return m, 0, nil
	case *proto.Error:
		return nil, m.Code, nil
	}
	return nil, 0, fmt.Errorf("unexpected reply %T", m)
}

func (c *console) keepalive() {
	c.mu.Lock()
	k := &proto.Keepalive{Code: c.code, Token: c.token, MemberID: c.id}
	c.mu.Unlock()
	c.send(k)
}

func (c *console) leave() {
	c.mu.Lock()
	l := &proto.Leave{Code: c.code, Token: c.token, MemberID: c.id}
	c.inRoom = false
	c.mu.Unlock()
	c.send(l)
}

// waitFor polls cond until it holds or d passes.
func waitFor(d time.Duration, cond func() bool) bool {
	end := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (c *console) peerIDs() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []int
	for id := range c.peers {
		ids = append(ids, int(id))
	}
	sort.Ints(ids)
	return ids
}

func (c *console) peerEntry(id uint8) (proto.PeerEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.peers[id]; p != nil {
		return p.entry, true
	}
	return proto.PeerEntry{}, false
}

func (c *console) directCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, p := range c.peers {
		if p.direct {
			n++
		}
	}
	return n
}

func (c *console) wasGone(id uint8) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gone[id]
}

func (c *console) closedMsg() *proto.Closed {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// entryWith builds a peer entry for tests.
func entryWith(flags uint8, localIP string, port uint16) proto.PeerEntry {
	ip := netip.MustParseAddr(localIP).As4()
	return proto.PeerEntry{ID: 1, Flags: flags, PubIP: [4]byte{1, 2, 3, 4}, PubPort: 5000,
		Local: proto.Local{IP: ip, Port: port}}
}

func localStr(l proto.Local) string {
	if l.IP == [4]byte{} {
		return "none"
	}
	return addrOf(l.IP, l.Port).String()
}

// onPeer applies one membership change. A "gone" is final. A join that is
// not newer than the last full list is already reflected in it (the member
// is there, or has since left), so it is ignored.
func (c *console) onPeer(m *proto.Peer) {
	c.mu.Lock()
	if !c.haveGen || newerGen(m.Gen, c.maxGen) {
		c.maxGen = m.Gen
	}
	stale := c.haveGen && m.Entry.Flags&proto.PeerGone == 0 && !newerGen(m.Gen, c.snapGen)
	c.mu.Unlock()
	if !stale {
		c.updateEntry(m.Entry)
	}
}

// onRoom applies a full member list. One older than the last full list is
// ignored. One older than something else seen (a Peer change) still adds
// who it lists but does not remove anyone, since it may predate that change.
func (c *console) onRoom(m *proto.Room) {
	c.mu.Lock()
	if c.haveGen && newerGen(c.snapGen, m.Gen) {
		c.mu.Unlock()
		return
	}
	complete := !c.haveGen || !newerGen(c.maxGen, m.Gen)
	c.snapGen = m.Gen
	if !c.haveGen || newerGen(m.Gen, c.maxGen) {
		c.maxGen = m.Gen
	}
	c.haveGen = true
	c.mu.Unlock()
	present := map[uint8]bool{}
	for _, e := range m.Peers {
		present[e.ID] = true
		c.updateEntry(e)
	}
	if !complete {
		return
	}
	c.mu.Lock()
	var missing []uint8
	for id := range c.peers {
		if !present[id] {
			missing = append(missing, id)
		}
	}
	for _, id := range missing {
		// Inferred from absence only: no tombstone.
		delete(c.peers, id)
	}
	c.mu.Unlock()
	for _, id := range missing {
		c.logf("%s: member %d is not in the room any more", c.name, id)
	}
}
