// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

func (e *env) createPub(from string, mode uint8, hash uint32, max uint8, public bool) proto.Message {
	ck := e.cookieFor(from, proto.KindCreate)
	var fl uint8
	if public {
		fl = proto.CreatePublic
	}
	return e.only(e.send(from, &proto.Create{Cookie: ck, Mode: mode, Game: game, MaxPlayers: max, PackHash: hash, Flags: fl}), from)
}

func fetch(t *testing.T, h http.Handler, method, url string) (*httptest.ResponseRecorder, string) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, url, nil))
	b, _ := io.ReadAll(w.Result().Body)
	return w, string(b)
}

func TestPublicListShowsOnlyPublicRoomsAndNoAddresses(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100, JoinBurst: 100, MaxRoomsPerIP: 100})
	pub := mustCreated(t, e.createPub("203.0.113.5:4000", proto.ModeLAN, 0, 4, true))
	priv := mustCreated(t, e.createPub("203.0.113.6:4000", proto.ModeLAN, 0, 4, false))
	np := mustCreated(t, e.createPub("203.0.113.7:4000", proto.ModeNetplay, 0xCAFEBABE, 2, true))
	e.joinMsg("198.51.100.9:5000", proto.Join{Code: pub.Code, Mode: 1, Game: game,
		Local: proto.Local{IP: [4]byte{192, 168, 7, 7}, Port: 53780}})
	e.clk.advance(10 * time.Second)
	h := NewHTTPHandler(e.c, "https://riftwii.com")
	w, body := fetch(t, h, "GET", "/v1/rooms")
	if w.Code != 200 {
		t.Fatal(w.Code, body)
	}
	for _, bad := range []string{"203.0.113", "198.51.100", "192.168", "4000", "5000", "53780",
		string(priv.Code[:]), proto.FormatCode(priv.Code), "token", "hash", "cafebabe", "CAFEBABE", "3405691582"} {
		if strings.Contains(body, bad) {
			t.Fatalf("list contains %q:\n%s", bad, body)
		}
	}
	if regexp.MustCompile(`\d+\.\d+\.\d+\.\d+`).MatchString(body) {
		t.Fatalf("something like an address in the list:\n%s", body)
	}
	var got struct{ Rooms []map[string]any }
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Rooms) != 2 {
		t.Fatalf("%d rooms listed, want the 2 public ones:\n%s", len(got.Rooms), body)
	}
	allowed := map[string]bool{"code": true, "game": true, "rev": true, "mode": true, "players": true, "max": true, "open_seconds": true}
	byCode := map[string]map[string]any{}
	for _, r := range got.Rooms {
		for k := range r {
			if !allowed[k] {
				t.Fatalf("unexpected field %q", k)
			}
		}
		byCode[r["code"].(string)] = r
	}
	r := byCode[proto.FormatCode(pub.Code)]
	if r == nil || r["game"] != "GM4E01" || r["mode"] != "lan" || r["players"] != float64(2) || r["max"] != float64(4) ||
		r["rev"] != float64(0) || r["open_seconds"] != float64(10) {
		t.Fatalf("lan room: %v", r)
	}
	if r := byCode[proto.FormatCode(np.Code)]; r == nil || r["mode"] != "netplay" || r["max"] != float64(2) {
		t.Fatalf("netplay room: %v", r)
	}
	// Headers.
	for k, v := range map[string]string{"Content-Type": "application/json", "Cache-Control": "public, max-age=10",
		"Access-Control-Allow-Origin": "https://riftwii.com"} {
		if w.Header().Get(k) != v {
			t.Errorf("%s = %q", k, w.Header().Get(k))
		}
	}
	// Filter.
	_, body = fetch(t, h, "GET", "/v1/rooms?game=GALE01")
	if !strings.Contains(body, `"rooms":[]`) {
		t.Fatalf("filter: %s", body)
	}
	_, body = fetch(t, h, "GET", "/v1/rooms?game=GM4E01")
	if strings.Count(body, `"code"`) != 2 {
		t.Fatalf("filter: %s", body)
	}
	if w, _ := fetch(t, h, "GET", "/v1/rooms?game=nope!"); w.Code != 400 {
		t.Fatalf("bad game: %d", w.Code)
	}
	// Stats are counts only.
	_, body = fetch(t, h, "GET", "/v1/stats")
	var st Totals
	if err := json.Unmarshal([]byte(body), &st); err != nil || st != (Totals{3, 2, 1, 4, 3, 1}) {
		t.Fatalf("%v %+v %s", err, st, body)
	}
}

func TestListIsCachedAndRoomsDisappear(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100, MaxRoomsPerIP: 100})
	h := NewHTTPHandler(e.c, "")
	c := mustCreated(t, e.createPub("1.1.1.1:1", proto.ModeLAN, 0, 4, true))
	_, body := fetch(t, h, "GET", "/v1/rooms")
	if !strings.Contains(body, "KART") && !strings.Contains(body, proto.FormatCode(c.Code)) {
		t.Fatalf("new room missing: %s", body)
	}
	e.send("1.1.1.1:1", &proto.Leave{Code: c.Code, Token: c.Token})
	// Cached: the closed room is still shown, and no room lock is needed to see it.
	e.c.mu.Lock()
	_, cached := fetch(t, h, "GET", "/v1/rooms")
	e.c.mu.Unlock()
	if !strings.Contains(cached, proto.FormatCode(c.Code)) {
		t.Fatalf("not cached: %s", cached)
	}
	e.clk.advance(4 * time.Second)
	_, body = fetch(t, h, "GET", "/v1/rooms")
	if strings.Contains(body, proto.FormatCode(c.Code)) {
		t.Fatalf("closed room still listed: %s", body)
	}
	// No origin flag: no CORS header.
	if w, _ := fetch(t, h, "GET", "/v1/rooms"); w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("origin header sent with no origin set")
	}
}

func TestListCapAndOrder(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100, MaxRoomsPerIP: 100, ListMax: 3, MaxRooms: 100})
	var codes []proto.Code
	for i := 0; i < 5; i++ {
		c := mustCreated(t, e.createPub("1.1.1."+string(rune('1'+i))+":1", proto.ModeLAN, 0, 2, true))
		codes = append(codes, c.Code)
		e.clk.advance(time.Second)
	}
	// Fill the oldest room: it moves behind rooms with a free seat.
	e.joinMsg("9.9.9.9:1", proto.Join{Code: codes[0], Mode: 1, Game: game})
	e.clk.advance(5 * time.Second)
	s := e.c.Snapshot()
	if len(s.Rooms) != 3 || s.Totals.RoomsPublic != 5 {
		t.Fatalf("%d listed, totals %+v", len(s.Rooms), s.Totals)
	}
	if s.Rooms[0].Code != proto.FormatCode(codes[1]) {
		t.Fatalf("order: %+v", s.Rooms)
	}
}

func TestHTTPMethodsAndPaths(t *testing.T) {
	e := newEnv(t, Config{})
	h := NewHTTPHandler(e.c, "")
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
		if w, _ := fetch(t, h, m, "/v1/rooms"); w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
	if w, body := fetch(t, h, "HEAD", "/v1/rooms"); w.Code != 200 || body != "" {
		t.Errorf("HEAD: %d %q", w.Code, body)
	}
	for _, p := range []string{"/", "/v1", "/v1/rooms/x", "/v1/members", "/admin"} {
		if w, _ := fetch(t, h, "GET", p); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	srv := NewHTTPServer(h)
	if srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.ReadHeaderTimeout == 0 || srv.MaxHeaderBytes == 0 {
		t.Error("missing timeouts or limits")
	}
}

func TestRetriedCreateMustMatchPublicFlag(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100})
	a := mustCreated(t, e.createPub("1.1.1.1:1", proto.ModeLAN, 0, 4, false))
	b := mustCreated(t, e.createPub("1.1.1.1:1", proto.ModeLAN, 0, 4, false))
	if a.Code != b.Code {
		t.Fatal("same private retry made a new room")
	}
	c := mustCreated(t, e.createPub("1.1.1.1:1", proto.ModeLAN, 0, 4, true))
	if c.Code == a.Code {
		t.Fatal("a public Create was answered with the private room")
	}
	if s := e.c.Snapshot(); s.Totals.RoomsPublic != 1 || e.c.RoomCount() != 1 {
		t.Fatalf("%+v", s.Totals)
	}
}

func TestSpentRoomIsNotListed(t *testing.T) {
	e := newEnv(t, Config{CreateBurst: 100, MaxRoomsPerIP: 100})
	a := mustCreated(t, e.createPub("1.1.1.1:1", proto.ModeLAN, 0, 4, true))
	b := mustCreated(t, e.createPub("1.1.1.2:1", proto.ModeLAN, 0, 4, true))
	e.c.rooms[a.Code].nextID = 256 // every member id used
	s := e.c.Snapshot()
	if len(s.Rooms) != 1 || s.Rooms[0].Code != proto.FormatCode(b.Code) {
		t.Fatalf("%+v", s.Rooms)
	}
	if s.Totals.RoomsPublic != 2 {
		t.Fatalf("counts must still include it: %+v", s.Totals)
	}
}
