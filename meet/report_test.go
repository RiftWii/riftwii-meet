// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

func TestReportHoldsNoCodesOrAddresses(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100, JoinBurst: 100, MaxRoomsPerIP: 100})
	pub := mustCreated(t, e.createPub("203.0.113.5:4000", proto.ModeLAN, 0, 4, true))
	e.clk.advance(time.Second)
	priv := mustCreated(t, e.createPub("203.0.113.6:4000", proto.ModeNetplay, 0xCAFEBABE, 2, false))
	_, joined := e.joinMsg("198.51.100.9:5000", proto.Join{Code: priv.Code, Mode: 2, Game: game, PackHash: 0xCAFEBABE,
		Local: proto.Local{IP: [4]byte{192, 168, 7, 7}, Port: 53780}})
	guest := joined.(*proto.Joined)
	e.clk.advance(10 * time.Second)
	r := e.c.Report("v9")
	masked := *r
	masked.Instance = "x" // its random digits could match a port below
	b, err := json.Marshal(&masked)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for _, bad := range []string{"203.0.113", "198.51.100", "192.168", "4000", "5000", "53780",
		string(pub.Code[:]), proto.FormatCode(pub.Code), string(priv.Code[:]), proto.FormatCode(priv.Code),
		string(priv.Token[:]), string(guest.Token[:]), "token", "code\":\"", "hash", "cookie", "member", "addr", "port",
		"cafebabe", "CAFEBABE", "3405691582", e.c.tag(ap("203.0.113.5:4000"))} {
		if strings.Contains(body, bad) {
			t.Fatalf("report contains %q:\n%s", bad, body)
		}
	}
	if regexp.MustCompile(`\d+\.\d+\.\d+\.\d+`).MatchString(body) {
		t.Fatalf("something like an address in the report:\n%s", body)
	}
	// Exactly these fields.
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	keys := func(m any, want ...string) {
		t.Helper()
		o := m.(map[string]any)
		if len(o) != len(want) {
			t.Fatalf("fields %v, want %v", o, want)
		}
		for _, k := range want {
			if _, ok := o[k]; !ok {
				t.Fatalf("no %q in %v", k, o)
			}
		}
	}
	keys(got, "instance", "version", "uptime_s", "totals", "counters", "refusals", "games", "rooms")
	keys(got["totals"], "rooms_open", "rooms_public", "rooms_private", "players", "players_public", "players_private")
	keys(got["counters"], "created", "joined", "expired")
	keys(got["rooms"].([]any)[0], "serial", "game", "rev", "mode", "public", "players", "max", "open_seconds")

	want := []ReportRoom{
		{Serial: 2, Game: "GM4E01", Mode: "netplay", Players: 2, Max: 2, OpenSeconds: 10},
		{Serial: 1, Game: "GM4E01", Mode: "lan", Public: true, Players: 1, Max: 4, OpenSeconds: 11},
	}
	if !reflect.DeepEqual(r.Rooms, want) {
		t.Fatalf("rooms %+v", r.Rooms)
	}
	if r.Totals != (Totals{2, 1, 1, 3, 1, 2}) || r.Counters != (ReportCounters{2, 1, 0}) || r.Version != "v9" || r.UptimeS != 11 {
		t.Fatalf("%+v", r)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(r.Instance) || r.Instance != e.c.Report("v9").Instance ||
		r.Instance == New(Config{}).Report("v9").Instance {
		t.Fatal("instance id", r.Instance)
	}
	if !reflect.DeepEqual(r.Games, []ReportGame{{"lan", "GM4E01", 1}, {"netplay", "GM4E01", 1}}) || len(r.Refusals) != 0 {
		t.Fatalf("%+v %+v", r.Games, r.Refusals)
	}
	// An empty server sends empty lists, not null.
	b, _ = json.Marshal(New(Config{}).Report(""))
	if strings.Contains(string(b), "null") {
		t.Fatal(string(b))
	}
}

func TestReportCountsEveryRefusal(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 3, CreateEvery: time.Hour, JoinBurst: 3, JoinEvery: time.Hour, MaxRooms: 1})
	count := func(kind string, code int) uint64 {
		for _, f := range e.c.Report("").Refusals {
			if f.Kind == kind && f.Code == code {
				return f.Count
			}
		}
		return 0
	}
	e.create("1.1.1.1:1", proto.ModeLAN, 0, 4)
	e.create("2.2.2.2:2", proto.ModeLAN, 0, 4) // server full
	e.create("3.3.3.3:3", proto.ModeLAN, 0, 9) // bad request
	for i := 0; i < 3; i++ {
		e.create("2.2.2.2:2", proto.ModeLAN, 0, 4)
	}
	// 2.2.2.2 had 3 tokens: 3 busy, then rate limited.
	if count("create", proto.ErrServerBusy) != 3 || count("create", proto.ErrRateLimited) != 1 ||
		count("create", proto.ErrBadRequest) != 1 {
		t.Fatalf("%+v", e.c.Report("").Refusals)
	}
	for i := 0; i < 3; i++ {
		e.joinMsg("4.4.4.4:4", proto.Join{Code: zzCode, Mode: 1, Game: game})
	}
	// A failed guess costs extra tokens, so the second or third try is limited.
	if count("join", proto.ErrNoSuchRoom) == 0 || count("join", proto.ErrRateLimited) == 0 ||
		count("join", proto.ErrNoSuchRoom)+count("join", proto.ErrRateLimited) != 3 {
		t.Fatalf("%+v", e.c.Report("").Refusals)
	}
	// Stats.Refused keeps its meaning: join refusals other than the limits.
	if s := e.c.Stats(); s.Refused != count("join", proto.ErrNoSuchRoom) {
		t.Fatalf("%+v", s)
	}
}

func TestReportGamesAndRoomsAreBounded(t *testing.T) {
	e := newEnv(t, Config{})
	c := e.c
	c.mu.Lock()
	for i := 0; i < maxGameKeys+40; i++ {
		c.countGame(proto.ModeLAN, string([]byte{'G', byte('A' + i/26/26), byte('A' + i/26%26), byte('A' + i%26), '0', '1'}))
	}
	c.countGame(proto.ModeNetplay, "ZZZZ01")
	c.countGame(proto.ModeLAN, "GAAA01") // already counted: still under its own name
	c.mu.Unlock()
	games := c.Report("").Games
	other := map[string]uint64{}
	for _, g := range games {
		if g.Game == "other" {
			other[g.Mode] = g.Count
		}
		if g.Game == "GAAA01" && g.Count != 2 {
			t.Fatal(g)
		}
	}
	if len(games) != maxGameKeys+2 || other["lan"] != 40 || other["netplay"] != 1 {
		t.Fatal(len(games), other)
	}

	e = newEnv(t, Config{CreateBurst: 1000, MaxRoomsPerIP: 1000, MaxRooms: 1000})
	for i := 0; i < maxReportRooms+5; i++ {
		e.create("1.1.1."+itoa(i%250+1)+":"+itoa(1000+i), proto.ModeLAN, 0, 2)
	}
	r := e.c.Report("")
	if len(r.Rooms) != maxReportRooms || r.Totals.RoomsOpen != maxReportRooms+5 ||
		r.Rooms[0].Serial != maxReportRooms+5 || r.Rooms[maxReportRooms-1].Serial != 6 {
		t.Fatal(len(r.Rooms), r.Totals, r.Rooms[0])
	}
}

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func TestReporterPostsAndLogsOnlyChanges(t *testing.T) {
	secret := strings.Repeat("k", 40)
	var mu sync.Mutex
	status, hits, elsewhere := http.StatusNoContent, 0, 0
	var last Report
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere++
		mu.Unlock()
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if r.Method != "POST" || r.URL.Path != "/base/v1/meet" || r.Header.Get("Authorization") != "Bearer "+secret ||
			r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &last) != nil {
			t.Errorf("bad request %s %s", r.Method, r.URL)
		}
		hits++
		if status == http.StatusFound {
			http.Redirect(w, r, other.URL, status)
			return
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	// A proxy in the environment would see the secret: it must not be used.
	t.Setenv("HTTP_PROXY", other.URL)
	t.Setenv("http_proxy", other.URL)

	log := &logBuf{}
	e := newEnv(t, Config{})
	e.create("1.1.1.1:1", proto.ModeLAN, 0, 4)
	p, err := NewReporter(e.c, srv.URL+"/base/", []byte(secret), "v1", slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if p.every != 10*time.Second || p.client.Timeout != 3*time.Second || p.client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("settings")
	}
	p.every = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	seen := func(n int) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return hits >= n }
	}
	after := func(code, n int) {
		mu.Lock()
		status = code
		n += hits
		mu.Unlock()
		waitFor(t, "reports", seen(n))
	}
	waitFor(t, "reports", seen(3))
	if log.String() != "" {
		t.Fatal("logged while reachable: " + log.String())
	}
	after(http.StatusFound, 4)
	after(http.StatusInternalServerError, 4)
	after(http.StatusNoContent, 4)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("did not stop")
	}
	mu.Lock()
	defer mu.Unlock()
	if elsewhere != 0 {
		t.Fatal("the request left for another host", elsewhere)
	}
	if last.Version != "v1" || last.Counters.Created != 1 || len(last.Rooms) != 1 {
		t.Fatalf("%+v", last)
	}
	out := log.String()
	if strings.Count(out, "stats report failed") != 1 || strings.Count(out, "stats reports work again") != 1 || strings.Contains(out, secret) {
		t.Fatal(out)
	}
}

// A collector that accepts and never answers must not hold up the server,
// and the reporter must still stop at once.
func TestHungCollectorDoesNotBlock(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			accepted <- c
		}
	}()
	e := newEnv(t, Config{})
	p, err := NewReporter(e.c, "http://"+ln.Addr().String(), []byte(strings.Repeat("k", 32)), "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	p.every = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	c := <-accepted
	defer c.Close()
	start := time.Now()
	mustCreated(t, e.create("1.1.1.1:1", proto.ModeLAN, 0, 4))
	if d := time.Since(start); d > time.Second {
		t.Fatal("Handle waited", d)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("did not stop with a request in flight")
	}
}

func itoa(i int) string { return strconv.Itoa(i) }
