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
