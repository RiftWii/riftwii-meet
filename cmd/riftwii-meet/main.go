// SPDX-License-Identifier: GPL-3.0-or-later

// Command riftwii-meet is RiftWii's meeting server: room codes and
// introductions for hole punching. It never relays game packets.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RiftWii/riftwii-meet/meet"
)

var version = "dev"

func main() {
	var cfg meet.Config
	listen := flag.String("listen", ":53781", "UDP address to listen on (IPv4)")
	level := flag.String("log-level", "info", "log level: debug, info, warn, error (debug logs full addresses)")
	showVer := flag.Bool("version", false, "print the version and exit")
	flag.DurationVar(&cfg.MemberTimeout, "member-timeout", 30*time.Second, "drop a member silent for this long (a silent host closes its room)")
	flag.DurationVar(&cfg.RoomMaxAge, "room-max-age", 6*time.Hour, "close any room after this long")
	flag.DurationVar(&cfg.CreateEvery, "create-interval", 30*time.Second, "one room-create token per this long per address")
	flag.DurationVar(&cfg.JoinEvery, "join-interval", 6*time.Second, "one join token per this long per address")
	flag.IntVar(&cfg.MaxRooms, "max-rooms", 4096, "rooms open at once")
	flag.IntVar(&cfg.MaxRoomsPerIP, "max-rooms-per-ip", 2, "rooms one address may host")
	flag.IntVar(&cfg.MaxMembers, "max-members", 8, "seats in a room, host included (2-8)")
	flag.IntVar(&cfg.MaxPerIPPerRoom, "max-per-ip-per-room", 0, "seats one public address may hold in a room, for consoles behind one router (0 = as many as the room has)")
	flag.IntVar(&cfg.FailBudget, "fail-budget", 100, "failed joins (wrong code or mismatch), all addresses together, allowed per -fail-interval; past it every join is refused until the interval ends")
	flag.DurationVar(&cfg.FailInterval, "fail-interval", 10*time.Second, "window for -fail-budget")
	flag.IntVar(&cfg.CreateBurst, "create-burst", 3, "room creates allowed in a burst per address")
	flag.IntVar(&cfg.JoinBurst, "join-burst", 6, "join attempts allowed in a burst per address")
	flag.Parse()
	if *showVer {
		fmt.Println("riftwii-meet", version)
		return
	}
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(*level)); err != nil {
		fmt.Fprintln(os.Stderr, "bad -log-level:", err)
		os.Exit(2)
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "bad settings:", err)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lv}))
	cfg.Logger = log

	addr, err := net.ResolveUDPAddr("udp4", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bad -listen:", err)
		os.Exit(2)
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Info("listening", "version", version, "port", conn.LocalAddr().(*net.UDPAddr).Port)
	err = meet.Serve(ctx, conn, meet.New(cfg))
	conn.Close()
	log.Info("stopped")
	if err != nil {
		os.Exit(1)
	}
}
