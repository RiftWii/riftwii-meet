# RiftWii meeting protocol, version 1

The meeting server hands out short room codes and tells the consoles in a
room each other's public address, so they can open a direct UDP path
(hole punching). **It never carries game data.** Everything here is
IPv4 over UDP; the Wii's network stack has no IPv6.

Default port: **UDP 53781** (the Wii's LAN port is 53780).

All integers are big-endian. Every datagram is one message. Sizes below
are whole datagrams, header included.

## Envelope

It is the RWBA envelope of the GameCube LAN code (`docs/GCNET.md` in
RiftWii), so one parser reads both.

| Offset | Size | Field |
|---|---|---|
| 0 | 4 | `RWBA` |
| 4 | 1 | version, **1** |
| 5 | 1 | kind |
| 6 | 2 | payload length, exactly the bytes after the header |

A datagram that is not exactly 8 + payload-length bytes, is longer than
256 bytes, has another version, or has a kind not listed below is dropped
without a reply. The server also drops any datagram under 24 bytes.

### Kinds

Kinds 0 to 4 are taken: 0 frame, 1 hello, 2 bundle (BBA LAN play) and, in
netplay (PR #799), 1 greeting, 2 Ethernet, 3 controller data (version 2)
and 4 setup. The meeting server uses **0x10 to 0x1B**, a range nothing
else uses, so a packet from the wrong peer is never mistaken for one of
ours.

| Kind | Name | Direction |
|---|---|---|
| 0x10 | Create | console to server |
| 0x11 | Created | server to console |
| 0x12 | Join | console to server |
| 0x13 | Joined | server to console |
| 0x14 | Error | server to console |
| 0x15 | Peer | server to member (push) |
| 0x16 | Keepalive | member to server |
| 0x17 | Room | server to member |
| 0x18 | Leave | member to server |
| 0x19 | Closed | server to member |
| 0x1A | Challenge | server to console |
| 0x1B | Punch | console to console (the server drops it) |

## Common types

- **code**: 6 ASCII bytes from `23456789ABCDEFGHJKLMNPQRSTUVWXYZ` (no
  0, 1, I or O; 32 symbols, 30 bits). Case does not matter on the wire
  for Join, Keepalive and Leave (the server upper-cases letters); the
  server always sends upper case.
- **game id**: 6 ASCII letters or digits, the disc's game ID (`GM4E01`).
- **token**: 16 random bytes; a member's secret for its room.
- **cookie**: 16 bytes; see Verification.
- **local**: 6 bytes: IPv4 (4) and UDP port (2) the console believes it
  has (`0.0.0.0:0` if unknown). A hint; see Local addresses.
- **peer entry** (14 bytes):

| Size | Field |
|---|---|
| 1 | member id (0 is the host) |
| 1 | flags: bit 0 host, bit 1 gone, bit 2 same NAT |
| 4 | public IPv4, as the server saw it |
| 2 | public UDP port, as the server saw it |
| 6 | local (as the member reported it) |

- **mode**: 1 = GameCube LAN play (Broadband Adapter), 2 = netplay.

## Verification (the cookie round trip)

The server does not trust source addresses, since UDP can be spoofed. A
console proves it owns its address and port once, with a cookie:

1. The console sends Create or Join with an all-zero cookie.
2. The server answers **Challenge** (24 bytes), holding a cookie that
   is a keyed hash of the console's IP, port and the time. It stores
   nothing.
3. The console sends the same Create or Join again with the cookie. The
   cookie is good for 1 to 2 minutes (the server's cookie life of one
   minute, current and previous window) and only from that address and
   port.

**Amplification rule.** Until an address has shown a good cookie (or, for
Keepalive and Leave, a member token from the member's own address), the
server sends only to that address, and no more bytes in total than that
datagram had. Challenge is 24 bytes and every request is at least 24, so
this always holds. The server enforces it on every reply it builds, as
well as by how each handler is written.

## Messages

### Create (0x10), console to server, 43 bytes

| Size | Field |
|---|---|
| 16 | cookie |
| 1 | mode (1 or 2) |
| 6 | game id |
| 1 | disc revision |
| 1 | max players, 2 to 8, host included |
| 4 | pack/settings hash. Netplay: its list fingerprint (any value). LAN play: must be 0 |
| 6 | local |

Reply **Created**, or Error. A console that is already in a room is
taken out of it first.

### Created (0x11), 42 bytes

| Size | Field |
|---|---|
| 6 | room code |
| 16 | room token |
| 1 | member id, 0 |
| 1 | max players |
| 2 | member timeout in seconds (default 30) |
| 2 | keepalive interval in seconds to use (a third of the timeout, default 10) |
| 4 | the console's public IPv4 as the server saw it |
| 2 | the console's public UDP port |

### Join (0x12), console to server, 48 bytes

| Size | Field |
|---|---|
| 16 | cookie |
| 6 | room code |
| 1 | mode |
| 6 | game id |
| 1 | disc revision |
| 4 | pack/settings hash (0 for LAN) |
| 6 | local |

Reply **Joined** or Error. Joining again from the same address while
already a member just repeats Joined.

### Joined (0x13), 42 + 14 x peers bytes (at most 7 peers, 140 total)

| Size | Field |
|---|---|
| 6 | room code |
| 16 | the member's token |
| 1 | the member's id (1 to 7; lowest free) |
| 2 | member timeout, seconds |
| 2 | keepalive interval, seconds |
| 4 | public IPv4 |
| 2 | public port |
| 1 | peer count (0 to 7) |
| 14 x n | peer entries: everyone else in the room |

Each existing member is sent a **Peer** message at the same moment.

### Error (0x14), 10 bytes

| Size | Field |
|---|---|
| 1 | the kind of the request refused (0x10 or 0x12) |
| 1 | reason |

Reasons:

| Code | Name | When |
|---|---|---|
| 1 | bad request | mode, max players, local address, or pack hash for LAN, not valid |
| 2 | no such room | no room has that code |
| 3 | room full | |
| 4 | game mismatch | different game ID |
| 5 | revision mismatch | different disc revision |
| 6 | pack mismatch | different pack/settings hash (netplay) |
| 7 | mode mismatch | LAN play against netplay |
| 8 | rate limited | too many creates or joins from this address; wait |
| 9 | address room limit | this address already hosts its share of rooms |
| 10 | server busy | the server's room limit is reached |
| 11 | address seat limit | this address already holds its share of seats in that room |

Order of checks in Join: rate limit, local address, room exists, mode,
game, revision, pack, room full, seats per address. Errors reach only a
verified address. A failed Join costs extra rate-limit tokens, so
guessing codes is slow.

### Peer (0x15), server to every other member, 28 bytes

| Size | Field |
|---|---|
| 6 | room code |
| 14 | the peer entry of the member who joined, or, with flag bit 1, who left or timed out |

A push can be lost like any UDP datagram. Keepalive replies carry the
whole list, so a console recovers within one keepalive interval.

### Keepalive (0x16), member to server, 31 bytes

| Size | Field |
|---|---|
| 6 | room code |
| 16 | token |
| 1 | member id |

Send one every keepalive interval from the **same socket** (same source
port) used for Create or Join. Reply **Room**. If the room, member id,
token or source address does not match, the reply is **Closed** with
reason 5, and nothing about any room.

### Room (0x17), 15 + 14 x peers bytes

| Size | Field |
|---|---|
| 6 | room code |
| 1 | peer count |
| 14 x n | peer entries: everyone else |

### Leave (0x18), member to server, 31 bytes

Same fields as Keepalive. No reply. A joiner leaving tells the others
with a Peer (gone). **The host leaving closes the room.** Send it before
the game starts, since after that the console's socket belongs to the
game.

### Closed (0x19), server to member, 15 bytes

| Size | Field |
|---|---|
| 6 | room code |
| 1 | reason |

Reasons: 1 host left, 2 host timed out, 3 room expired, 4 server shutting
down, 5 unknown room or member, 6 removed.

### Challenge (0x1A), 24 bytes

16-byte cookie. See Verification.

### Punch (0x1B), console to console, 24 bytes

Never sent to the server (it drops it). Both consoles send it from the
socket they used for the server, to every address in the peer entry
(public, and local if the flag is set), about every 100 ms until one
arrives, so each NAT opens a path for the other. The receiver answers once
with flag bit 0 set.

| Size | Field |
|---|---|
| 6 | room code |
| 1 | sender's member id |
| 1 | flags, bit 0: this is the reply |
| 8 | nonce, echoed in the reply |

The path is open when a Punch with your nonce comes back, or any Punch
from that peer arrives. After that the game or netplay code takes the
socket over. It uses its own kinds (1 to 4) or its own magic.

## Local addresses

Two consoles behind one router share a public IP, and many routers do
not send traffic from inside back to their own public address (no
hairpin NAT). When two members have the same public IP the server sets
flag bit 2 (same NAT) in their entries for each other, and consoles
should then send to the local address from the entry, not the public one.
Consoles on different networks use the public address (and may try the
local one as well, which costs nothing).

The local address is unverified. The server accepts only `0.0.0.0:0` or
an address in 10/8, 172.16/12, 192.168/16 or 169.254/16 with a non-zero
port, and refuses anything else with Error 1, so a console cannot point
others at a stranger's address. The server never sends anything to a
reported local address, only to the public one it saw.

## Rooms

- Max 8 members; the host is member 0 and never changes.
- A room closes when the host leaves, when the host is silent for the
  member timeout, or after the maximum age (default 6 hours).
- A joiner silent for the member timeout is dropped.
- A console is in one room at a time.
- Room codes and member addresses are sent only to members of that room.

## How each use fits

**GameCube LAN play (issue 794):** mode 1, game id and disc revision as
in the Hello message of `docs/GCNET.md`, hash 0, max players up to 8. Pass
the console's LAN address and port 53780 as local. After Punch, the BBA
code uses the opened paths as its peer table.

**Netplay (PR 799):** mode 2, the same game id and revision, the pack
list fingerprint as the hash (so a mod mismatch is refused before the
lobby), max players up to 4 plus watchers. The consoles then run the
netplay lobby, key exchange and setup over the punched paths.
