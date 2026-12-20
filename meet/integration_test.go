// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

type udpClient struct {
	t *testing.T
	c *net.UDPConn
	s *net.UDPAddr
}

func newClient(t *testing.T, s *net.UDPAddr) *udpClient {
	c, err := net.DialUDP("udp4", nil, s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &udpClient{t, c, s}
}

func (u *udpClient) send(m proto.Message) { u.c.Write(proto.Encode(m)) }

func (u *udpClient) recv() proto.Message {
	u.t.Helper()
	buf := make([]byte, 512)
	u.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := u.c.Read(buf)
	if err != nil {
		u.t.Fatal("recv:", err)
	}
	m, err := proto.Decode(buf[:n])
	if err != nil {
		u.t.Fatal(err)
	}
	return m
}

// cookie sends a throwaway first request and returns the challenge cookie.
func (u *udpClient) cookie(kind byte) proto.Cookie {
	if kind == proto.KindJoin {
		u.send(&proto.Join{Code: zzCode, Mode: 1, Game: game})
	} else {
		u.send(&proto.Create{Mode: 1, Game: game, MaxPlayers: 2})
	}
	return u.recv().(*proto.Challenge).Cookie
}

func TestTwoClientsOverLoopback(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	core := New(Config{CreateEvery: time.Millisecond, JoinEvery: time.Millisecond})
	go func() { done <- Serve(ctx, conn, core) }()
	srv := conn.LocalAddr().(*net.UDPAddr)

	host, guest := newClient(t, srv), newClient(t, srv)
	hl := proto.Local{IP: [4]byte{192, 168, 1, 2}, Port: 53780}

	host.send(&proto.Create{Cookie: host.cookie(proto.KindCreate), Mode: proto.ModeNetplay, Game: game, MaxPlayers: 4, PackHash: 42, Local: hl})
	created := host.recv().(*proto.Created)
	hostAddr := host.c.LocalAddr().(*net.UDPAddr)
	if created.PubPort != uint16(hostAddr.Port) || created.PubIP != [4]byte{127, 0, 0, 1} {
		t.Fatalf("server saw %v:%d", created.PubIP, created.PubPort)
	}

	// A wrong pack is refused, the right one joins.
	guest.send(&proto.Join{Cookie: guest.cookie(proto.KindJoin), Code: created.Code, Mode: proto.ModeNetplay, Game: game, PackHash: 41})
	if e := guest.recv().(*proto.Error); e.Code != proto.ErrPackMismatch {
		t.Fatalf("%+v", e)
	}
	guest.send(&proto.Join{Cookie: guest.cookie(proto.KindJoin), Code: created.Code, Mode: proto.ModeNetplay, Game: game, PackHash: 42})
	joined := guest.recv().(*proto.Joined)
	guestAddr := guest.c.LocalAddr().(*net.UDPAddr)
	if len(joined.Peers) != 1 || joined.Peers[0].PubPort != uint16(hostAddr.Port) || joined.Peers[0].Local != hl {
		t.Fatalf("guest told %+v", joined)
	}
	p := host.recv().(*proto.Peer)
	if p.Entry.PubPort != uint16(guestAddr.Port) || p.Entry.ID != joined.MemberID {
		t.Fatalf("host told %+v", p)
	}

	host.send(&proto.Keepalive{Code: created.Code, Token: created.Token})
	if r := host.recv().(*proto.Room); len(r.Peers) != 1 {
		t.Fatalf("%+v", r)
	}

	// The server relays nothing: arbitrary data from the guest reaches nobody.
	if _, err := guest.c.Write([]byte("game data that must never be forwarded")); err != nil {
		t.Fatal("probe write:", err)
	}
	if err := host.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal("deadline:", err)
	}
	n, err := host.c.Read(make([]byte, 512))
	var ne net.Error
	if err == nil {
		t.Fatalf("host received %d unexpected bytes", n)
	} else if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("host read failed for another reason than a timeout: %v", err)
	}

	host.send(&proto.Leave{Code: created.Code, Token: created.Token})
	if cl := guest.recv().(*proto.Closed); cl.Reason != proto.ClosedHostLeft {
		t.Fatalf("%+v", cl)
	}

	// Shutdown tells remaining hosts.
	host.send(&proto.Create{Cookie: host.cookie(proto.KindCreate), Mode: proto.ModeLAN, Game: game, MaxPlayers: 2})
	c2 := host.recv().(*proto.Created)
	cancel()
	if cl := host.recv().(*proto.Closed); cl.Code != c2.Code || cl.Reason != proto.ClosedShutdown {
		t.Fatalf("%+v", cl)
	}
	<-done
	conn.Close()
}

// A socket error while the parent context is live must still end Serve,
// and a cancel with the socket open must send the shutdown notices.
func TestServeEndsOnSocketError(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), conn, New(Config{})) }()
	time.Sleep(50 * time.Millisecond)
	conn.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error reported")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after the socket closed")
	}
}
