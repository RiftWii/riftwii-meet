// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"reflect"
	"testing"
)

func code(s string) (c Code) { copy(c[:], s); return }

func samples() []Message {
	peer := PeerEntry{ID: 3, Flags: PeerHost | PeerSameNAT, PubIP: [4]byte{1, 2, 3, 4}, PubPort: 5000,
		Local: Local{[4]byte{192, 168, 1, 9}, 53780}}
	return []Message{
		&Challenge{Cookie: Cookie{1, 2, 3}},
		&Create{Cookie: Cookie{9}, Mode: ModeNetplay, Game: GameID{'G', 'M', '4', 'E', '0', '1'}, DiscRev: 1,
			MaxPlayers: 4, PackHash: 0xdeadbeef, Local: Local{[4]byte{10, 0, 0, 2}, 1234}, Flags: CreatePublic},
		&Created{Code: code("ABCD2345"), Token: Token{7}, MaxPlayers: 4, TimeoutS: 30, KeepaliveS: 10,
			PubIP: [4]byte{8, 8, 8, 8}, PubPort: 40000},
		&Join{Code: code("ABCD2345"), Mode: ModeLAN, Game: GameID{'G', 'M', '4', 'E', '0', '1'}},
		&Joined{Code: code("ABCD2345"), MemberID: 2, TimeoutS: 30, KeepaliveS: 10, Peers: []PeerEntry{peer, peer}},
		&Joined{Code: code("ABCD2345")},
		&Error{ForKind: KindJoin, Code: ErrRoomFull},
		&Peer{Code: code("ABCD2345"), Entry: peer},
		&Keepalive{Code: code("ABCD2345"), MemberID: 1},
		&Room{Code: code("ABCD2345"), Peers: []PeerEntry{peer}},
		&Leave{Code: code("ABCD2345"), MemberID: 1},
		&Closed{Code: code("ABCD2345"), Reason: ClosedHostLeft},
		&Punch{Code: code("ABCD2345"), MemberID: 1, Flags: 1, Nonce: [8]byte{1}},
	}
}

func TestRoundTrip(t *testing.T) {
	for _, m := range samples() {
		b := Encode(m)
		if b == nil {
			t.Fatalf("%T: no encoding", m)
		}
		got, err := Decode(b)
		if err != nil {
			t.Fatalf("%T: %v", m, err)
		}
		if !reflect.DeepEqual(got, m) {
			t.Errorf("%T: got %+v want %+v", m, got, m)
		}
	}
}

func TestSizes(t *testing.T) {
	if n := len(Encode(&Challenge{})); n != MinRequest {
		t.Errorf("challenge is %d bytes, want %d", n, MinRequest)
	}
	for _, m := range samples() {
		if n := len(Encode(m)); n > MaxDatagram {
			t.Errorf("%T is %d bytes", m, n)
		}
		switch m.(type) {
		case *Create, *Join, *Keepalive, *Leave:
			if len(Encode(m)) < MinRequest {
				t.Errorf("%T request under the minimum", m)
			}
		}
	}
	full := &Joined{Code: code("ABCD2345"), Peers: make([]PeerEntry, MaxPeers)}
	if n := len(Encode(full)); n != 200 {
		t.Errorf("biggest message is %d bytes, doc says 200", n)
	}
	if Encode(&Joined{Peers: make([]PeerEntry, MaxPeers+1)}) != nil {
		t.Error("encoded too many peers")
	}
}

func TestRejects(t *testing.T) {
	good := Encode(samples()[3]) // Join
	mut := func(f func([]byte) []byte) []byte { return f(append([]byte(nil), good...)) }
	cases := map[string][]byte{
		"empty":       nil,
		"short":       good[:7],
		"magic":       mut(func(b []byte) []byte { b[0] = 'X'; return b }),
		"version":     mut(func(b []byte) []byte { b[4] = 2; return b }),
		"kind 0":      mut(func(b []byte) []byte { b[5] = 0; return b }),
		"kind 3":      mut(func(b []byte) []byte { b[5] = 3; return b }),
		"kind 0x7f":   mut(func(b []byte) []byte { b[5] = 0x7f; return b }),
		"len low":     mut(func(b []byte) []byte { b[7]--; return b }),
		"len high":    mut(func(b []byte) []byte { b[7]++; return b }),
		"trailing":    append(append([]byte(nil), good...), 0),
		"bad code":    mut(func(b []byte) []byte { b[HeaderLen+CookieLen] = '0'; return b }),
		"bad game id": mut(func(b []byte) []byte { b[HeaderLen+CookieLen+CodeLen+1] = '!'; return b }),
		"huge":        make([]byte, MaxDatagram+1),
	}
	for name, b := range cases {
		if _, err := Decode(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A Joined that claims more peers than allowed or than it carries.
	j := Encode(&Joined{Code: code("ABCD2345"), Peers: make([]PeerEntry, 2)})
	j[HeaderLen+CodeLen+16+1+2+2+6+2] = 9
	if _, err := Decode(j); err == nil {
		t.Error("peer count 9 accepted")
	}
	j[HeaderLen+CodeLen+16+1+2+2+6+2] = 3
	if _, err := Decode(j); err == nil {
		t.Error("peer count beyond the payload accepted")
	}
}

func TestCreateFlags(t *testing.T) {
	m := &Create{Mode: ModeLAN, Game: GameID{'G', 'M', '4', 'E', '0', '1'}, MaxPlayers: 4}
	if got, err := Decode(Encode(m)); err != nil || got.(*Create).Flags != 0 {
		t.Fatalf("private by default: %v %v", got, err)
	}
	m.Flags = 2 // unknown bit
	if _, err := Decode(Encode(m)); err == nil {
		t.Fatal("unknown flag bit accepted")
	}
	if n := len(Encode(&Create{})); n != 44 {
		t.Fatalf("Create is %d bytes", n)
	}
}

func TestLowercaseCodeFolds(t *testing.T) {
	m := &Join{Code: code("abcd2345"), Mode: 1, Game: GameID{'G', 'M', '4', 'E', '0', '1'}}
	got, err := Decode(Encode(m))
	if err != nil || got.(*Join).Code != code("ABCD2345") {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestAlphabet(t *testing.T) {
	if len(CodeAlphabet) != 32 {
		t.Fatal("alphabet must have 32 symbols")
	}
	for _, bad := range "01IOiol" {
		for i := 0; i < len(CodeAlphabet); i++ {
			if rune(CodeAlphabet[i]) == bad {
				t.Errorf("%c in alphabet", bad)
			}
		}
	}
}

func FuzzDecode(f *testing.F) {
	for _, m := range samples() {
		f.Add(Encode(m))
	}
	f.Add([]byte("RWBA\x01\x12\x00\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Decode(b)
		if err != nil {
			return
		}
		re := Encode(m)
		if re == nil {
			t.Fatalf("decoded %T that cannot be encoded", m)
		}
		m2, err := Decode(re)
		if err != nil || !reflect.DeepEqual(m, m2) {
			t.Fatalf("round trip changed %+v -> %+v (%v)", m, m2, err)
		}
	})
}

func TestParseCode(t *testing.T) {
	want := code("KART42QX")
	for _, in := range []string{"KART-42QX", "kart-42qx", "KART42QX", "kart 42qx", "K-A-R-T-4-2-Q-X"} {
		if got, ok := ParseCode(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got[:], ok)
		}
	}
	for _, in := range []string{"", "KART-42Q", "KART-42QXX", "KART-42Q0", "KART-42QI", "KART-42Q!"} {
		if _, ok := ParseCode(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
	if FormatCode(want) != "KART-42QX" {
		t.Error(FormatCode(want))
	}
}
