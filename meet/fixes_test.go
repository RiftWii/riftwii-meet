// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"fmt"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

func TestDefaultSeatsPerAddress(t *testing.T) {
	// Two households with three Wiis each behind one address, all in one room.
	e := newEnv(t, Config{JoinBurst: 100})
	host := "1.1.1.1:1000"
	c := mustCreated(t, e.create(host, proto.ModeLAN, 0, 6))
	for i := 1; i < 6; i++ {
		from := fmt.Sprintf("1.1.1.1:%d", 2000+i)
		if _, m := e.joinMsg(from, proto.Join{Code: c.Code, Mode: 1, Game: game}); m.Kind() != proto.KindJoined {
			t.Fatalf("seat %d: %+v", i, m)
		}
	}
	r := e.only(e.send(host, &proto.Keepalive{Code: c.Code, Token: c.Token}), host).(*proto.Room)
	if len(r.Peers) != 5 {
		t.Fatalf("host sees %d peers, want 5 (six seats)", len(r.Peers))
	}
}

func TestSeatLimitIsNotAGuess(t *testing.T) {
	e := newEnv(t, Config{MaxPerIPPerRoom: 1})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	_, m := e.joinMsg("1.1.1.1:2000", proto.Join{Code: c.Code, Mode: 1, Game: game})
	wantErr(t, m, proto.ErrAddressMembers)
	if e.c.failCount != 0 {
		t.Fatal("seat limit counted as a failed guess")
	}
	if b := e.c.join.m[ap("1.1.1.1:1").Addr()]; b == nil || b.tokens != e.c.join.burst-1 {
		t.Fatalf("seat limit charged more than the normal token: %+v", b)
	}
}

func TestRoomFullIsNotAGuess(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 2))
	_, m := e.joinMsg("2.2.2.2:1", proto.Join{Code: c.Code, Mode: 1, Game: game})
	if m.Kind() != proto.KindJoined {
		t.Fatalf("%+v", m)
	}
	before := e.c.failCount
	_, m = e.joinMsg("3.3.3.3:1", proto.Join{Code: c.Code, Mode: 1, Game: game})
	wantErr(t, m, proto.ErrRoomFull)
	if e.c.failCount != before {
		t.Fatalf("room full counted as a guess: %d -> %d", before, e.c.failCount)
	}
	if b := e.c.join.m[ap("3.3.3.3:1").Addr()]; b == nil || b.tokens != e.c.join.burst-1 {
		t.Fatalf("room full charged more than the normal token: %+v", b)
	}
	// A real mismatch is a guess.
	_, m = e.joinMsg("4.4.4.4:1", proto.Join{Code: c.Code, Mode: 2, Game: game})
	wantErr(t, m, proto.ErrModeMismatch)
	if e.c.failCount != before+1 {
		t.Fatalf("failCount %d", e.c.failCount)
	}
}

func TestSeatedRetryBeatsLimits(t *testing.T) {
	e := newEnv(t, Config{FailBudget: 2})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	l := proto.Local{IP: [4]byte{192, 168, 1, 5}, Port: 53780}
	j := proto.Join{Code: c.Code, Mode: 1, Game: game, Local: l}
	_, m := e.joinMsg("2.2.2.2:2000", j)
	first := m.(*proto.Joined)
	// Burn the address's whole bucket, and the global failure budget.
	for i := 0; i < 8; i++ {
		e.joinMsg("2.2.2.2:2000", proto.Join{Code: zzCode, Mode: 1, Game: game})
		e.joinMsg("6.6.6.6:1", proto.Join{Code: zzCode, Mode: 1, Game: game})
	}
	_, m = e.joinMsg("3.3.3.3:1", j)
	wantErr(t, m, proto.ErrServerBusy) // budget is gone for new seats
	_, m = e.joinMsg("2.2.2.2:2000", proto.Join{Code: zzCode, Mode: 1, Game: game})
	wantErr(t, m, proto.ErrRateLimited)
	// The lost-reply retry from the seat still works, with the same token.
	again := e.only(e.send("2.2.2.2:2000", &proto.Join{Cookie: e.cookieFor("2.2.2.2:2000", proto.KindJoin),
		Code: c.Code, Mode: 1, Game: game, Local: l}), "2.2.2.2:2000").(*proto.Joined)
	if again.Token != first.Token || again.MemberID != first.MemberID {
		t.Fatalf("retry changed the seat: %+v vs %+v", again, first)
	}
	// A retry with another local hint is not exact: it gets the normal checks.
	m = e.only(e.send("2.2.2.2:2000", &proto.Join{Cookie: e.cookieFor("2.2.2.2:2000", proto.KindJoin),
		Code: c.Code, Mode: 1, Game: game, Local: proto.Local{IP: [4]byte{192, 168, 1, 6}, Port: 1}}), "2.2.2.2:2000")
	wantErr(t, m, proto.ErrRateLimited)
}

func TestRefusedJoinDoesNotLeaveCurrentRoom(t *testing.T) {
	e := newEnv(t, Config{JoinBurst: 100, CreateBurst: 100})
	a := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	full := mustCreated(t, e.create("2.2.2.2:1000", proto.ModeLAN, 0, 2))
	e.joinMsg("3.3.3.3:1", proto.Join{Code: full.Code, Mode: 1, Game: game}) // now full
	// 4.4.4.4 sits in room a, then is refused by the full room.
	_, jm := e.joinMsg("4.4.4.4:1", proto.Join{Code: a.Code, Mode: 1, Game: game})
	tok := jm.(*proto.Joined).Token
	outs, m := e.joinMsg("4.4.4.4:1", proto.Join{Code: full.Code, Mode: 1, Game: game})
	wantErr(t, m, proto.ErrRoomFull)
	for _, o := range outs {
		if o.To != ap("4.4.4.4:1") {
			t.Fatalf("refused join disturbed %s", o.To)
		}
	}
	if m := e.only(e.send("4.4.4.4:1", &proto.Keepalive{Code: a.Code, Token: tok, MemberID: 1}), "4.4.4.4:1"); m.Kind() != proto.KindRoom {
		t.Fatalf("still-seated member lost its seat: %+v", m)
	}
	// A successful join elsewhere does move it, and tells the old room.
	b := mustCreated(t, e.create("5.5.5.5:1", proto.ModeLAN, 0, 4))
	outs, m = e.joinMsg("4.4.4.4:1", proto.Join{Code: b.Code, Mode: 1, Game: game})
	if m.Kind() != proto.KindJoined {
		t.Fatalf("%+v", m)
	}
	if p := e.only(outs, "1.1.1.1:1000").(*proto.Peer); p.Entry.Flags&proto.PeerGone == 0 {
		t.Fatalf("old room not told: %+v", p)
	}
}

func TestCreateRetransmitKeepsRoom(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeNetplay, 7, 4))
	e.joinMsg("2.2.2.2:1", proto.Join{Code: c.Code, Mode: 2, Game: game, PackHash: 7})
	// The Created reply was lost; the console asks again (many times: free).
	for i := 0; i < 10; i++ {
		again := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeNetplay, 7, 4))
		if again.Code != c.Code || again.Token != c.Token {
			t.Fatalf("retransmit made a new room: %+v", again)
		}
	}
	if e.c.RoomCount() != 1 {
		t.Fatalf("%d rooms", e.c.RoomCount())
	}
	if m := e.only(e.send("2.2.2.2:1", &proto.Keepalive{Code: c.Code, Token: c.Token, MemberID: 1}), "2.2.2.2:1"); m.Kind() != proto.KindClosed {
		t.Fatalf("unexpected %+v", m) // wrong token, just proving the member list is intact below
	}
	r := e.only(e.send("1.1.1.1:1000", &proto.Keepalive{Code: c.Code, Token: c.Token}), "1.1.1.1:1000").(*proto.Room)
	if len(r.Peers) != 1 {
		t.Fatalf("joiner was dropped: %+v", r)
	}
	// Different settings from the same host do start over.
	d := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeNetplay, 8, 4))
	if d.Code == c.Code || e.c.RoomCount() != 1 {
		t.Fatalf("changed Create kept the old room")
	}
}

func TestLimiterFullFailsClosedWithoutScanning(t *testing.T) {
	var buf lockedBuf
	e := newEnv(t, Config{MaxLimiterEntries: 3, Logger: newTestLogger(&buf, false)})
	for i := 1; i <= 3; i++ {
		mustCreated(t, e.create("9.9.9."+string(rune('0'+i))+":1", proto.ModeLAN, 0, 2))
	}
	// Table is full of live entries. A new address is refused, every time, and nothing sweeps.
	for i := 0; i < 5; i++ {
		wantErr(t, e.create("8.8.8.8:1", proto.ModeLAN, 0, 2), proto.ErrRateLimited)
	}
	if len(e.c.create.m) != 3 || e.c.create.refused != 5 {
		t.Fatalf("len=%d refused=%d", len(e.c.create.m), e.c.create.refused)
	}
	// The tick logs it once and clears the counter.
	e.clk.advance(2 * time.Second)
	e.c.Sweep()
	e.c.Sweep()
	if n := countOf(buf.String(), "limiter table full"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, buf.String())
	}
	// Once entries refill, new addresses are admitted again.
	e.clk.advance(time.Hour)
	e.c.Sweep()
	mustCreated(t, e.create("8.8.8.8:1", proto.ModeLAN, 0, 2))
}

func countOf(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

func TestFailedJoinBudget(t *testing.T) {
	var buf lockedBuf
	e := newEnv(t, Config{FailBudget: 5, FailInterval: 10 * time.Second, Logger: newTestLogger(&buf, false)})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	// Five wrong guesses from five different addresses use the budget up.
	for i := 1; i <= 5; i++ {
		_, m := e.joinMsg("6.6.6."+string(rune('0'+i))+":1", proto.Join{Code: zzCode, Mode: 1, Game: game})
		wantErr(t, m, proto.ErrNoSuchRoom)
	}
	// Now even a correct code is refused, for everyone, and logged once.
	for i := 0; i < 3; i++ {
		_, m := e.joinMsg("7.7.7.7:1", proto.Join{Code: c.Code, Mode: 1, Game: game})
		wantErr(t, m, proto.ErrServerBusy)
	}
	if n := countOf(buf.String(), "too many failed joins"); n != 1 {
		t.Fatalf("logged %d times", n)
	}
	// The window ends.
	e.clk.advance(11 * time.Second)
	if _, m := e.joinMsg("7.7.7.7:1", proto.Join{Code: c.Code, Mode: 1, Game: game}); m.Kind() != proto.KindJoined {
		t.Fatalf("%+v", m)
	}
}

func TestCookieBoundToKind(t *testing.T) {
	e := newEnv(t, Config{})
	joinCk := e.cookieFor("1.1.1.1:1000", proto.KindJoin)
	// A sniffed Join cookie is no good for a Create.
	outs := e.send("1.1.1.1:1000", &proto.Create{Cookie: joinCk, Mode: 1, Game: game, MaxPlayers: 4})
	if e.only(outs, "1.1.1.1:1000").Kind() != proto.KindChallenge || e.c.RoomCount() != 0 {
		t.Fatal("Join cookie accepted for Create")
	}
	createCk := e.cookieFor("1.1.1.1:1000", proto.KindCreate)
	outs = e.send("1.1.1.1:1000", &proto.Join{Cookie: createCk, Code: zzCode, Mode: 1, Game: game})
	if e.only(outs, "1.1.1.1:1000").Kind() != proto.KindChallenge {
		t.Fatal("Create cookie accepted for Join")
	}
	// Not single use: the same cookie works again for its own kind.
	for i := 0; i < 2; i++ {
		outs = e.send("1.1.1.1:1000", &proto.Create{Cookie: createCk, Mode: 1, Game: game, MaxPlayers: 4})
		if e.only(outs, "1.1.1.1:1000").Kind() != proto.KindCreated {
			t.Fatal("cookie not reusable")
		}
	}
}

func TestSweepSendsClosedOnce(t *testing.T) {
	e := newEnv(t, Config{})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	_, jm := e.joinMsg("2.2.2.2:1", proto.Join{Code: c.Code, Mode: 1, Game: game})
	_ = jm
	// The joiner goes silent: it is told it was removed, once.
	e.clk.advance(25 * time.Second)
	e.send("1.1.1.1:1000", &proto.Keepalive{Code: c.Code, Token: c.Token})
	e.clk.advance(10 * time.Second)
	outs := e.c.Sweep()
	if cl, ok := e.only(outs, "2.2.2.2:1").(*proto.Closed); !ok || cl.Reason != proto.ClosedRemoved {
		t.Fatalf("%+v", cl)
	}
	if n := closedCount(t, outs); n != 1 || len(outs) != 2 { // the Closed, and the host's "gone"
		t.Fatalf("first sweep: %d Closed in %d outs", n, len(outs))
	}
	if outs = e.c.Sweep(); len(outs) != 0 {
		t.Fatalf("second sweep sent %d", len(outs))
	}
	// The host's room reaches its maximum age: the host is told.
	e.clk.advance(7 * time.Hour)
	e.send("1.1.1.1:1000", &proto.Keepalive{Code: c.Code, Token: c.Token})
	outs = e.c.Sweep()
	if cl, ok := e.only(outs, "1.1.1.1:1000").(*proto.Closed); !ok || cl.Reason != proto.ClosedExpired {
		t.Fatalf("%+v", cl)
	}
	if n := closedCount(t, outs); n != 1 || len(outs) != 1 {
		t.Fatalf("expiry sweep: %d Closed in %d outs", n, len(outs))
	}
	if outs = e.c.Sweep(); len(outs) != 0 {
		t.Fatal("sent again")
	}
}

func TestKeepaliveIntervalAtLeastOne(t *testing.T) {
	e := newEnv(t, Config{MemberTimeout: 2 * time.Second})
	if e.c.keepaliveS() != 1 {
		t.Fatalf("%d", e.c.keepaliveS())
	}
}

func closedCount(t *testing.T, outs []Out) int {
	n := 0
	for _, o := range outs {
		m, err := proto.Decode(o.Data)
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind() == proto.KindClosed {
			n++
		}
	}
	return n
}

func TestCreateRefusalKeepsCurrentSeat(t *testing.T) {
	e := newEnv(t, Config{MaxRooms: 1, JoinBurst: 100, CreateBurst: 100})
	a := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	_, jm := e.joinMsg("2.2.2.2:1", proto.Join{Code: a.Code, Mode: 1, Game: game})
	tok := jm.(*proto.Joined).Token
	// The joiner asks for a room of its own, but the server is at its cap.
	wantErr(t, e.create("2.2.2.2:1", proto.ModeLAN, 0, 4), proto.ErrServerBusy)
	if m := e.only(e.send("2.2.2.2:1", &proto.Keepalive{Code: a.Code, Token: tok, MemberID: 1}), "2.2.2.2:1"); m.Kind() != proto.KindRoom {
		t.Fatalf("lost its seat: %+v", m)
	}
	// A host asking for a different room swaps: its old room closes, a slot frees, the new one opens.
	d := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 5))
	if d.Code == a.Code || e.c.RoomCount() != 1 {
		t.Fatalf("host swap failed: rooms=%d", e.c.RoomCount())
	}
	// Per-address cap: same rule.
	e2 := newEnv(t, Config{MaxRoomsPerIP: 1, CreateBurst: 100})
	x := mustCreated(t, e2.create("1.1.1.1:1000", proto.ModeLAN, 0, 4))
	_, jm2 := e2.joinMsg("1.1.1.1:2000", proto.Join{Code: x.Code, Mode: 1, Game: game})
	wantErr(t, e2.create("1.1.1.1:2000", proto.ModeLAN, 0, 4), proto.ErrAddressRooms) // same IP already hosts one
	tok2 := jm2.(*proto.Joined).Token
	if m := e2.only(e2.send("1.1.1.1:2000", &proto.Keepalive{Code: x.Code, Token: tok2, MemberID: 1}), "1.1.1.1:2000"); m.Kind() != proto.KindRoom {
		t.Fatalf("lost its seat to a refused create: %+v", m)
	}
}

func TestCreateRetryNeedsValidHint(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100})
	l := proto.Local{IP: [4]byte{192, 168, 1, 5}, Port: 53780}
	c := mustCreated(t, e.createL("1.1.1.1:1000", proto.ModeLAN, 0, 4, l))
	// Same settings but a public "local" hint: BadRequest, and the room stays.
	wantErr(t, e.createL("1.1.1.1:1000", proto.ModeLAN, 0, 4, proto.Local{IP: [4]byte{8, 8, 8, 8}, Port: 5}), proto.ErrBadRequest)
	if e.c.RoomCount() != 1 {
		t.Fatal("room closed")
	}
	if again := mustCreated(t, e.createL("1.1.1.1:1000", proto.ModeLAN, 0, 4, l)); again.Code != c.Code {
		t.Fatal("valid retry made a new room")
	}
	// A different (valid) hint is not an exact retry: new room.
	if d := mustCreated(t, e.createL("1.1.1.1:1000", proto.ModeLAN, 0, 4, proto.Local{IP: [4]byte{192, 168, 1, 6}, Port: 1})); d.Code == c.Code {
		t.Fatal("changed hint kept the old room")
	}
}

func TestMemberIDsAreNeverReused(t *testing.T) {
	e := newEnv(t, Config{JoinBurst: 1000, JoinEvery: time.Nanosecond})
	c := mustCreated(t, e.create("1.1.1.1:1000", proto.ModeLAN, 0, 3))
	var last uint8
	for i := 0; i < 20; i++ {
		from := fmt.Sprintf("2.2.2.2:%d", 3000+i)
		_, m := e.joinMsg(from, proto.Join{Code: c.Code, Mode: 1, Game: game})
		j, ok := m.(*proto.Joined)
		if !ok || j.MemberID <= last {
			t.Fatalf("join %d: %+v after id %d", i, m, last)
		}
		last = j.MemberID
		e.send(from, &proto.Leave{Code: c.Code, Token: j.Token, MemberID: j.MemberID})
	}
	// A room that has used every id is spent for new seats, and says "full".
	r := e.c.rooms[c.Code]
	r.nextID = 256
	_, m := e.joinMsg("3.3.3.3:1", proto.Join{Code: c.Code, Mode: 1, Game: game})
	wantErr(t, m, proto.ErrRoomFull)
}

func TestTimeoutsOnTheWire(t *testing.T) {
	for _, tc := range []struct {
		d        time.Duration
		to, keep uint16
	}{
		{2 * time.Second, 2, 1}, {30 * time.Second, 30, 10}, {100000 * time.Second, 65535, 33333},
	} {
		c := New(Config{MemberTimeout: tc.d})
		if c.timeoutS() != tc.to || c.keepaliveS() != tc.keep {
			t.Errorf("%v: %d/%d", tc.d, c.timeoutS(), c.keepaliveS())
		}
	}
	for _, d := range []time.Duration{time.Second, 2 * time.Second, 65536 * time.Second} {
		if (Config{MemberTimeout: d}).Validate() == nil {
			t.Errorf("%v accepted", d)
		}
	}
	for _, d := range []time.Duration{0, 3 * time.Second, 65535 * time.Second} {
		if err := (Config{MemberTimeout: d}).Validate(); err != nil {
			t.Errorf("%v: %v", d, err)
		}
	}
	if (Config{MaxMembers: 9}).Validate() == nil || (Config{MaxMembers: 1}).Validate() == nil {
		t.Error("bad max members accepted")
	}
}
