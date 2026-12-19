// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/meet"
)

func startServer(t *testing.T, cfg meet.Config) string {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { meet.Serve(ctx, conn, meet.New(cfg)); close(done) }()
	t.Cleanup(func() { cancel(); <-done; conn.Close() })
	return conn.LocalAddr().String()
}

// The same limits the README gives for running the selftest.
var roomy = meet.Config{CreateBurst: 20, JoinBurst: 100, JoinEvery: 100 * time.Millisecond, FailBudget: 1000}

func TestSelftestPassesAgainstARealServer(t *testing.T) {
	var out bytes.Buffer
	ok := runSelftest(startServer(t, roomy), &out)
	t.Log("\n" + out.String())
	if !ok || strings.Contains(out.String(), "FAIL") {
		t.Fatal("selftest failed")
	}
	if n := strings.Count(out.String(), "PASS"); n < 11 {
		t.Fatalf("only %d steps passed", n)
	}
}

func TestSelftestFailsWhenTheLimitsAreTight(t *testing.T) {
	// Default limits run out before the script does: it must say FAIL and return false.
	var out bytes.Buffer
	if runSelftest(startServer(t, meet.Config{}), &out) {
		t.Fatalf("passed against default limits?\n%s", out.String())
	}
	if !strings.Contains(out.String(), "FAIL") {
		t.Fatal("no FAIL printed")
	}
}

func TestLocalTargetsOnlyWithTheFlag(t *testing.T) {
	// Covered through targets(): see below.
	e := entryWith(0, "192.168.1.5", 53780)
	if n := len(targets(e)); n != 1 {
		t.Fatalf("%d targets without the flag", n)
	}
	e = entryWith(4, "192.168.1.5", 53780)
	if n := len(targets(e)); n != 2 {
		t.Fatalf("%d targets with the flag", n)
	}
	e = entryWith(4, "8.8.8.8", 53780) // not private: never probed
	if n := len(targets(e)); n != 1 {
		t.Fatalf("probed a public local address")
	}
}
