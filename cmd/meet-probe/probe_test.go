// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/meet"
	"github.com/RiftWii/riftwii-meet/proto"
)

// startServer returns the UDP address and the HTTP list URL.
func startServer(t *testing.T, cfg meet.Config) (string, string) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	core := meet.New(cfg)
	web := httptest.NewServer(meet.NewHTTPHandler(core, ""))
	go func() { meet.Serve(ctx, conn, core); close(done) }()
	t.Cleanup(func() { cancel(); <-done; conn.Close(); web.Close() })
	return conn.LocalAddr().String(), web.URL
}

// The same limits the README gives for running the selftest.
var roomy = meet.Config{CreateBurst: 20, JoinBurst: 100, JoinEvery: 100 * time.Millisecond, FailBudget: 1000,
	SnapshotEvery: 200 * time.Millisecond}

func TestSelftestPassesAgainstARealServer(t *testing.T) {
	var out bytes.Buffer
	udp, web := startServer(t, roomy)
	ok := runSelftest(udp, web, &out)
	t.Log("\n" + out.String())
	if !ok || strings.Contains(out.String(), "FAIL") {
		t.Fatal("selftest failed")
	}
	if n := strings.Count(out.String(), "PASS"); n < 16 {
		t.Fatalf("only %d steps passed", n)
	}
}

func TestSelftestFailsWhenTheLimitsAreTight(t *testing.T) {
	// Default limits run out before the script does: it must say FAIL and return false.
	var out bytes.Buffer
	udp, web := startServer(t, meet.Config{})
	if runSelftest(udp, web, &out) {
		t.Fatalf("passed against default limits?\n%s", out.String())
	}
	if !strings.Contains(out.String(), "FAIL") {
		t.Fatal("no FAIL printed")
	}
}

func TestLocalTargetsOnlyWithTheFlag(t *testing.T) {
	// Covered through targets(): see below.
	e := entryWith(0, "192.168.1.5", 53780)
	if n := len(targets(e)); n != 1 {
		t.Fatalf("%d targets without the flag", n)
	}
	e = entryWith(4, "192.168.1.5", 53780)
	if n := len(targets(e)); n != 2 {
		t.Fatalf("%d targets with the flag", n)
	}
	e = entryWith(4, "8.8.8.8", 53780) // not private: never probed
	if n := len(targets(e)); n != 1 {
		t.Fatalf("probed a public local address")
	}
}

func TestRoomsCommandPrintsTheList(t *testing.T) {
	udp, web := startServer(t, roomy)
	c, err := newConsole("t", udp, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if _, ec, err := c.doCreate(1, 0, 4, gGame, 0, noLoc, true); err != nil || ec != 0 {
		t.Fatal(ec, err)
	}
	var out bytes.Buffer
	if !waitFor(5*time.Second, func() bool {
		out.Reset()
		return printRooms(web, "", &out) == 0 && strings.Contains(out.String(), "GM4E01")
	}) {
		t.Fatalf("list never showed the room:\n%s", out.String())
	}
	if printRooms("ftp://x", "", &out) == 0 || printRooms(web, "bad!", &out) == 0 {
		t.Fatal("bad input accepted")
	}
}

func TestLocalAddressIsTheSocketsOwn(t *testing.T) {
	udp, _ := startServer(t, roomy)
	c, err := newConsole("t", udp, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	// A loopback route has no private LAN address: nothing is reported.
	if l, ok := c.lanLocal(); ok {
		t.Fatalf("reported %v for a loopback server", l)
	}
	port := c.localPort()
	c.close()
	// -local binds the socket to the port asked for.
	c2, err := newConsoleOn("t", udp, port, func(string, ...any) {})
	if err != nil {
		t.Skip("port taken again:", err)
	}
	defer c2.close()
	if c2.localPort() != port {
		t.Fatalf("bound %d, asked for %d", c2.localPort(), port)
	}
	if _, err := parseLocal("8.8.8.8:5"); err == nil {
		t.Fatal("public -local accepted")
	}
	if l, err := parseLocal("192.168.1.20:53780"); err != nil || l.Port != 53780 {
		t.Fatalf("%v %v", l, err)
	}
}

// A Room reply is the whole membership: a member missing from it is dropped
// even when its PeerGone push never arrived.
func TestRoomReplyDropsMissingPeers(t *testing.T) {
	c, err := newConsole("t", "127.0.0.1:9", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	code := proto.Code{'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'}
	c.mu.Lock()
	c.code, c.inRoom = code, true
	c.mu.Unlock()
	a := proto.PeerEntry{ID: 1, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40001}
	b := proto.PeerEntry{ID: 2, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40002}
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a, b}})
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a}})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peers[2] != nil {
		t.Fatal("member 2 was not dropped")
	}
	if c.gone[2] {
		t.Fatal("absence from a Room reply must not be a tombstone")
	}
	c.mu.Unlock()
	c.onPunch(addrOf(b.PubIP, b.PubPort), &proto.Punch{Code: code, MemberID: 2, Flags: 1})
	c.mu.Lock()
	if c.peers[2] != nil {
		t.Fatal("a Punch from member 2 was accepted after it left")
	}
	if c.peers[1] == nil {
		t.Fatal("member 1 was dropped")
	}
}

// Two members may report the same private address (separate homes behind one
// carrier-grade NAT): a Punch is checked against the member it names, so the
// second report doesn't take the first member's address away.
func TestSharedPrivateAddressKeepsBothPeers(t *testing.T) {
	c, err := newConsole("t", "127.0.0.1:9", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	code := proto.Code{'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'}
	c.mu.Lock()
	c.code, c.inRoom = code, true
	c.mu.Unlock()
	lan := proto.Local{IP: [4]byte{192, 168, 1, 2}, Port: 53780}
	a := proto.PeerEntry{ID: 1, Flags: proto.PeerSameNAT, PubIP: [4]byte{203, 0, 113, 1}, PubPort: 40001, Local: lan}
	b := proto.PeerEntry{ID: 2, Flags: proto.PeerSameNAT, PubIP: [4]byte{203, 0, 113, 1}, PubPort: 40002, Local: lan}
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a, b}})
	from := addrOf(lan.IP, lan.Port)
	c.onPunch(from, &proto.Punch{Code: code, MemberID: 1, Flags: 1})                       // a reply: nothing is sent back
	c.onPunch(addrOf(b.PubIP, b.PubPort), &proto.Punch{Code: code, MemberID: 1, Flags: 1}) // member 2's address, member 1's ID
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.peers[1].direct {
		t.Fatal("member 1's Punch from the shared private address was refused")
	}
	if c.peers[2].direct {
		t.Fatal("member 2 marked direct without a Punch naming it")
	}
}

func TestLateEntryAfterPeerGoneIsIgnored(t *testing.T) {
	c, err := newConsole("t", "127.0.0.1:9", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	code := proto.Code{'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'}
	c.mu.Lock()
	c.code, c.inRoom = code, true
	c.mu.Unlock()
	a := proto.PeerEntry{ID: 1, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40001}
	c.fromServer(&proto.Peer{Code: code, Entry: a})
	gone := a
	gone.Flags = proto.PeerGone
	c.fromServer(&proto.Peer{Code: code, Entry: gone})
	// A delayed Peer push and an old Room snapshot arrive after the departure.
	c.fromServer(&proto.Peer{Code: code, Entry: a})
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a}})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peers[1] != nil || !c.gone[1] {
		t.Fatal("a departed member came back")
	}
}

func TestInferredAbsenceCanBeUndoneByANewerSnapshot(t *testing.T) {
	c, err := newConsole("t", "127.0.0.1:9", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	code := proto.Code{'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'}
	c.mu.Lock()
	c.code, c.inRoom = code, true
	c.mu.Unlock()
	a := proto.PeerEntry{ID: 1, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40001}
	b := proto.PeerEntry{ID: 2, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40002}
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a, b}})
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a}}) // an older snapshot, late
	c.fromServer(&proto.Room{Code: code, Peers: []proto.PeerEntry{a, b}})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peers[2] == nil {
		t.Fatal("member 2 was lost for good on an inference")
	}
}

func testConsole(t *testing.T) (*console, proto.Code) {
	c, err := newConsole("t", "127.0.0.1:9", func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	code := proto.Code{'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'}
	c.mu.Lock()
	c.code, c.inRoom, c.haveGen = code, true, true
	c.mu.Unlock()
	return c, code
}

// C: roster generations keep an old list from undoing a newer change, and
// a late join from undoing a later list.
func TestRosterGenerationOrder(t *testing.T) {
	c, code := testConsole(t)
	a := proto.PeerEntry{ID: 1, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40001}
	b := proto.PeerEntry{ID: 2, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40002}
	has := func(id uint8) bool { c.mu.Lock(); defer c.mu.Unlock(); return c.peers[id] != nil }

	// Peer(join b, gen 2) first, then an OLDER Room (gen 1, only a): b must stay.
	c.fromServer(&proto.Room{Code: code, Gen: 1, Peers: []proto.PeerEntry{a}})
	c.fromServer(&proto.Peer{Code: code, Gen: 2, Entry: b})
	c.fromServer(&proto.Room{Code: code, Gen: 1, Peers: []proto.PeerEntry{a}})
	if !has(1) || !has(2) {
		t.Fatalf("an older Room removed a member a newer Peer introduced")
	}
	// A Room newer than the Peer that lists only a means b left: b goes.
	c.fromServer(&proto.Room{Code: code, Gen: 3, Peers: []proto.PeerEntry{a}})
	if !has(1) || has(2) {
		t.Fatal("a newer Room did not remove the departed member")
	}
	// The Peer(join b, gen 2) arrives again, late: it is older than the Room, ignored.
	c.fromServer(&proto.Peer{Code: code, Gen: 2, Entry: b})
	if has(2) {
		t.Fatal("a late join resurrected a member a newer Room had dropped")
	}
	// An older Room is ignored altogether.
	c.fromServer(&proto.Room{Code: code, Gen: 2, Peers: []proto.PeerEntry{a, b}})
	if has(2) {
		t.Fatal("an older Room was applied")
	}
	// Wrap-around: generation 0 is after 65535.
	if !newerGen(0, 65535) || newerGen(65535, 0) {
		t.Fatal("generation order does not wrap")
	}
}

// D: a Punch must carry the pair secret from the server.
func TestPunchNeedsThePairSecret(t *testing.T) {
	c, code := testConsole(t)
	secret := [8]byte{1, 2, 3, 4, 5, 6, 7, 8}
	e := proto.PeerEntry{ID: 1, PubIP: [4]byte{127, 0, 0, 1}, PubPort: 40001, Pair: secret}
	c.fromServer(&proto.Room{Code: code, Gen: 1, Peers: []proto.PeerEntry{e}})
	from := addrOf(e.PubIP, e.PubPort)
	direct := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.peers[1].direct }
	c.onPunch(from, &proto.Punch{Code: code, MemberID: 1, Flags: 1}) // no secret
	c.onPunch(from, &proto.Punch{Code: code, MemberID: 1, Flags: 1, Token: [8]byte{9}})
	if direct() {
		t.Fatal("a Punch without the pair secret was accepted")
	}
	c.onPunch(from, &proto.Punch{Code: code, MemberID: 1, Flags: 1, Token: secret})
	if !direct() {
		t.Fatal("a Punch with the pair secret was refused")
	}
}

// A Created for an earlier attempt (another nonce), or with the wrong
// public flag, that arrives while a Create waits is dropped, and the Created for this attempt is still taken.
func TestStaleCreatedIsDropped(t *testing.T) {
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	defer srv.Close()
	go func() {
		buf := make([]byte, 512)
		n, from, err := srv.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		m, err := proto.Decode(buf[:n])
		cr, ok := m.(*proto.Create)
		if err != nil || !ok || !cr.HasNonce {
			return
		}
		reply := func(code string, nonce [proto.NonceLen]byte, flags uint8) {
			c := &proto.Created{Token: proto.Token{1}, MaxPlayers: 4, TimeoutS: 30, KeepaliveS: 10,
				HasNonce: true, Nonce: nonce, Flags: flags}
			copy(c.Code[:], code)
			srv.WriteToUDPAddrPort(proto.Encode(c), from)
		}
		stale := cr.Nonce
		stale[0] ^= 0xff
		reply("STALE222", stale, cr.Flags)
		reply("FLAG4444", cr.Nonce, cr.Flags^proto.CreatePublic) // right nonce, wrong public flag
		time.Sleep(50 * time.Millisecond)
		reply("FRESH333", cr.Nonce, cr.Flags)
	}()
	c, err := newConsole("host", srv.LocalAddr().String(), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	cr, ec, err := c.doCreate(proto.ModeLAN, 0, 4, gGame, 0, noLoc, false)
	if err != nil || ec != 0 || cr == nil || string(cr.Code[:]) != "FRESH333" {
		t.Fatalf("got %+v %d %v, want the FRESH333 room", cr, ec, err)
	}
}
