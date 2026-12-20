// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

func parseAddrPort(s string) (netip.AddrPort, error) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap, nil
	}
	ua, err := net.ResolveUDPAddr("udp4", s)
	if err != nil {
		return netip.AddrPort{}, err
	}
	return netip.AddrPortFrom(ua.AddrPort().Addr().Unmap(), ua.AddrPort().Port()), nil
}

type runner struct {
	out   io.Writer
	n     int
	fails int
}

func (r *runner) check(name string, ok bool, format string, a ...any) bool {
	r.n++
	res := "PASS"
	if !ok {
		res = "FAIL"
		r.fails++
	}
	fmt.Fprintf(r.out, "%s %2d  %s", res, r.n, name)
	if format != "" && !ok { // the detail is for failures
		fmt.Fprintf(r.out, " (%s)", fmt.Sprintf(format, a...))
	}
	fmt.Fprintln(r.out)
	return ok
}

var (
	gGame  = proto.GameID{'G', 'M', '4', 'E', '0', '1'}
	gOther = proto.GameID{'G', 'A', 'L', 'E', '0', '1'}
	noCode = proto.Code{'Z', 'Z', 'Z', 'Z', 'Z', 'Z', 'Z', 'Z'}
	noLoc  proto.Local
)

// runSelftest runs the scripted scenario against the live server at
// server, with several local sockets standing in for consoles. It returns
// true when every step passed. The loopback steps and the burst of wrong
// codes need a server started with roomy limits; see README.
func runSelftest(server, httpURL string, out io.Writer) bool {
	r := &runner{out: out}
	quiet := func(string, ...any) {}
	var all []*console
	mk := func(name string) *console {
		c, err := newConsole(name, server, quiet)
		if err != nil {
			r.check("open a socket for "+name, false, "%v", err)
			return nil
		}
		all = append(all, c)
		return c
	}
	defer func() {
		for _, c := range all {
			c.close()
		}
		fmt.Fprintf(out, "%d checks, %d failed\n", r.n, r.fails)
	}()
	H, G1, G2 := mk("host"), mk("guest1"), mk("guest2")
	X, N1, N2, B := mk("stranger"), mk("netplay-host"), mk("netplay-guest"), mk("burst")
	if H == nil || G1 == nil || G2 == nil || X == nil || N1 == nil || N2 == nil || B == nil {
		return false
	}

	// 1
	cr, ec, err := H.doCreate(proto.ModeLAN, 0, 4, gGame, 0, noLoc, false)
	if !r.check("host creates a room and gets a code", cr != nil && proto.ValidCode(cr.Code) && cr.MemberID == 0,
		"%s %v", errName(ec), err) {
		return false
	}
	code := cr.Code
	fmt.Fprintf(out, "     room code %s\n", proto.FormatCode(code))
	// doCreate already refused a Created with another nonce or flag.
	r.check("Created echoes the attempt nonce and an unlisted room's flag", cr.HasNonce && cr.Flags == 0, "")

	// 2
	j1, ec1, err1 := G1.doJoin(code, proto.ModeLAN, 0, gGame, 0, noLoc)
	j2, ec2, err2 := G2.doJoin(code, proto.ModeLAN, 0, gGame, 0, noLoc)
	if !r.check("two guests join", j1 != nil && j2 != nil, "%s %v / %s %v", errName(ec1), err1, errName(ec2), err2) {
		return false
	}
	hostEntry := func(c *console) (proto.PeerEntry, bool) { return c.peerEntry(0) }
	waitFor(3*time.Second, func() bool { return len(H.peerIDs()) == 2 && len(G1.peerIDs()) == 2 && len(G2.peerIDs()) == 2 })
	ok := true
	detail := ""
	for _, c := range []*console{G1, G2} {
		e, found := hostEntry(c)
		if !found || e.Flags&proto.PeerHost == 0 || e.PubIP != cr.PubIP || e.PubPort != cr.PubPort { // as the server saw the host: a NAT may rewrite the port
			ok, detail = false, c.name+" has no correct host entry"
		}
	}
	for _, p := range []struct {
		c    *console
		want []int
	}{{H, []int{int(j1.MemberID), int(j2.MemberID)}}, {G1, []int{0, int(j2.MemberID)}}, {G2, []int{0, int(j1.MemberID)}}} {
		got := p.c.peerIDs()
		if fmt.Sprint(got) != fmt.Sprint(sorted(p.want)) {
			ok, detail = false, fmt.Sprintf("%s sees members %v, want %v", p.c.name, got, sorted(p.want))
		}
	}
	for _, p := range []struct {
		c    *console
		id   uint8
		ip   [4]byte
		port uint16
	}{{H, j1.MemberID, j1.PubIP, j1.PubPort}, {H, j2.MemberID, j2.PubIP, j2.PubPort},
		{G1, j2.MemberID, j2.PubIP, j2.PubPort}, {G2, j1.MemberID, j1.PubIP, j1.PubPort}} {
		if e, found := p.c.peerEntry(p.id); !found || e.PubIP != p.ip || e.PubPort != p.port {
			ok, detail = false, fmt.Sprintf("%s has a wrong address for member %d", p.c.name, p.id)
		}
	}
	r.check("every member gets the right peer list", ok, "%s", detail)

	// 3
	paths := waitFor(6*time.Second, func() bool { return H.directCount() == 2 && G1.directCount() == 2 && G2.directCount() == 2 })
	r.check("Punch between all pairs succeeds over loopback", paths, "direct paths: host %d, guest1 %d, guest2 %d (want 2 each)",
		H.directCount(), G1.directCount(), G2.directCount())

	// 4
	_, ec, err = X.doJoin(noCode, proto.ModeLAN, 0, gGame, 0, noLoc)
	r.check("a wrong code is refused", ec == proto.ErrNoSuchRoom, "%s %v", errName(ec), err)

	// 5
	_, ec, err = X.doJoin(code, proto.ModeLAN, 0, gOther, 0, noLoc)
	r.check("a game mismatch is refused with the right code", ec == proto.ErrGameMismatch, "%s %v", errName(ec), err)
	_, ec, err = X.doJoin(code, proto.ModeLAN, 1, gGame, 0, noLoc)
	r.check("a revision mismatch is refused with the right code", ec == proto.ErrRevisionMismatch, "%s %v", errName(ec), err)

	// 6
	n1, ec, err := N1.doCreate(proto.ModeNetplay, 0, 4, gGame, 0xA1B2C3D4, noLoc, false)
	if r.check("netplay host creates a room", n1 != nil, "%s %v", errName(ec), err) {
		_, ec, err = N2.doJoin(n1.Code, proto.ModeNetplay, 0, gGame, 0x0BADF00D, noLoc)
		r.check("netplay with a different pack hash is refused", ec == proto.ErrPackMismatch, "%s %v", errName(ec), err)
		nj, ec, err := N2.doJoin(n1.Code, proto.ModeNetplay, 0, gGame, 0xA1B2C3D4, noLoc)
		r.check("netplay with the same pack hash joins", nj != nil, "%s %v", errName(ec), err)
		N1.leave()
	}

	// 6b: protocol version 2 against version 1 Creates
	// Each version 1 case has its own socket: short Created replies name no
	// request, so two on one socket could not be told apart.
	if L, LP, P := mk("legacy-host"), mk("legacy-public-host"), mk("public-host2"); L != nil && LP != nil && P != nil {
		L.legacyCreate, LP.legacyCreate = true, true
		lc, ec, err := L.doCreate(proto.ModeLAN, 0, 4, gGame, 0, noLoc, false)
		r.check("a Create with no nonce (first clients) gets the short Created", lc != nil && !lc.HasNonce && proto.ValidCode(lc.Code),
			"%s %v", errName(ec), err)
		L.leave()
		lp, ec, err := LP.doCreate(proto.ModeLAN, 0, 4, gGame, 0, noLoc, true)
		r.check("a public Create with no nonce still gets the short Created", lp != nil && !lp.HasNonce, "%s %v", errName(ec), err)
		LP.leave()
		pc, ec, err := P.doCreate(proto.ModeLAN, 0, 4, gGame, 0, noLoc, true)
		r.check("a public room's Created echoes the nonce and the public flag", pc != nil && pc.Flags == proto.CreatePublic,
			"%s %v", errName(ec), err)
		// The same Create from a new attempt (the console gave up and asked
		// again) gets the same room and names the new attempt: doCreate
		// checks the echo.
		if pc != nil {
			re, ec, err := P.doCreate(proto.ModeLAN, 0, 4, gGame, 0, noLoc, true)
			r.check("a repeated Create under a new nonce gets the same room and echoes the new nonce",
				re != nil && re.Code == pc.Code && re.Token == pc.Token, "%s %v", errName(ec), err)
		}
		P.leave()
	}

	// 7
	again, ec, err := G2.doJoin(code, proto.ModeLAN, 0, gGame, 0, noLoc)
	r.check("a retried Join after a lost Joined gets the same seat",
		again != nil && again.MemberID == j2.MemberID && again.Token == j2.Token, "%s %v", errName(ec), err)

	// 8
	G1.leave()
	gone := waitFor(3*time.Second, func() bool { return H.wasGone(j1.MemberID) && G2.wasGone(j1.MemberID) })
	r.check("a guest leaves and the others get PeerGone", gone, "")

	// 9
	H.leave()
	closed := waitFor(3*time.Second, func() bool { return G2.closedMsg() != nil })
	r.check("the host leaves and the guests get Closed", closed && G2.closedMsg().Reason == proto.ClosedHostLeft, "")

	// 10
	r.check("an unverified request gets nothing bigger than it sent", amplificationOK(server, r), "")

	// 11
	wrong, limited := 0, false
	for i := 0; i < 200 && !limited; i++ {
		_, ec, _ = B.doJoin(noCode, proto.ModeLAN, 0, gGame, 0, noLoc)
		switch ec {
		case proto.ErrNoSuchRoom:
			wrong++
		case proto.ErrRateLimited, proto.ErrServerBusy:
			limited = true
		}
	}
	listChecks(r, server, httpURL, all, out)

	r.check("a burst of wrong codes trips the rate limit", limited && wrong >= 1, "%d wrong codes answered, then no limit", wrong)
	fmt.Fprintf(out, "     (%d wrong codes were answered before the limit)\n", wrong)
	return r.fails == 0
}

func sorted(a []int) []int {
	b := append([]int(nil), a...)
	for i := range b {
		for j := i + 1; j < len(b); j++ {
			if b[j] < b[i] {
				b[i], b[j] = b[j], b[i]
			}
		}
	}
	return b
}

// amplificationOK sends requests with no valid cookie or token from a bare
// socket and checks that the reply is never larger than the request, and
// that a runt gets nothing.
func amplificationOK(server string, r *runner) bool {
	sa, err := net.ResolveUDPAddr("udp4", server)
	if err != nil {
		return false
	}
	conn, err := net.DialUDP("udp4", nil, sa)
	if err != nil {
		return false
	}
	defer conn.Close()
	var tok proto.Token
	reqs := [][]byte{
		proto.Encode(&proto.Create{Mode: 1, Game: gGame, MaxPlayers: 4}),
		proto.Encode(&proto.Create{Mode: 1, Game: gGame, MaxPlayers: 4, HasNonce: true}),
		proto.Encode(&proto.Join{Code: noCode, Mode: 1, Game: gGame}),
		proto.Encode(&proto.Keepalive{Code: noCode, Token: tok}),
		proto.Encode(&proto.Leave{Code: noCode, Token: tok}),
		proto.Encode(&proto.Create{Cookie: proto.Cookie{1, 2, 3}, Mode: 1, Game: gGame, MaxPlayers: 4}), // bad cookie
	}
	buf := make([]byte, 2048)
	isTimeout := func(err error) bool {
		var ne net.Error
		return errors.As(err, &ne) && ne.Timeout()
	}
	for i, q := range reqs {
		if _, err := conn.Write(q); err != nil {
			fmt.Fprintf(r.out, "     request %d: write failed: %v\n", i, err)
			return false
		}
		// One absolute deadline per request, so a trickle of datagrams cannot
		// stretch it; only a timeout is silence, any other error is a failure.
		conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		got := 0
		for {
			n, err := conn.Read(buf)
			if err != nil {
				if !isTimeout(err) {
					fmt.Fprintf(r.out, "     request %d: read failed: %v\n", i, err)
					return false
				}
				break
			}
			got += n
			if got > len(q) {
				fmt.Fprintf(r.out, "     request %d: sent %d bytes, got %d or more back\n", i, len(q), got)
				return false
			}
		}
	}
	// A runt (under 24 bytes) must get no answer at all.
	if _, err := conn.Write(proto.Encode(&proto.Challenge{})[:20]); err != nil {
		fmt.Fprintf(r.out, "     runt: write failed: %v\n", err)
		return false
	}
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	n, err := conn.Read(buf)
	if err == nil {
		fmt.Fprintf(r.out, "     a 20-byte datagram got %d bytes back\n", n)
		return false
	}
	if !isTimeout(err) {
		fmt.Fprintf(r.out, "     runt: read failed: %v\n", err)
		return false
	}
	return true
}
