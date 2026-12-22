# riftwii-meet

The meeting server for [RiftWii](https://github.com/KakarottoCake/Riftwii).
It lets two or more Wiis find each other over the internet without
router port forwarding.

**What it does:** hands out short room codes, checks that everyone in a
room has the same game, disc revision and (for netplay) mod list, and tells
each console the others' public address and port so they can open a direct
path (UDP hole punching). One server serves both GameCube LAN play (the
Broadband Adapter, RiftWii issue 794) and netplay (PR 799).

**What it does not do:** it is **not a relay**. It never forwards a game
packet, ever; consoles talk to each other directly. When a router makes a
direct path impossible, the player uses "Host over the internet" with a
forwarded port instead. It keeps no accounts and no database; rooms live in
memory and vanish on restart (unless you turn on stats reporting, below, and
the collector keeps the counts). It never replies with more bytes than an
unverified address sent it, and it logs no IP addresses at the default level.

The wire format is in [docs/PROTOCOL.md](docs/PROTOCOL.md).

## Build and run

Needs Go 1.22 or later.

```sh
make build            # static binary: ./riftwii-meet
./riftwii-meet -listen :53781
```

Common flags (`./riftwii-meet -h` lists all): `-listen`, `-log-level`
(`debug` also logs full addresses), `-max-rooms`, `-max-rooms-per-ip`,
`-max-members`, `-max-per-ip-per-room` (seats one public address may hold in
a room; 0, the default, means as many as the room has, so consoles behind
one router can all join), `-member-timeout` (3 s to 65535 s; the server refuses to start outside that), `-room-max-age`,
`-create-burst`, `-create-interval`, `-join-burst`, `-join-interval`,
`-fail-budget` and `-fail-interval` (global limit on wrong room codes),
and the optional public room list: `-http ADDR` (off by default),
`-http-origin`, `-http-refresh`, `-http-max-rooms`.

Optional stats reporting (off by default): `-report-url` with
`-report-secret-file` posts counts to a private stats collector every 10 s,
as JSON to `<url>/v1/meet` with the file's secret as a Bearer token. The
report holds room and player counts, counters since the server started
(rooms created, joins, expiries, refusals by error code, rooms per mode and
game ID) and up to 200 open rooms, private ones included (serial number,
game, revision, mode, public or private, players, seats, age). It holds no
room code, address, token, cookie, member id or pack hash. The URL must be
`https`, or `http` to localhost or a loopback or private IP address. A collector that
is slow or down does not affect the server. Game IDs are whatever the
console sends, so treat the per-game counts as a guide: after 512 different
mode and game pairs, new ones are counted as `other` until a restart.

Default UDP port is 53781 (the Wii's LAN port is 53780). To run it on a
server, see [deploy/DEPLOY.md](deploy/DEPLOY.md).

## Test

```sh
make test             # go vet, go test -race, a short fuzz run of the decoder
```

## Testing a deployment

`cmd/meet-probe` stands in for a console, using the same `proto` package as
the server. It talks only to the server you name and to the peer addresses
that server reports.

```sh
go build -o meet-probe ./cmd/meet-probe

# on one machine: create a room, print the code (KART-42QX style), keep it alive
./meet-probe host -server meet.example.org:53781 -game GM4E01

# on another (or another terminal): join it
./meet-probe join -server meet.example.org:53781 -game GM4E01 -code KART-42QX
```

Each prints its steps with timings and `DIRECT OK <peer>` when a Punch comes
back. Ctrl-C sends Leave. Netplay rooms: add `-mode netplay -pack HEX`.

`host -public` lists the room in the public list; `./meet-probe rooms -http
http://127.0.0.1:8781` prints that list.

`host` sends a protocol version 2 Create (with an attempt nonce) and checks
that the Created echoes it; `host -legacy-create` sends the version 1
Create, to check that a server still answers the first clients.

`meet-probe selftest -server ADDR [-http URL]` runs a scripted check (rooms, old and new Creates, peer lists,
Punch between three local sockets, refusals, retried Join, leave and close,
the amplification rule, the rate limit, and with `-http` the public list:
a public room listed with the right fields, a private one not, no address
anywhere in the JSON, a closed room gone) and exits nonzero on any FAIL. Its
consoles share one address, so run the server it tests with roomy limits:

```sh
./riftwii-meet -listen 127.0.0.1:53781 -create-burst 20 -join-burst 100 \
    -join-interval 100ms -fail-budget 1000 -http 127.0.0.1:8781 -http-refresh 1s
./meet-probe selftest -server 127.0.0.1:53781 -http http://127.0.0.1:8781
```

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).
