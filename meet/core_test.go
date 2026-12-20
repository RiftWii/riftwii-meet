// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"math/rand"
	"net/netip"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

type env struct {
	t   *testing.T
	clk *clock
	c   *Core
}

func newEnv(t *testing.T, cfg Config) *env {
	clk := &clock{time.Unix(1_700_000_000, 0)}
	cfg.Now = clk.now
	return &env{t, clk, New(cfg)}
}

func ap(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

var zzCode = proto.Code{'Z', 'Z', 'Z', 'Z', 'Z', 'Z', 'Z', 'Z'}

var game = proto.GameID{'G', 'M', '4', 'E', '0', '1'}

func (e *env) send(from string, m proto.Message) []Out {
	return e.c.Handle(ap(from), proto.Encode(m))
}

// cookieFor runs the challenge round trip.
func (e *env) cookieFor(from string, kind byte) proto.Cookie {
	var req proto.Message = &proto.Join{Code: zzCode, Mode: 1, Game: game}
	if kind == proto.KindCreate {
		req = &proto.Create{Mode: 1, Game: game, MaxPlayers: 2}
	}
	outs := e.send(from, req)
	if len(outs) != 1 {
		e.t.Fatalf("want a challenge, got %d outs", len(outs))
	}
	m, err := proto.Decode(outs[0].Data)
	ch, ok := m.(*proto.Challenge)
	if err != nil || !ok {
		e.t.Fatalf("want a challenge, got %v %v", m, err)
	}
	return ch.Cookie
}

func (e *env) only(outs []Out, to string) proto.Message {
	e.t.Helper()
	for _, o := range outs {
		if o.To == ap(to) {
			m, err := proto.Decode(o.Data)
			if err != nil {
				e.t.Fatal(err)
			}
			return m
		}
	}
	e.t.Fatalf("nothing for %s in %d outs", to, len(outs))
	return nil
}

func (e *env) create(from string, mode uint8, hash uint32, max uint8) proto.Message {
	return e.createL(from, mode, hash, max, proto.Local{})
}

func (e *env) createL(from string, mode uint8, hash uint32, max uint8, l proto.Local) proto.Message {
	ck := e.cookieFor(from, proto.KindCreate)
	return e.only(e.send(from, &proto.Create{Cookie: ck, Mode: mode, Game: game, DiscRev: 0, MaxPlayers: max,
		PackHash: hash, Local: l}), from)
}

func (e *env) joinMsg(from string, j proto.Join) ([]Out, proto.Message) {
	j.Cookie = e.cookieFor(from, proto.KindJoin)
	outs := e.send(from, &j)
	return outs, e.only(outs, from)
}

func mustCreated(t *testing.T, m proto.Message) *proto.Created {
	t.Helper()
	c, ok := m.(*proto.Created)
	if !ok {
		t.Fatalf("want Created, got %+v", m)
	}
	return c
}

func wantErr(t *testing.T, m proto.Message, code uint8) {
	t.Helper()
	e, ok := m.(*proto.Error)
	if !ok || e.Code != code {
		t.Fatalf("want error %d, got %+v", code, m)
	}
}

func TestLifecycle(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	if !proto.ValidCode(c.Code) || c.PubIP != [4]byte{1, 1, 1, 1} || c.PubPort != 1000 {
		t.Fatalf("bad Created %+v", c)
	}
	outs, m := e.joinMsg("2.2.2.2:2000", proto.Join{Code: c.Code, Mode: proto.ModeLAN, Game: game,
		Local: proto.Local{IP: [4]byte{192, 168, 0, 5}, Port: 53780}})
	j := m.(*proto.Joined)
	if j.MemberID != 1 || len(j.Peers) != 1 || j.Peers[0].Flags&proto.PeerHost == 0 ||
		j.Peers[0].PubIP != [4]byte{1, 1, 1, 1} {
		t.Fatalf("bad Joined %+v", j)
	}
	// The host is introduced to the newcomer.
	p := e.only(outs, "1.1.1.1:1000").(*proto.Peer)
	if p.Entry.PubIP != [4]byte{2, 2, 2, 2} || p.Entry.PubPort != 2000 || p.Entry.Local != (proto.Local{}) { // other networks: no local address
		t.Fatalf("bad Peer %+v", p)
	}
	// Keepalive returns the room.
	r := e.only(e.send("2.2.2.2:2000", &proto.Keepalive{Code: c.Code, Token: j.Token, MemberID: 1}), "2.2.2.2:2000").(*proto.Room)
	if len(r.Peers) != 1 {
		t.Fatalf("bad Room %+v", r)
	}
	// A joiner leaving does not close the room; the host hears of it.
	outs = e.send("2.2.2.2:2000", &proto.Leave{Code: c.Code, Token: j.Token, MemberID: 1})
	gone := e.only(outs, "1.1.1.1:1000").(*proto.Peer)
	if gone.Entry.Flags&proto.PeerGone == 0 || e.c.RoomCount() != 1 {
		t.Fatalf("leave: %+v rooms=%d", gone, e.c.RoomCount())
	}
	// Host leaves: room closes.
	e.send("1.1.1.1:1000", &proto.Leave{Code: c.Code, Token: c.Token, MemberID: 0})
	if e.c.RoomCount() != 0 {
		t.Fatal("room still open")
	}
}

func TestHostLeaveClosesForMembers(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	e.joinMsg("2.2.2.2:2000", proto.Join{Code: c.Code, Mode: 1, Game: game})
	e.joinMsg("3.3.3.3:3000", proto.Join{Code: c.Code, Mode: 1, Game: game})
	outs := e.send("1.1.1.1:1000", &proto.Leave{Code: c.Code, Token: c.Token, MemberID: 0})
	for _, a := range []string{"2.2.2.2:2000", "3.3.3.3:3000"} {
		cl, ok := e.only(outs, a).(*proto.Closed)
		if !ok || cl.Reason != proto.ClosedHostLeft {
			t.Fatalf("%s: %+v", a, cl)
		}
	}
}

func TestMismatches(t *testing.T) {
	e := newEnv(t, Config{JoinBurst: 100})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeNetplay, 0xabcd, 2))
	other := proto.GameID{'G', 'A', 'L', 'E', '0', '1'}
	base := proto.Join{Code: c.Code, Mode: proto.ModeNetplay, Game: game, PackHash: 0xabcd}
	try := func(from string, edit func(*proto.Join)) proto.Message {
		j := base
		edit(&j)
		_, m := e.joinMsg(from, j)
		return m
	}
	wantErr(t, try("2.2.2.2:1", func(j *proto.Join) { j.Code = zzCode }), proto.ErrNoSuchRoom)
	wantErr(t, try("2.2.2.2:1", func(j *proto.Join) { j.Mode = proto.ModeLAN }), proto.ErrModeMismatch)
	wantErr(t, try("2.2.2.2:1", func(j *proto.Join) { j.Game = other }), proto.ErrGameMismatch)
	wantErr(t, try("2.2.2.2:1", func(j *proto.Join) { j.DiscRev = 1 }), proto.ErrRevisionMismatch)
	wantErr(t, try("2.2.2.2:1", func(j *proto.Join) { j.PackHash = 1 }), proto.ErrPackMismatch)
	if _, ok := try("2.2.2.2:1", func(*proto.Join) {}).(*proto.Joined); !ok {
		t.Fatal("matching join refused")
	}
	// Room of two is now full.
	wantErr(t, try("3.3.3.3:1", func(*proto.Join) {}), proto.ErrRoomFull)
	// Private local hints only.
	wantErr(t, try("4.4.4.4:1", func(j *proto.Join) { j.Local = proto.Local{IP: [4]byte{8, 8, 8, 8}, Port: 1} }), proto.ErrBadRequest)
	// A pack hash on a LAN room is a bad request.
	ck := e.cookieFor("5.5.5.5:5", proto.KindCreate)
	wantErr(t, e.only(e.send("5.5.5.5:5", &proto.Create{Cookie: ck, Mode: proto.ModeLAN, Game: game, MaxPlayers: 4, PackHash: 7}), "5.5.5.5:5"), proto.ErrBadRequest)
}

func TestCreateValidation(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100})
	for _, max := range []uint8{0, 1, 9, 255} {
		wantErr(t, e.create("1.1.1.1:1", proto.ModeLAN, 0, max), proto.ErrBadRequest)
	}
	wantErr(t, e.create("1.1.1.1:1", 0, 0, 4), proto.ErrBadRequest)
	wantErr(t, e.create("1.1.1.1:1", 9, 0, 4), proto.ErrBadRequest)
	wantErr(t, e.createL("1.1.1.1:1", 1, 0, 4, proto.Local{IP: [4]byte{1, 2, 3, 4}, Port: 5}), proto.ErrBadRequest)
	wantErr(t, e.createL("1.1.1.1:1", 1, 0, 4, proto.Local{IP: [4]byte{10, 0, 0, 1}}), proto.ErrBadRequest)
}

func TestCreateRateLimit(t *testing.T) {
	e := newEnv(t, Config{MaxRoomsPerIP: 100})
	for i := 0; i < 3; i++ {
		mustCreated(t, e.create("1.1.1.1:"+string(rune('1'+i))+"000", proto.ModeLAN, 0, 4))
	}
	wantErr(t, e.create("1.1.1.1:4000", proto.ModeLAN, 0, 4), proto.ErrRateLimited)
	// Another port on the same address shares the limit; another address does not.
	wantErr(t, e.create("1.1.1.1:6000", proto.ModeLAN, 0, 4), proto.ErrRateLimited)
	mustCreated(t, e.create("9.9.9.9:1000", proto.ModeLAN, 0, 4))
	e.clk.advance(31 * time.Second)
	mustCreated(t, e.create("1.1.1.1:5000", proto.ModeLAN, 0, 4))
}

func TestJoinRateLimitAndGuessing(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	bad := zzCode
	refused, limited := 0, 0
	for i := 0; i < 20; i++ {
		_, m := e.joinMsg("6.6.6.6:600", proto.Join{Code: bad, Mode: 1, Game: game})
		switch m.(*proto.Error).Code {
		case proto.ErrNoSuchRoom:
			refused++
		case proto.ErrRateLimited:
			limited++
		}
	}
	// Failures cost extra, so far fewer than the 6-token burst get through.
	if refused > 3 || limited < 17 {
		t.Fatalf("refused=%d limited=%d", refused, limited)
	}
	// A correct code is refused too while the address is limited.
	_, m := e.joinMsg("6.6.6.6:600", proto.Join{Code: c.Code, Mode: 1, Game: game})
	wantErr(t, m, proto.ErrRateLimited)
	// Other addresses are unaffected.
	if _, m := e.joinMsg("7.7.7.7:700", proto.Join{Code: c.Code, Mode: 1, Game: game}); m.Kind() != proto.KindJoined {
		t.Fatalf("%+v", m)
	}
}

func TestCodesAreWellFormedAndUnique(t *testing.T) {
	e := newEnv(t, Config{MaxRooms: 3000})
	seen := map[proto.Code]bool{}
	for i := 0; i < 3000; i++ {
		c, ok := e.c.newCode()
		if !ok || !proto.ValidCode(c) || seen[c] {
			t.Fatalf("bad or repeated code %q", c)
		}
		seen[c] = true
		e.c.rooms[c] = &room{}
	}
}

func TestCaps(t *testing.T) {
	e := newEnv(t, Config{MaxRooms: 3, MaxRoomsPerIP: 2, CreateBurst: 100})
	mustCreated(t, e.create("1.1.1.1:1", proto.ModeLAN, 0, 4))
	mustCreated(t, e.create("1.1.1.1:2", proto.ModeLAN, 0, 4))
	wantErr(t, e.create("1.1.1.1:3", proto.ModeLAN, 0, 4), proto.ErrAddressRooms)
	mustCreated(t, e.create("2.2.2.2:1", proto.ModeLAN, 0, 4))
	wantErr(t, e.create("3.3.3.3:1", proto.ModeLAN, 0, 4), proto.ErrServerBusy)
}

func TestSeatsPerAddress(t *testing.T) {
	e := newEnv(t, Config{JoinBurst: 100, MaxPerIPPerRoom: 2})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 8))
	j := proto.Join{Code: c.Code, Mode: 1, Game: game}
	// The host holds one seat from 1.1.1.1; one more is allowed, the third refused.
	if _, m := e.joinMsg("1.1.1.1:1001", j); m.Kind() != proto.KindJoined {
		t.Fatalf("%+v", m)
	}
	_, m := e.joinMsg("1.1.1.1:1002", j)
	wantErr(t, m, proto.ErrAddressMembers)
}

func TestExpiry(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	_, jm := e.joinMsg("2.2.2.2:2000", proto.Join{Code: c.Code, Mode: 1, Game: game})
	j := jm.(*proto.Joined)
	// Joiner keeps the host alive? No: host stays silent while the joiner pings.
	e.clk.advance(20 * time.Second)
	e.send("2.2.2.2:2000", &proto.Keepalive{Code: c.Code, Token: j.Token, MemberID: 1})
	e.clk.advance(20 * time.Second) // host silent for 40 s
	outs := e.c.Sweep()
	cl, ok := e.only(outs, "2.2.2.2:2000").(*proto.Closed)
	if !ok || cl.Reason != proto.ClosedHostTimeout || e.c.RoomCount() != 0 {
		t.Fatalf("host timeout: %+v rooms=%d", cl, e.c.RoomCount())
	}
	// Silent joiner is dropped, room stays.
	c = mustCreated(t, e.create("3.3.3.3:1", proto.ModeLAN, 0, 4))
	e.joinMsg("4.4.4.4:1", proto.Join{Code: c.Code, Mode: 1, Game: game})
	e.clk.advance(25 * time.Second)
	e.send("3.3.3.3:1", &proto.Keepalive{Code: c.Code, Token: c.Token, MemberID: 0})
	e.clk.advance(10 * time.Second)
	outs = e.c.Sweep()
	if p := e.only(outs, "3.3.3.3:1").(*proto.Peer); p.Entry.Flags&proto.PeerGone == 0 || e.c.RoomCount() != 1 {
		t.Fatalf("joiner timeout: %+v", p)
	}
	// Old rooms close even when everybody is alive.
	e.clk.advance(7 * time.Hour)
	e.send("3.3.3.3:1", &proto.Keepalive{Code: c.Code, Token: c.Token, MemberID: 0})
	e.c.Sweep()
	if e.c.RoomCount() != 0 {
		t.Fatal("room outlived its max age")
	}
	// Limiter tables empty out.
	e.clk.advance(time.Hour)
	e.c.Sweep()
	if len(e.c.create.m) != 0 || len(e.c.join.m) != 0 {
		t.Fatalf("limiters hold %d/%d", len(e.c.create.m), len(e.c.join.m))
	}
}

func TestTokensAndPrivacy(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	// Wrong token, wrong address, wrong member id: nothing but Closed(unknown), never room data.
	for _, from := range []string{"1.1.1.1:1000", "9.9.9.9:9"} {
		bad := c.Token
		bad[0] ^= 1
		for _, k := range []*proto.Keepalive{
			{Code: c.Code, Token: bad, MemberID: 0},
			{Code: c.Code, Token: c.Token, MemberID: 3},
		} {
			outs := e.send(from, k)
			if m := e.only(outs, from); m.Kind() != proto.KindClosed {
				t.Fatalf("leaked %+v", m)
			}
		}
	}
	// Right token from the wrong address.
	if m := e.only(e.send("9.9.9.9:9", &proto.Keepalive{Code: c.Code, Token: c.Token, MemberID: 0}), "9.9.9.9:9"); m.Kind() != proto.KindClosed {
		t.Fatalf("token worked from another address: %+v", m)
	}
	// A leave with a bad token changes nothing.
	e.send("9.9.9.9:9", &proto.Leave{Code: c.Code, Token: c.Token, MemberID: 0})
	if e.c.RoomCount() != 1 {
		t.Fatal("room closed by a stranger")
	}
	// Pushes go to members of that room only.
	d := mustCreated(t, e.create("5.5.5.5:5", proto.ModeLAN, 0, 4))
	outs, _ := e.joinMsg("2.2.2.2:2", proto.Join{Code: c.Code, Mode: 1, Game: game})
	for _, o := range outs {
		if o.To != ap("1.1.1.1:1000") && o.To != ap("2.2.2.2:2") {
			t.Fatalf("sent to outsider %s", o.To)
		}
	}
	_ = d
}

func TestCookieBoundToAddress(t *testing.T) {
	e := newEnv(t, Config{})
	ck := e.cookieFor("1.1.1.1:1000", proto.KindCreate)
	mk := func(from string, ck proto.Cookie) []Out {
		return e.send(from, &proto.Create{Cookie: ck, Mode: 1, Game: game, MaxPlayers: 4})
	}
	for _, from := range []string{"1.1.1.2:1000", "1.1.1.1:1001"} {
		if m := e.only(mk(from, ck), from); m.Kind() != proto.KindChallenge {
			t.Fatalf("%s: stolen cookie accepted", from)
		}
	}
	if m := e.only(mk("1.1.1.1:1000", ck), "1.1.1.1:1000"); m.Kind() != proto.KindCreated {
		t.Fatalf("own cookie refused: %+v", m)
	}
	// Cookies expire after 1x to 2x CookieLife.
	e.clk.advance(3 * time.Minute)
	if m := e.only(mk("1.1.1.1:1000", ck), "1.1.1.1:1000"); m.Kind() != proto.KindChallenge {
		t.Fatalf("stale cookie accepted: %+v", m)
	}
}

// The amplification rule: whatever an unverified address sends, the
// server sends nothing to anyone else and never more bytes back.
func TestNoAmplification(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	rng := rand.New(rand.NewSource(1))
	check := func(pkt []byte) {
		outs := e.c.Handle(ap("6.6.6.6:600"), pkt)
		total := 0
		for _, o := range outs {
			if o.To != ap("6.6.6.6:600") {
				t.Fatalf("unverified packet caused a send to %s", o.To)
			}
			total += len(o.Data)
		}
		if total > len(pkt) {
			t.Fatalf("sent %d bytes for a %d-byte request % x", total, len(pkt), pkt)
		}
	}
	kinds := []byte{proto.KindCreate, proto.KindJoin, proto.KindKeepalive, proto.KindLeave}
	for i := 0; i < 20000; i++ {
		// Well-formed requests with random fields, a valid room code, no valid cookie.
		var m proto.Message
		var ck proto.Cookie
		rng.Read(ck[:])
		var tok proto.Token
		rng.Read(tok[:])
		switch kinds[rng.Intn(len(kinds))] {
		case proto.KindCreate:
			cr := &proto.Create{Cookie: ck, Mode: uint8(rng.Intn(3)), Game: game, MaxPlayers: uint8(rng.Intn(10)),
				HasNonce: rng.Intn(2) == 0}
			rng.Read(cr.Nonce[:])
			m = cr
		case proto.KindJoin:
			m = &proto.Join{Cookie: ck, Code: c.Code, Mode: 1, Game: game}
		case proto.KindKeepalive:
			m = &proto.Keepalive{Code: c.Code, Token: tok, MemberID: uint8(rng.Intn(3))}
		default:
			m = &proto.Leave{Code: c.Code, Token: tok}
		}
		check(proto.Encode(m))
		// Plus raw garbage.
		g := make([]byte, rng.Intn(80))
		rng.Read(g)
		check(g)
	}
	// Short requests get nothing.
	if outs := e.send("6.6.6.6:600", &proto.Challenge{}); outs != nil {
		t.Fatal("answered a server-only kind")
	}
	if outs := e.c.Handle(ap("6.6.6.6:600"), proto.Encode(&proto.Challenge{})[:20]); outs != nil {
		t.Fatal("answered a short datagram")
	}
}

func TestEnforceDirectly(t *testing.T) {
	e := newEnv(t, Config{})
	src := ap("6.6.6.6:600")
	outs := []Out{{src, make([]byte, 20)}, {src, make([]byte, 20)}, {ap("7.7.7.7:7"), make([]byte, 1)}}
	got := e.c.enforce(src, 30, false, outs)
	if len(got) != 1 {
		t.Fatalf("kept %d", len(got))
	}
	if len(e.c.enforce(src, 30, true, outs)) != 3 {
		t.Fatal("verified sources must not be cut")
	}
}

// Two consoles behind one router share a public address; they must be
// introduced by their local addresses too (no hairpin NAT at home).
func TestSameNAT(t *testing.T) {
	e := newEnv(t, Config{})
	hl := proto.Local{IP: [4]byte{192, 168, 1, 10}, Port: 53780}
	jl := proto.Local{IP: [4]byte{192, 168, 1, 11}, Port: 53780}
	c := mustCreated(t, e.createL("1.1.1.1:1000", proto.ModeLAN, 0, 4, hl))
	outs, m := e.joinMsg("1.1.1.1:2000", proto.Join{Code: c.Code, Mode: 1, Game: game, Local: jl})
	j := m.(*proto.Joined)
	if j.Peers[0].Flags&proto.PeerSameNAT == 0 || j.Peers[0].Local != hl {
		t.Fatalf("joiner told %+v", j.Peers[0])
	}
	p := e.only(outs, "1.1.1.1:1000").(*proto.Peer)
	if p.Entry.Flags&proto.PeerSameNAT == 0 || p.Entry.Local != jl || p.Entry.PubIP != [4]byte{1, 1, 1, 1} {
		t.Fatalf("host told %+v", p.Entry)
	}
	// A third console elsewhere is not told "same NAT" and still gets the hints.
	_, m = e.joinMsg("3.3.3.3:3000", proto.Join{Code: c.Code, Mode: 1, Game: game})
	for _, pe := range m.(*proto.Joined).Peers {
		if pe.Flags&proto.PeerSameNAT != 0 {
			t.Fatalf("different NAT flagged: %+v", pe)
		}
	}
	// Keepalive rooms agree.
	r := e.only(e.send("1.1.1.1:1000", &proto.Keepalive{Code: c.Code, Token: c.Token}), "1.1.1.1:1000").(*proto.Room)
	flags := map[uint8]uint8{}
	for _, pe := range r.Peers {
		flags[pe.ID] = pe.Flags
	}
	if flags[1]&proto.PeerSameNAT == 0 || flags[2]&proto.PeerSameNAT != 0 {
		t.Fatalf("room flags %v", flags)
	}
}

func TestLogsHoldNoAddress(t *testing.T) {
	var buf lockedBuf
	e := newEnv(t, Config{Logger: newTestLogger(&buf, false)})
	c := mustCreated(t, e.create("203.0.113.77:1000", proto.ModeLAN, 0, 4))
	e.joinMsg("198.51.100.9:2000", proto.Join{Code: c.Code, Mode: 1, Game: game})
	e.joinMsg("198.51.100.9:2000", proto.Join{Code: zzCode, Mode: 1, Game: game})
	s := buf.String()
	if s == "" {
		t.Fatal("nothing logged")
	}
	for _, bad := range []string{"203.0.113", "198.51.100", string(c.Code[:])} {
		if contains(s, bad) {
			t.Fatalf("log contains %q:\n%s", bad, s)
		}
	}
}
