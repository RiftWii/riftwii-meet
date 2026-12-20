// SPDX-License-Identifier: GPL-3.0-or-later

// Package proto encodes and decodes the RiftWii meeting protocol, a set of
// RWBA packet kinds (see docs/PROTOCOL.md). Everything decoded here comes
// from the network and is untrusted: every length, count and character is
// checked, and Decode never panics.
package proto

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// Header layout: "RWBA", version, kind, big-endian 16-bit payload length.
const (
	// Version is the envelope's version byte. Protocol version 2 (the
	// Create attempt nonce) keeps it at 1: its fields are told apart by
	// size, so a version 1 console is never refused.
	Version = 1
	// ProtocolVersion is the docs/PROTOCOL.md version this package speaks.
	// It is never sent.
	ProtocolVersion = 2
	HeaderLen       = 8
	// MaxDatagram is the largest datagram the server will ever read or
	// build. The largest real message (Joined with 7 peers) is 142 bytes.
	MaxDatagram = 256
	// MinRequest is the smallest datagram the server answers at all. The
	// Challenge reply is exactly this size, so no reply to an unverified
	// address can be larger than the request that caused it.
	MinRequest = 24
)

// Packet kinds. 0..4 belong to the Broadband Adapter LAN code and to
// netplay (frame, hello, bundle, controller data, setup) and are never
// used here.
const (
	KindCreate    = 0x10
	KindCreated   = 0x11
	KindJoin      = 0x12
	KindJoined    = 0x13
	KindError     = 0x14
	KindPeer      = 0x15
	KindKeepalive = 0x16
	KindRoom      = 0x17
	KindLeave     = 0x18
	KindClosed    = 0x19
	KindChallenge = 0x1A
	KindPunch     = 0x1B
)

// Room modes.
const (
	ModeLAN     = 1 // GameCube Broadband Adapter LAN play
	ModeNetplay = 2 // lockstep netplay
)

// Error codes (Error message).
const (
	ErrBadRequest       = 1
	ErrNoSuchRoom       = 2
	ErrRoomFull         = 3
	ErrGameMismatch     = 4
	ErrRevisionMismatch = 5
	ErrPackMismatch     = 6
	ErrModeMismatch     = 7
	ErrRateLimited      = 8
	ErrAddressRooms     = 9  // this address already hosts its share of rooms
	ErrServerBusy       = 10 // the server's room limit is reached
	ErrAddressMembers   = 11 // this address already has its share of seats in the room
	ErrHostingGuests    = 12 // this console hosts a room that has guests: Leave it first
)

// Closed reasons.
const (
	ClosedHostLeft    = 1
	ClosedHostTimeout = 2
	ClosedExpired     = 3
	ClosedShutdown    = 4
	ClosedUnknown     = 5 // keepalive for a room or member the server does not have
	ClosedRemoved     = 6 // this member timed out or was replaced
)

// Create flags.
const (
	CreatePublic = 1 << 0 // list the room in the public room list
	createKnown  = CreatePublic
)

// Peer flags.
const (
	PeerHost    = 1 << 0
	PeerGone    = 1 << 1 // the member left or timed out (Peer push only)
	PeerSameNAT = 1 << 2 // shares a public address with the receiver: use the local address
)

// Sizes.
const (
	CodeLen   = 8
	CookieLen = 16
	TokenLen  = 16
	GameIDLen = 6
	PeerLen   = 22
	NonceLen  = 8 // Create's attempt nonce, echoed in Created
	MaxPeers  = 7
	// CodeAlphabet has no 0, 1, I or O; 32 symbols, so 8 give 40 bits.
	CodeAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
)

type (
	Code   [CodeLen]byte
	Cookie [CookieLen]byte
	Token  [TokenLen]byte
	GameID [GameIDLen]byte
)

// Local is a console's self-reported address (a hint, never trusted).
type Local struct {
	IP   [4]byte
	Port uint16
}

// PeerEntry describes one other member of a room.
type PeerEntry struct {
	ID      uint8
	Flags   uint8
	PubIP   [4]byte
	PubPort uint16
	Local   Local   // zero unless PeerSameNAT is set
	Pair    [8]byte // secret of this pair of members (zero in a gone entry): Punch carries it
}

// Message is any decoded packet.
type Message interface{ Kind() byte }

type Challenge struct{ Cookie Cookie }
type Create struct {
	Cookie     Cookie
	Mode       uint8
	Game       GameID
	DiscRev    uint8
	MaxPlayers uint8
	PackHash   uint32
	Local      Local
	Flags      uint8 // CreatePublic; other bits must be 0
	// HasNonce marks a version-2 Create, which ends in an 8-byte attempt
	// nonce the server echoes in Created. A Create without it (the first
	// clients) is 8 bytes shorter and gets the short Created.
	HasNonce bool
	Nonce    [NonceLen]byte
}
type Created struct {
	Code       Code
	Token      Token
	MemberID   uint8
	MaxPlayers uint8
	TimeoutS   uint16
	KeepaliveS uint16
	PubIP      [4]byte
	PubPort    uint16
	// HasNonce marks the long Created, the answer to a Create that carried
	// a nonce: it echoes that nonce and the room's flags (CreatePublic),
	// so a console can tell the reply to its own attempt from a late one.
	HasNonce bool
	Nonce    [NonceLen]byte
	Flags    uint8
}
type Join struct {
	Cookie   Cookie
	Code     Code
	Mode     uint8
	Game     GameID
	DiscRev  uint8
	PackHash uint32
	Local    Local
}
type Joined struct {
	Code       Code
	Token      Token
	MemberID   uint8
	TimeoutS   uint16
	KeepaliveS uint16
	PubIP      [4]byte
	PubPort    uint16
	Gen        uint16 // roster generation the list is as of
	Peers      []PeerEntry
}
type Error struct{ ForKind, Code uint8 }
type Peer struct {
	Code  Code
	Gen   uint16 // roster generation after this change
	Entry PeerEntry
}
type Keepalive struct {
	Code     Code
	Token    Token
	MemberID uint8
}
type Room struct {
	Code  Code
	Gen   uint16 // roster generation the list is as of
	Peers []PeerEntry
}
type Leave struct {
	Code     Code
	Token    Token
	MemberID uint8
}
type Closed struct {
	Code   Code
	Reason uint8
}

// Punch is sent console to console (never to the server) to open NAT
// mappings; the server drops it.
type Punch struct {
	Code     Code
	MemberID uint8
	Flags    uint8   // bit 0: this is the reply
	Token    [8]byte // the Pair secret from the peer entry
	Nonce    [8]byte
}

func (*Challenge) Kind() byte { return KindChallenge }
func (*Create) Kind() byte    { return KindCreate }
func (*Created) Kind() byte   { return KindCreated }
func (*Join) Kind() byte      { return KindJoin }
func (*Joined) Kind() byte    { return KindJoined }
func (*Error) Kind() byte     { return KindError }
func (*Peer) Kind() byte      { return KindPeer }
func (*Keepalive) Kind() byte { return KindKeepalive }
func (*Room) Kind() byte      { return KindRoom }
func (*Leave) Kind() byte     { return KindLeave }
func (*Closed) Kind() byte    { return KindClosed }
func (*Punch) Kind() byte     { return KindPunch }

// Decode errors.
var (
	ErrShort   = errors.New("proto: short datagram")
	ErrMagic   = errors.New("proto: bad magic")
	ErrVersion = errors.New("proto: unsupported version")
	ErrKind    = errors.New("proto: not a meeting kind")
	ErrLength  = errors.New("proto: bad length")
	ErrField   = errors.New("proto: bad field")
)

// ValidCodeChar reports whether c is in the room-code alphabet.
func ValidCodeChar(c byte) bool { return bytes.IndexByte([]byte(CodeAlphabet), c) >= 0 }

// ValidCode reports whether every byte of c is in the alphabet.
func ValidCode(c Code) bool {
	for _, b := range c {
		if !ValidCodeChar(b) {
			return false
		}
	}
	return true
}

// NormalizeCode upper-cases ASCII letters so a lower-case code still
// matches. It reports whether the result is a valid code.
func NormalizeCode(c Code) (Code, bool) {
	for i, b := range c {
		if b >= 'a' && b <= 'z' {
			c[i] = b - 32
		}
	}
	return c, ValidCode(c)
}

// FormatCode shows a code the way a player reads it: two groups of four,
// KART-42QX. The dash is display only and is never sent.
func FormatCode(c Code) string { return string(c[:4]) + "-" + string(c[4:]) }

// ParseCode reads what a player typed: with or without the dash (or
// spaces), in either case. It reports whether exactly CodeLen valid
// symbols remain.
func ParseCode(s string) (Code, bool) {
	var c Code
	n := 0
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '-' || b == ' ' {
			continue
		}
		if n == CodeLen {
			return Code{}, false
		}
		c[n] = b
		n++
	}
	if n != CodeLen {
		return Code{}, false
	}
	return NormalizeCode(c)
}

// ValidGameID: six ASCII letters or digits.
func ValidGameID(g GameID) bool {
	for _, b := range g {
		if !(b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z') {
			return false
		}
	}
	return true
}

func put16(b []byte, v uint16) []byte { return binary.BigEndian.AppendUint16(b, v) }

func appendLocal(b []byte, l Local) []byte { b = append(b, l.IP[:]...); return put16(b, l.Port) }

func appendPeer(b []byte, p PeerEntry) []byte {
	b = append(b, p.ID, p.Flags)
	b = append(b, p.PubIP[:]...)
	b = put16(b, p.PubPort)
	if p.Flags&PeerSameNAT == 0 { // a local address goes only to a recipient behind the same public address
		return append(appendLocal(b, Local{}), p.Pair[:]...)
	}
	return append(appendLocal(b, p.Local), p.Pair[:]...)
}

// Encode builds a datagram. It returns nil for a message that cannot be
// represented (too many peers).
func Encode(m Message) []byte {
	p := make([]byte, 0, 160)
	switch m := m.(type) {
	case *Challenge:
		p = append(p, m.Cookie[:]...)
	case *Create:
		p = append(p, m.Cookie[:]...)
		p = append(p, m.Mode)
		p = append(p, m.Game[:]...)
		p = append(p, m.DiscRev, m.MaxPlayers)
		p = binary.BigEndian.AppendUint32(p, m.PackHash)
		p = appendLocal(p, m.Local)
		p = append(p, m.Flags)
		if m.HasNonce {
			p = append(p, m.Nonce[:]...)
		}
	case *Created:
		p = append(p, m.Code[:]...)
		p = append(p, m.Token[:]...)
		p = append(p, m.MemberID, m.MaxPlayers)
		p = put16(p, m.TimeoutS)
		p = put16(p, m.KeepaliveS)
		p = append(p, m.PubIP[:]...)
		p = put16(p, m.PubPort)
		if m.HasNonce {
			p = append(p, m.Nonce[:]...)
			p = append(p, m.Flags)
		}
	case *Join:
		p = append(p, m.Cookie[:]...)
		p = append(p, m.Code[:]...)
		p = append(p, m.Mode)
		p = append(p, m.Game[:]...)
		p = append(p, m.DiscRev)
		p = binary.BigEndian.AppendUint32(p, m.PackHash)
		p = appendLocal(p, m.Local)
	case *Joined:
		if len(m.Peers) > MaxPeers {
			return nil
		}
		p = append(p, m.Code[:]...)
		p = append(p, m.Token[:]...)
		p = append(p, m.MemberID)
		p = put16(p, m.TimeoutS)
		p = put16(p, m.KeepaliveS)
		p = append(p, m.PubIP[:]...)
		p = put16(p, m.PubPort)
		p = put16(p, m.Gen)
		p = append(p, byte(len(m.Peers)))
		for _, e := range m.Peers {
			p = appendPeer(p, e)
		}
	case *Error:
		p = append(p, m.ForKind, m.Code)
	case *Peer:
		p = append(p, m.Code[:]...)
		p = put16(p, m.Gen)
		p = appendPeer(p, m.Entry)
	case *Keepalive:
		p = append(p, m.Code[:]...)
		p = append(p, m.Token[:]...)
		p = append(p, m.MemberID)
	case *Room:
		if len(m.Peers) > MaxPeers {
			return nil
		}
		p = append(p, m.Code[:]...)
		p = put16(p, m.Gen)
		p = append(p, byte(len(m.Peers)))
		for _, e := range m.Peers {
			p = appendPeer(p, e)
		}
	case *Leave:
		p = append(p, m.Code[:]...)
		p = append(p, m.Token[:]...)
		p = append(p, m.MemberID)
	case *Closed:
		p = append(p, m.Code[:]...)
		p = append(p, m.Reason)
	case *Punch:
		p = append(p, m.Code[:]...)
		p = append(p, m.MemberID, m.Flags)
		p = append(p, m.Token[:]...)
		p = append(p, m.Nonce[:]...)
	default:
		return nil
	}
	out := make([]byte, 0, HeaderLen+len(p))
	out = append(out, 'R', 'W', 'B', 'A', Version, m.Kind())
	out = put16(out, uint16(len(p)))
	return append(out, p...)
}

type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || len(r.b) < n {
		r.err = ErrLength
		return make([]byte, n)
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *reader) u8() uint8   { return r.take(1)[0] }
func (r *reader) u16() uint16 { return binary.BigEndian.Uint16(r.take(2)) }
func (r *reader) u32() uint32 { return binary.BigEndian.Uint32(r.take(4)) }
func (r *reader) local() (l Local) {
	copy(l.IP[:], r.take(4))
	l.Port = r.u16()
	return
}
func (r *reader) peer() (p PeerEntry) {
	p.ID = r.u8()
	p.Flags = r.u8()
	copy(p.PubIP[:], r.take(4))
	p.PubPort = r.u16()
	p.Local = r.local()
	copy(p.Pair[:], r.take(8))
	if p.Flags&PeerSameNAT == 0 && p.Local != (Local{}) {
		r.err = ErrField
	}
	return
}

// Decode parses one datagram. The datagram must be exactly header plus
// the stated payload, and the payload exactly the size the kind needs.
func Decode(b []byte) (Message, error) {
	if len(b) < HeaderLen {
		return nil, ErrShort
	}
	if len(b) > MaxDatagram {
		return nil, ErrLength
	}
	if string(b[:4]) != "RWBA" {
		return nil, ErrMagic
	}
	if b[4] != Version {
		return nil, ErrVersion
	}
	if int(binary.BigEndian.Uint16(b[6:8])) != len(b)-HeaderLen {
		return nil, ErrLength
	}
	r := &reader{b: b[HeaderLen:]}
	var m Message
	switch b[5] {
	case KindChallenge:
		v := &Challenge{}
		copy(v.Cookie[:], r.take(CookieLen))
		m = v
	case KindCreate:
		v := &Create{}
		copy(v.Cookie[:], r.take(CookieLen))
		v.Mode = r.u8()
		copy(v.Game[:], r.take(GameIDLen))
		v.DiscRev = r.u8()
		v.MaxPlayers = r.u8()
		v.PackHash = r.u32()
		v.Local = r.local()
		v.Flags = r.u8()
		if r.err == nil && len(r.b) == NonceLen { // version 2; any other leftover is refused below
			v.HasNonce = true
			copy(v.Nonce[:], r.take(NonceLen))
		}
		if r.err == nil && (!ValidGameID(v.Game) || v.Flags&^createKnown != 0) {
			return nil, ErrField
		}
		m = v
	case KindCreated:
		v := &Created{}
		copy(v.Code[:], r.take(CodeLen))
		copy(v.Token[:], r.take(TokenLen))
		v.MemberID = r.u8()
		v.MaxPlayers = r.u8()
		v.TimeoutS = r.u16()
		v.KeepaliveS = r.u16()
		copy(v.PubIP[:], r.take(4))
		v.PubPort = r.u16()
		if r.err == nil && len(r.b) == NonceLen+1 { // version 2
			v.HasNonce = true
			copy(v.Nonce[:], r.take(NonceLen))
			v.Flags = r.u8()
		}
		if r.err == nil && (!ValidCode(v.Code) || v.Flags&^createKnown != 0) {
			return nil, ErrField
		}
		m = v
	case KindJoin:
		v := &Join{}
		copy(v.Cookie[:], r.take(CookieLen))
		copy(v.Code[:], r.take(CodeLen))
		v.Mode = r.u8()
		copy(v.Game[:], r.take(GameIDLen))
		v.DiscRev = r.u8()
		v.PackHash = r.u32()
		v.Local = r.local()
		if r.err == nil {
			c, ok := NormalizeCode(v.Code)
			if !ok || !ValidGameID(v.Game) {
				return nil, ErrField
			}
			v.Code = c
		}
		m = v
	case KindJoined:
		v := &Joined{}
		copy(v.Code[:], r.take(CodeLen))
		copy(v.Token[:], r.take(TokenLen))
		v.MemberID = r.u8()
		v.TimeoutS = r.u16()
		v.KeepaliveS = r.u16()
		copy(v.PubIP[:], r.take(4))
		v.PubPort = r.u16()
		v.Gen = r.u16()
		n := int(r.u8())
		if r.err == nil && n > MaxPeers {
			return nil, ErrField
		}
		for i := 0; i < n && r.err == nil; i++ {
			v.Peers = append(v.Peers, r.peer())
		}
		if r.err == nil && !ValidCode(v.Code) {
			return nil, ErrField
		}
		m = v
	case KindError:
		v := &Error{}
		v.ForKind = r.u8()
		v.Code = r.u8()
		m = v
	case KindPeer:
		v := &Peer{}
		copy(v.Code[:], r.take(CodeLen))
		v.Gen = r.u16()
		v.Entry = r.peer()
		if r.err == nil && !ValidCode(v.Code) {
			return nil, ErrField
		}
		m = v
	case KindKeepalive, KindLeave:
		var code Code
		var tok Token
		copy(code[:], r.take(CodeLen))
		copy(tok[:], r.take(TokenLen))
		id := r.u8()
		if r.err == nil {
			c, ok := NormalizeCode(code)
			if !ok {
				return nil, ErrField
			}
			code = c
		}
		if b[5] == KindKeepalive {
			m = &Keepalive{code, tok, id}
		} else {
			m = &Leave{code, tok, id}
		}
	case KindRoom:
		v := &Room{}
		copy(v.Code[:], r.take(CodeLen))
		v.Gen = r.u16()
		n := int(r.u8())
		if r.err == nil && n > MaxPeers {
			return nil, ErrField
		}
		for i := 0; i < n && r.err == nil; i++ {
			v.Peers = append(v.Peers, r.peer())
		}
		if r.err == nil && !ValidCode(v.Code) {
			return nil, ErrField
		}
		m = v
	case KindClosed:
		v := &Closed{}
		copy(v.Code[:], r.take(CodeLen))
		v.Reason = r.u8()
		if r.err == nil && !ValidCode(v.Code) {
			return nil, ErrField
		}
		m = v
	case KindPunch:
		v := &Punch{}
		copy(v.Code[:], r.take(CodeLen))
		v.MemberID = r.u8()
		v.Flags = r.u8()
		copy(v.Token[:], r.take(8))
		copy(v.Nonce[:], r.take(8))
		if r.err == nil && !ValidCode(v.Code) {
			return nil, ErrField
		}
		m = v
	default:
		return nil, ErrKind
	}
	if r.err != nil || len(r.b) != 0 {
		return nil, ErrLength
	}
	return m, nil
}
