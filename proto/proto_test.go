// SPDX-License-Identifier: GPL-3.0-or-later

package proto

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"strings"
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
		&Create{Cookie: Cookie{9}, Mode: ModeLAN, Game: GameID{'G', 'M', '4', 'E', '0', '1'}, MaxPlayers: 4,
			HasNonce: true, Nonce: [NonceLen]byte{1, 2, 3, 4, 5, 6, 7, 8}},
		&Created{Code: code("ABCD2345"), Token: Token{7}, MaxPlayers: 4, TimeoutS: 30, KeepaliveS: 10,
			PubIP: [4]byte{8, 8, 8, 8}, PubPort: 40000, HasNonce: true, Nonce: [NonceLen]byte{8, 7}, Flags: CreatePublic},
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
	good := Encode(&Join{Code: code("ABCD2345"), Mode: ModeLAN, Game: GameID{'G', 'M', '4', 'E', '0', '1'}})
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

// Protocol version 2 (the envelope's version byte stays 1): Create may end in an 8-byte attempt nonce and the
// Created that answers it echoes the nonce and the room's flags. Both
// sizes of each decode, and nothing in between.
func TestCreateNonceSizes(t *testing.T) {
	g := GameID{'G', 'M', '4', 'E', '0', '1'}
	if n := len(Encode(&Create{Game: g, HasNonce: true})); n != 52 {
		t.Errorf("Create with a nonce is %d bytes, want 52", n)
	}
	if n := len(Encode(&Created{Code: code("ABCD2345")})); n != 44 {
		t.Errorf("short Created is %d bytes, want 44", n)
	}
	if n := len(Encode(&Created{Code: code("ABCD2345"), HasNonce: true})); n != 53 {
		t.Errorf("long Created is %d bytes, want 53", n)
	}
	// A short Create decodes with no nonce (the first clients).
	got, err := Decode(Encode(&Create{Game: g, MaxPlayers: 4}))
	if err != nil || got.(*Create).HasNonce {
		t.Fatalf("short Create: %+v %v", got, err)
	}
	// Any other payload size is refused.
	long := Encode(&Create{Game: g, HasNonce: true})
	for _, n := range []int{1, 7, 9} {
		b := append([]byte(nil), long[:44]...)
		b = append(b, make([]byte, n)...)
		b[6], b[7] = 0, byte(len(b)-HeaderLen)
		if _, err := Decode(b); err == nil {
			t.Errorf("Create with %d extra bytes accepted", n)
		}
	}
	cd := Encode(&Created{Code: code("ABCD2345"), HasNonce: true})
	for _, cut := range []int{1, 8} { // a long Created cut short to 52 or 45 bytes
		b := append([]byte(nil), cd[:len(cd)-cut]...)
		b[7] = byte(len(b) - HeaderLen)
		if _, err := Decode(b); err == nil {
			t.Errorf("Created %d bytes short accepted", cut)
		}
	}
	short := Encode(&Created{Code: code("ABCD2345")})
	for _, n := range []int{1, 7, 8, 10} { // a short Created with extra bytes that are not nonce+flags
		b := append(append([]byte(nil), short...), make([]byte, n)...)
		b[7] = byte(len(b) - HeaderLen)
		if _, err := Decode(b); err == nil {
			t.Errorf("Created with %d extra bytes accepted", n)
		}
	}
	// A Create too short for its fixed fields, padded to 8 bytes past them,
	// is still refused (the nonce is only read once the fields are whole).
	b8 := append([]byte(nil), long[:HeaderLen+8]...)
	b8[7] = 8
	if _, err := Decode(b8); err == nil {
		t.Error("8-byte Create accepted")
	}
	bad := Encode(&Created{Code: code("ABCD2345"), HasNonce: true, Flags: 2})
	if _, err := Decode(bad); err == nil {
		t.Error("Created with an unknown flag bit accepted")
	}
}

// Golden bytes for the version 1 Create and Created, as the released Wii
// clients send and decode them (taken from the protocol before version 2).
// A change that kept the sizes but moved fields would pass the round-trip
// tests and still break those clients; this does not.
func TestVersion1Golden(t *testing.T) {
	h := func(s string) []byte {
		b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cd := &Created{Code: code("ABCD2345"), Token: Token{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		MaxPlayers: 4, TimeoutS: 30, KeepaliveS: 10, PubIP: [4]byte{203, 0, 113, 7}, PubPort: 50000}
	wantCd := h("52574241 01 11 0024 4142434432333435 0102030405060708090a0b0c0d0e0f10 00 04 001e 000a cb007107 c350")
	if got := Encode(cd); !bytes.Equal(got, wantCd) {
		t.Errorf("version 1 Created:\n got %x\nwant %x", got, wantCd)
	}
	// Every field has its own, non-repeating value, so a swap or an
	// endianness change shows up.
	cr := &Create{Cookie: Cookie{0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7, 0xa8, 0xa9, 0xaa, 0xab, 0xac, 0xad, 0xae, 0xaf},
		Mode: ModeNetplay, Game: GameID{'G', 'M', '4', 'E', '0', '1'}, DiscRev: 3, MaxPlayers: 4, PackHash: 0x11223344,
		Local: Local{[4]byte{192, 168, 1, 20}, 53780}, Flags: CreatePublic}
	wantCr := h("52574241 01 10 0024 a0a1a2a3a4a5a6a7a8a9aaabacadaeaf 02 474d34453031 03 04 11223344 c0a80114 d214 01")
	if got, err := Decode(wantCr); err != nil || !reflect.DeepEqual(got, cr) {
		t.Errorf("version 1 Create decodes as %+v (%v), want %+v", got, err, cr)
	}
}
