// SPDX-License-Identifier: GPL-3.0-or-later

// Command meet-probe is a small console stand-in for testing a riftwii-meet
// server: it creates and joins rooms, sends keepalives and Punch probes, and
// can run a scripted check of a live server. It talks only to the server
// named by -server and to the peer addresses that server reports, and it
// forwards nothing.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  meet-probe host -server ADDR -game GAMEID [-mode lan|netplay] [-pack HEX] [-rev N] [-max N] [-local IP:PORT] [-public] [-legacy-create]
  meet-probe join -server ADDR -code KART-42QX -game GAMEID [-mode lan|netplay] [-pack HEX] [-rev N] [-local IP:PORT]
  meet-probe selftest -server ADDR [-http URL]
  meet-probe rooms -http URL [-game GAMEID]`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "host", "join":
		os.Exit(runRoom(os.Args[1], os.Args[2:]))
	case "selftest":
		fs := flag.NewFlagSet("selftest", flag.ExitOnError)
		server := fs.String("server", "", "meeting server host:port")
		httpURL := fs.String("http", "", "base URL of the room list (http://127.0.0.1:8781); without it the list steps are skipped")
		fs.Parse(os.Args[2:])
		if *server == "" {
			usage()
		}
		if !runSelftest(*server, *httpURL, os.Stdout) {
			os.Exit(1)
		}
	case "rooms":
		fs := flag.NewFlagSet("rooms", flag.ExitOnError)
		httpURL := fs.String("http", "", "base URL of the room list")
		game := fs.String("game", "", "only this game ID")
		fs.Parse(os.Args[2:])
		if *httpURL == "" {
			usage()
		}
		os.Exit(printRooms(*httpURL, *game, os.Stdout))
	default:
		usage()
	}
}

func parseLocal(s string) (proto.Local, error) {
	var l proto.Local
	if s == "" {
		return l, nil
	}
	ap, err := parseAddrPort(s)
	if err != nil || !ap.Addr().Is4() || !(ap.Addr().IsPrivate() || ap.Addr().IsLinkLocalUnicast()) {
		return l, fmt.Errorf("-local must be a private IPv4 address and port, like 192.168.1.20:53780: %q", s)
	}
	l.IP, l.Port = ap.Addr().As4(), ap.Port()
	return l, nil
}

func runRoom(role string, args []string) int {
	fs := flag.NewFlagSet(role, flag.ExitOnError)
	server := fs.String("server", "", "meeting server host:port")
	game := fs.String("game", "", "game ID, six letters or digits (GM4E01)")
	modeS := fs.String("mode", "lan", "lan or netplay")
	pack := fs.String("pack", "", "pack/settings hash in hex (netplay)")
	rev := fs.Uint("rev", 0, "disc revision")
	max := fs.Uint("max", 4, "max players (host)")
	public := fs.Bool("public", false, "list the room in the public room list (host)")
	legacy := fs.Bool("legacy-create", false, "send the protocol version 1 Create, with no attempt nonce (host)")
	local := fs.String("local", "", "report this LAN address as IP:PORT (a private IPv4) and bind the socket to that port; default: this machine's own LAN address and the socket's real port")
	noLocal := fs.Bool("no-local", false, "report no local address")
	codeS := fs.String("code", "", "room code (join)")
	fs.Parse(args)
	if *server == "" || len(*game) != proto.GameIDLen {
		usage()
	}
	var g proto.GameID
	copy(g[:], *game)
	if !proto.ValidGameID(g) {
		fmt.Fprintln(os.Stderr, "bad -game")
		return 2
	}
	mode := uint8(proto.ModeLAN)
	switch *modeS {
	case "lan":
	case "netplay":
		mode = proto.ModeNetplay
	default:
		fmt.Fprintln(os.Stderr, "bad -mode")
		return 2
	}
	var hash uint32
	if *pack != "" {
		v, err := strconv.ParseUint(*pack, 16, 32)
		if err != nil {
			fmt.Fprintln(os.Stderr, "bad -pack")
			return 2
		}
		hash = uint32(v)
	}
	if *rev > 255 {
		fmt.Fprintln(os.Stderr, "-rev must be 0 to 255")
		return 2
	}
	if role == "host" && (*max < 2 || *max > 8) {
		fmt.Fprintln(os.Stderr, "-max must be 2 to 8")
		return 2
	}
	if *noLocal && *local != "" {
		fmt.Fprintln(os.Stderr, "-local and -no-local together make no sense")
		return 2
	}
	want, err := parseLocal(*local)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	t0 := time.Now()
	logf := func(f string, a ...any) { fmt.Printf("[+%6.3fs] %s\n", time.Since(t0).Seconds(), fmt.Sprintf(f, a...)) }
	c, err := newConsoleOn(role, *server, want.Port, logf)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer c.close()
	var loc proto.Local // reported as the socket really is, never a made-up port
	switch {
	case *noLocal:
	case *local != "":
		loc = proto.Local{IP: want.IP, Port: c.localPort()}
	default:
		if l, ok := c.lanLocal(); ok {
			loc = l
		} else {
			logf("no private LAN address found for the route to the server: reporting none")
		}
	}

	if role == "host" {
		c.legacyCreate = *legacy
		_, ec, err := c.doCreate(mode, uint8(*rev), uint8(*max), g, hash, loc, *public)
		if err != nil || ec != 0 {
			logf("create failed: %v %s", err, errName(ec))
			return 1
		}
		logf("ROOM CODE: %s", proto.FormatCode(c.code))
	} else {
		code, ok := proto.ParseCode(*codeS)
		if !ok {
			fmt.Fprintln(os.Stderr, "bad -code")
			return 2
		}
		_, ec, err := c.doJoin(code, mode, uint8(*rev), g, hash, loc)
		if err != nil || ec != 0 {
			logf("join failed: %v %s", err, errName(ec))
			return 1
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	every := time.Duration(c.keepaliveS) * time.Second
	if every <= 0 {
		every = 10 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			logf("leaving")
			c.leave()
			time.Sleep(100 * time.Millisecond)
			return 0
		case <-tick.C:
			c.keepalive()
		case <-poll.C:
			if cl := c.closedMsg(); cl != nil {
				logf("the room is closed (reason %d)", cl.Reason)
				return 0
			}
		}
	}
}

func errName(code uint8) string {
	names := map[uint8]string{
		proto.ErrBadRequest: "bad request", proto.ErrNoSuchRoom: "no such room", proto.ErrRoomFull: "room full",
		proto.ErrGameMismatch: "game mismatch", proto.ErrRevisionMismatch: "revision mismatch",
		proto.ErrPackMismatch: "pack mismatch", proto.ErrModeMismatch: "mode mismatch",
		proto.ErrRateLimited: "rate limited", proto.ErrAddressRooms: "address room limit",
		proto.ErrServerBusy: "server busy", proto.ErrAddressMembers: "address seat limit",
		proto.ErrHostingGuests: "host with guests: leave first",
	}
	if n, ok := names[code]; ok {
		return fmt.Sprintf("error %d (%s)", code, n)
	}
	return fmt.Sprintf("error %d", code)
}
