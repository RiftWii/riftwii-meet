# RiftWii meeting protocol, version 2

Version 2 adds an attempt nonce to Create, echoed with the room's public
flag in Created, so a console can tell the answer to the request it has in
flight from a late answer to an earlier one (see Create). It is
compatible both ways: the envelope's version byte stays 1, a version 1
Create (no nonce) is answered exactly as before, and only a Create that
carries a nonce gets the longer Created. **Never send a version byte of
2**: every server refuses it.

A console that sends a nonce needs a server of version 2: a version 1
server drops the 52-byte Create as a bad length, so it never answers with
the short Created. The server is updated before any console sends nonces.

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
| 4 | 1 | version, **1** (protocol version 2 keeps it at 1: its new fields are told apart by size) |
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

- **code**: 8 ASCII bytes from `23456789ABCDEFGHJKLMNPQRSTUVWXYZ` (no
  0, 1, I or O; 32 symbols, 40 bits). It is shown to players as two
  groups of four, `KART-42QX`. The dash is for display only and is
  never on the wire: the console removes dashes and spaces from what the
  player typed, so input with or without the dash works. Case does not
  matter on the wire for Join, Keepalive and Leave (the server upper-cases
  letters); the server always sends upper case.
- **game id**: 6 ASCII letters or digits, the disc's game ID (`GM4E01`).
- **token**: 16 random bytes; a member's secret for its room.
- **cookie**: 16 bytes; see Verification.
- **local**: 6 bytes: IPv4 (4) and UDP port (2) the console believes it
  has (`0.0.0.0:0` if unknown). A hint; see Local addresses.
- **peer entry** (22 bytes):

| Size | Field |
|---|---|
| 1 | member id (0 is the host) |
| 1 | flags: bit 0 host, bit 1 gone, bit 2 same NAT |
| 4 | public IPv4, as the server saw it |
| 2 | public UDP port, as the server saw it |
| 6 | local, as the member reported it: **filled in only when flag bit 2 is set**, that is, only for a recipient behind the same public address; zero otherwise (a console on another network never learns another console's LAN address; the decoder refuses an entry with a local address and no flag) |
| 8 | pair secret: a random-looking value shared by exactly the two members this entry is about (the recipient and the member described), the same in both of their entries for each other; zero in a "gone" entry. A Punch between them must carry it |

- **mode**: 1 = GameCube LAN play (Broadband Adapter), 2 = netplay.

## Verification (the cookie round trip)

The server does not trust source addresses, since UDP can be spoofed. A
console proves it owns its address and port once, with a cookie:

1. The console sends Create or Join with an all-zero cookie.
2. The server answers **Challenge** (24 bytes), holding a cookie that
   is a keyed hash of the console's IP, port, the kind of request (Create
   or Join) and the time. It stores nothing.
3. The console sends the same Create or Join again with the cookie. The
   cookie is good for 1 to 2 minutes and only from that address and port,
   and only for the kind it was issued for: a sniffed Join cookie cannot be
   replayed as a Create or the other way round. It is not single use, so
   the console can use it for the next request too.

**Amplification rule.** Until an address has shown a good cookie (or, for
Keepalive and Leave, a member token from the member's own address), the
server sends only to that address, and no more bytes in total than that
datagram had. Challenge is 24 bytes and every request is at least 24, so
this always holds. The server enforces it on every reply it builds, as
well as by how each handler is written.

## Messages

### Create (0x10), console to server, 52 bytes (44 in version 1)

| Size | Field |
|---|---|
| 16 | cookie |
| 1 | mode (1 or 2) |
| 6 | game id |
| 1 | disc revision |
| 1 | max players, 2 to 8, host included |
| 4 | pack/settings hash. Netplay: its list fingerprint (any value). LAN play: must be 0 |
| 6 | local |
| 1 | flags: bit 0 = public (list the room in the Room list); all other bits must be 0. 0 is a private room, the default |
| 8 | attempt nonce (version 2): any value the console picks, new for each room request it starts, and the same in that request's retransmits and its resend after a Challenge. Absent in version 1 |

The server tells the two forms apart by the payload length (36 or 44
bytes); any other length is dropped. A Create with a nonce gets the
53-byte Created below, which echoes it; a Create without one gets the
44-byte Created of version 1, so the first clients keep working.

**Why the nonce.** A console's requests all go out from one UDP socket.
If it gives up on a Create (no reply in time) and sends another, say
Unlisted after Public, a late Created for the first could otherwise be
taken as the answer to the second, and show the wrong room. A console
accepts a Created only if its nonce is the one in flight and its public
flag is the one it asked for, and drops any other without a reply. (The
server only ever answers with the flag that was asked for; checking it too
is defence in depth.)

What the nonce does not cover: a late *request*. If Create A is delayed
in the network and Create B, sent after it, is answered first, A can still
arrive with a cookie that is good and replace B's room (a host alone in
its room is moved, see above). The console drops A's Created, since its
nonce is old, and finds out at its next Keepalive for B, which gets
Closed (reason 5). It then asks for a room again. A host with guests is
never moved this way (error 12).

Reply **Created**, or Error. A console that is already in a room is
taken out of it first, except that a Create repeated by the host of an
open room with the same settings, the same local address and the same public flag (the reply was lost) gets the same
Created again, and costs nothing: the room, its code and its members stay.

**A host with guests keeps its room.** A Create (or a Join to another
room) from a console that hosts a room with other members in it is refused
with error 12 and changes nothing: a request delayed in the network, with
a cookie that is still good, must not be able to replace a newer room and
drop its guests. To start another room, send Leave first (which closes the
old one). A host alone in its room, or a guest, is moved as before.

### Created (0x11), 53 bytes (44 to a version 1 Create)

| Size | Field |
|---|---|
| 8 | room code |
| 16 | room token |
| 1 | member id, 0 |
| 1 | max players |
| 2 | member timeout in seconds (default 30) |
| 2 | keepalive interval in seconds to use (a third of the timeout, default 10) |
| 4 | the console's public IPv4 as the server saw it |
| 2 | the console's public UDP port |
| 8 | the attempt nonce of the Create this answers (only in the 53-byte form) |
| 1 | the room's flags: bit 0 = public; other bits 0 (only in the 53-byte form) |

The nonce is the one in the Create being answered, also when that Create
is a repeat of an open room's (same settings): the room, code and token
are the same, and the new attempt is named.

Error replies carry no nonce. An Error to Create that arrives while a
newer attempt is in flight can be a late answer to an earlier one; the
worst it does is end the newer attempt early, and the player asks again.
Waiting a little before starting a new attempt makes that less likely,
but nothing rules it out: a datagram can be delayed for any length of
time.

### Join (0x12), console to server, 50 bytes

| Size | Field |
|---|---|
| 16 | cookie |
| 8 | room code |
| 1 | mode |
| 6 | game id |
| 1 | disc revision |
| 4 | pack/settings hash (0 for LAN) |
| 6 | local |

Reply **Joined** or Error. A console already seated in the room that sends
the same Join again (its Joined was lost: same room, game, revision, pack
and local address) gets the same Joined back before any rate or failure
limit applies.

### Joined (0x13), 46 + 22 x peers bytes (at most 7 peers, 200 total)

| Size | Field |
|---|---|
| 8 | room code |
| 16 | the member's token |
| 1 | the member's id: 1 up to 255, handed out in order and never reused in a room (a delayed "gone" for one member can never be mistaken for a later one) |
| 2 | member timeout, seconds |
| 2 | keepalive interval, seconds |
| 4 | public IPv4 |
| 2 | public port |
| 2 | roster generation (see Roster order) |
| 1 | peer count (0 to 7) |
| 22 x n | peer entries: everyone else in the room |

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
| 10 | server busy | the server's room limit is reached, or joins are paused for everyone for a few seconds (see Guessing codes) |
| 11 | address seat limit | this address already holds its share of seats in that room |
| 12 | host with guests | this console hosts a room that has guests; Leave it first |

Order of checks in Join: rate limit, joins paused, local address, room
exists, mode, game, revision, pack, room full, seats per address. Only
after all of these pass is the console taken out of the room it was in, so
a refused Join leaves it where it was. Errors reach only a verified
address. A wrong code or a mismatch costs extra rate-limit tokens; "room
full" and "seat limit" do not, since they are not code guesses.

### Peer (0x15), server to every other member, 40 bytes

| Size | Field |
|---|---|
| 8 | room code |
| 2 | roster generation after this change |
| 22 | the peer entry of the member who joined, or, with flag bit 1, who left or timed out |

A push can be lost like any UDP datagram. Keepalive replies carry the
whole list, so a console recovers within one keepalive interval.

### Keepalive (0x16), member to server, 33 bytes

| Size | Field |
|---|---|
| 8 | room code |
| 16 | token |
| 1 | member id |

Send one every keepalive interval from the **same socket** (same source
port) used for Create or Join. Reply **Room**. If the room, member id,
token or source address does not match, the reply is **Closed** with
reason 5 (17 bytes, less than the 33-byte request), and nothing about any room.

### Room (0x17), 19 + 22 x peers bytes

| Size | Field |
|---|---|
| 8 | room code |
| 2 | roster generation the list is as of |
| 1 | peer count |
| 22 x n | peer entries: everyone else |

### Roster order

Peer and Room can overtake each other on the network. Each room has a
16-bit roster generation that starts at 0 when the room is created and goes
up by one with every join and every leave. Joined, Peer and Room carry it.
Compare generations in wrapping order (`int16(a - b) > 0` means a is
newer). A client keeps the generation of the last full list it applied
(Joined or Room, a host starts at 0) and the highest generation it has seen
in anything, and:

- **Room older than the last full list:** ignore it.
- **Room otherwise:** add or update everyone it lists. Remove a member it
  does not list **only if** the Room is at least as new as everything else
  the client has seen; a Room older than a Peer the client has applied may
  predate that join, so absence from it proves nothing.
- **Peer with the gone flag:** final. Remember the id: ids are never reused
  in a room, so ignore any later entry for it.
- **Peer join not newer than the last full list:** ignore it; the list
  already shows the member, or shows that the member has left.
- **Any other Peer join:** apply it.

### Leave (0x18), member to server, 33 bytes

Same fields as Keepalive. No reply. A joiner leaving tells the others
with a Peer (gone). **The host leaving closes the room.** Send it before
the game starts, since after that the console's socket belongs to the
game.

### Closed (0x19), server to member, 17 bytes

| Size | Field |
|---|---|
| 8 | room code |
| 1 | reason |

Reasons: 1 host left, 2 host timed out, 3 room expired, 4 server shutting
down, 5 unknown room or member, 6 removed (the member was silent too long).
When the server removes a member by expiry, the member gets Closed once: 6
for a silent joiner, 2 for a silent host, 3 when the room reached its
maximum age (the other members get the room's reason too).

### Challenge (0x1A), 24 bytes

16-byte cookie. See Verification.

### Punch (0x1B), console to console, 34 bytes

Never sent to the server (it drops it). Both consoles send it from the
socket they used for the server to each peer, about every 100 ms, for at
most 5 seconds, so each NAT opens a path for the other. Where to send:

- **Peer entry without the same-NAT flag:** the public address and port
  only.
- **Peer entry with the same-NAT flag:** both the peer's local address
  and its public address, in turn. Carrier-grade NAT can give different
  households one public IP, so the local address may not reach the peer;
  keep probing the public address as well.

A console never sends a Punch to a local address without the flag (see
Local addresses). The receiver answers each Punch it gets with a Punch
with flag bit 0 set, to the address the Punch came from.

| Size | Field |
|---|---|
| 8 | room code |
| 1 | sender's member id |
| 1 | flags, bit 0: this is the reply |
| 8 | pair secret, from the peer entry of the member it is sent to |
| 8 | nonce, echoed in the reply |

A console accepts a Punch only if its room code is the console's room, its
member id names a member in the console's list, it carries the pair secret
from that member's entry, **and** it comes from one of the addresses the
entry allows (the public one, or the local one under the same-NAT rule).
The secret binds a Punch to this room and this pair, so a Punch is not
proof of anything when it lacks it: the local address in an entry is only a
member's own claim, and anyone who learns a room code, a member id or
an address still cannot forge one. Replies carry the same secret.

The path is open when a Punch with your nonce comes back, or any Punch
from that peer arrives. Use the address it came from from then on.

**Handing the socket over.** After the path is open, the game or netplay
code takes the socket over. It uses its own kinds (1 to 4) or its own
magic. A peer whose last reply was lost may still be sending Punch, so:

- before it hands over, a console keeps answering Punch for a grace
  period of 2 seconds after its path opened (and may take longer if it
  has not yet been answered itself), and
- the in-game receiver, on both the GameCube LAN and netplay sides,
  must drop a datagram of kind 0x1B silently, with no reply and no error.

The prober gives up after its 5 seconds. Punch carries nothing that has to
be acted on after the path is open.

## Local addresses

Two consoles behind one router share a public IP, and many routers do
not send traffic from inside back to their own public address (no
hairpin NAT). When two members have the same public IP the server sets
flag bit 2 (same NAT) in their entries for each other. Consoles then probe
the local address from the entry **and** the public one (see Punch).
Without the flag, a console uses the public address only and never probes
the peer's local address.

**Consoles must treat a peer's local address as hostile input.** Any
member can put any private address in it. A console punches a peer's local
address only when the entry has the same-NAT flag set, only to the port
that peer reported, and gives up after a short time (5 seconds), never
sending anything else there. Public addresses and ports are
the ones the server saw and are safe to punch.

The local address is unverified. The server accepts only `0.0.0.0:0` or
an address in 10/8, 172.16/12, 192.168/16 or 169.254/16 with a non-zero
port, and refuses anything else with Error 1, so a console cannot point
others at a stranger's address. The server never sends anything to a
reported local address, only to the public one it saw.

## Room list

Rooms created with the public flag appear in a read-only list for the
RiftWii website and the Discord bot. A private room (the default) never
appears in it or in any other output of the server. The list is plain HTTP
JSON, served only when the server is started with `-http ADDR`; it is meant
to sit behind an HTTPS reverse proxy (see deploy/DEPLOY.md). It is a
separate listener from the UDP protocol and has no other function.

`GET /v1/rooms` (and `HEAD`; every other method gets 405) returns:

```json
{"rooms":[
  {"code":"KART-42QX","game":"GM4E01","rev":0,"mode":"lan","players":2,"max":4,"open_seconds":93},
  {"code":"7MBD-RW3N","game":"RSBE01","rev":1,"mode":"netplay","players":1,"max":2,"open_seconds":12}
]}
```

| Field | Type | Meaning |
|---|---|---|
| code | string | the room code in display form, `KART-42QX`: what a player types |
| game | string | the 6-character game ID |
| rev | number | disc revision |
| mode | string | `"lan"` (GameCube LAN play) or `"netplay"` |
| players | number | members now in the room, host included |
| max | number | seats |
| open_seconds | number | how long the room has been open, as of when the list was built |

- One entry per public room that is open. Rooms with a free seat come
  first, oldest first; full ones follow. At most 200 entries (`-http-max-rooms`).
- `?game=GM4E01` keeps only that game ID (exactly six letters or digits, else 400).
- `GET /v1/stats` returns counts only: `{"rooms_open":3,"rooms_public":2,
  "rooms_private":1,"players":5,"players_public":4,"players_private":1}`.
- There is **no** address, port, member id, token, pack hash or any text a
  player typed anywhere in the output. Rooms have no names. Clients should ignore
  fields they do not know, in case one is added later.
- The list is built from a snapshot at most every 3 seconds (`-http-refresh`),
  so a room can take up to that long to appear or disappear, and
  `open_seconds` can be that stale. Responses carry `Cache-Control:
  public, max-age=10` and `Access-Control-Allow-Origin` set from
  `-http-origin` (default `https://riftwii.com`; empty sends none).
- Other paths get 404. Requests have read and write timeouts and small header limits.

A code in the list is the room's secret in the sense that anyone who can
read it can try to join; that is the point of a public room. The join
checks (same game, revision and pack hash) and limits still apply. Hosts
should only choose public when they want strangers.

## Guessing codes

A room code is 40 bits and there are at most 4096 rooms, so a random guess
hits a room with probability 4096 / 2^40, about 1 in 270 million. The
defences, in order:

- Create and Join need the cookie round trip, so the source address is
  real; each address gets a small join budget and every wrong code or
  mismatch costs it extra tokens (about one wrong guess every 18 s once
  its burst of 6 is used).
- A global budget of failed joins (default 100 per 10 s, all addresses
  together): past it, **every** Join is refused with error 10 until the
  window ends, and the server logs it once.
- At the default numbers a botnet is held to about 10 guesses per second
  in total, about 10 months of guessing, on average, to hit one room.

Not done: a lockout per room. A wrong code names no room, so a guess cannot
be attributed to one.

Remaining risk: while an attack keeps the global budget used up, ordinary
joins fail with "server busy" for the rest of each window (a denial of
service for new joiners that costs the attacker only 100 wrong guesses per
window). A member who has a code can pass it on, as with
any room code. A guessed code gives only the room's member addresses
after the game, revision and pack are matched, and a seat in it.

## Rooms

- Max 8 members; the host is member 0 and never changes.
- Seats per public address: by default as many as the room has, so two
  households with several Wiis each can share one room. `-max-per-ip-per-room`
  limits it.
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
