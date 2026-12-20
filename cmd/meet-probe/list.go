// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

type listedRoom struct {
	Code        string `json:"code"`
	Game        string `json:"game"`
	Rev         int    `json:"rev"`
	Mode        string `json:"mode"`
	Players     int    `json:"players"`
	Max         int    `json:"max"`
	OpenSeconds int    `json:"open_seconds"`
}

var httpClient = &http.Client{Timeout: 5 * time.Second}

// fetchRooms does one GET of base/v1/rooms and returns the raw body and the
// decoded rooms. base must be an http or https URL; only GET is ever sent.
func fetchRooms(base, game string) (string, []listedRoom, map[string]bool, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, nil, fmt.Errorf("bad -http URL %q (want http://host:port)", base)
	}
	u.Path += "/v1/rooms"
	if game != "" {
		var id proto.GameID
		copy(id[:], game)
		if len(game) != proto.GameIDLen || !proto.ValidGameID(id) {
			return "", nil, nil, fmt.Errorf("bad -game %q", game)
		}
		u.RawQuery = url.Values{"game": {game}}.Encode()
	}
	resp, err := httpClient.Get(u.String())
	if err != nil {
		return "", nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", nil, nil, err
	}
	if resp.StatusCode != 200 {
		return string(body), nil, nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var wrap struct {
		Rooms []json.RawMessage `json:"rooms"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return string(body), nil, nil, err
	}
	var rooms []listedRoom
	keys := map[string]bool{}
	for _, raw := range wrap.Rooms {
		var rm listedRoom
		if err := json.Unmarshal(raw, &rm); err != nil {
			return string(body), nil, nil, err
		}
		rooms = append(rooms, rm)
		var m map[string]json.RawMessage
		json.Unmarshal(raw, &m)
		for k := range m {
			keys[k] = true
		}
	}
	return string(body), rooms, keys, nil
}

func printRooms(base, game string, out io.Writer) int {
	_, rooms, _, err := fetchRooms(base, game)
	if err != nil {
		fmt.Fprintln(out, "rooms:", err)
		return 1
	}
	if len(rooms) == 0 {
		fmt.Fprintln(out, "no public rooms")
		return 0
	}
	fmt.Fprintf(out, "%-10s %-7s %-4s %-8s %-8s %s\n", "CODE", "GAME", "REV", "MODE", "PLAYERS", "OPEN")
	for _, r := range rooms {
		fmt.Fprintf(out, "%-10s %-7s %-4d %-8s %d/%-6d %ds\n", r.Code, r.Game, r.Rev, r.Mode, r.Players, r.Max, r.OpenSeconds)
	}
	return 0
}

var dottedQuad = regexp.MustCompile(`\d+\.\d+\.\d+\.\d+`)

// listChecks runs the public room list steps. Without -http they are skipped.
func listChecks(r *runner, server, httpURL string, _ []*console, out io.Writer) {
	if httpURL == "" {
		fmt.Fprintln(out, "SKIP     the public room list steps (run with -http URL to include them)")
		return
	}
	quiet := func(string, ...any) {}
	P, err1 := newConsole("public-host", server, quiet)
	Q, err2 := newConsole("private-host", server, quiet)
	if err1 != nil || err2 != nil {
		r.check("open sockets for the list steps", false, "%v %v", err1, err2)
		return
	}
	defer P.close()
	defer Q.close()
	pub, ec, err := P.doCreate(proto.ModeLAN, 2, 4, gGame, 0, noLoc, true)
	priv, ec2, err2b := Q.doCreate(proto.ModeLAN, 2, 4, gGame, 0, noLoc, false)
	if !r.check("a public and a private room are created", pub != nil && priv != nil, "%s %v / %s %v", errName(ec), err, errName(ec2), err2b) {
		return
	}
	pubCode, privCode := proto.FormatCode(pub.Code), proto.FormatCode(priv.Code)

	var body string
	var rooms []listedRoom
	var keys map[string]bool
	var lerr error
	found := waitFor(12*time.Second, func() bool {
		body, rooms, keys, lerr = fetchRooms(httpURL, "")
		for _, rm := range rooms {
			if rm.Code == pubCode {
				return true
			}
		}
		return false
	})
	if !r.check("the public room is listed", found, "list error %v; body %q", lerr, body) {
		return
	}
	var got listedRoom
	for _, rm := range rooms {
		if rm.Code == pubCode {
			got = rm
		}
	}
	r.check("it has the right fields", got.Game == "GM4E01" && got.Rev == 2 && got.Mode == "lan" && got.Players == 1 &&
		got.Max == 4 && got.OpenSeconds >= 0, "%+v", got)
	listedPriv := strings.Contains(body, privCode) || strings.Contains(body, string(priv.Code[:]))
	r.check("the private room is not listed", !listedPriv, "")

	allowed := map[string]bool{"code": true, "game": true, "rev": true, "mode": true, "players": true, "max": true, "open_seconds": true}
	extra := ""
	for k := range keys {
		if !allowed[k] {
			extra = k
		}
	}
	host, _, _ := net.SplitHostPort(server)
	leaks := dottedQuad.FindString(body)
	for _, s := range localAddrStrings(host) {
		if strings.Contains(body, s) {
			leaks = s
		}
	}
	r.check("the list contains no address and no unexpected field", leaks == "" && extra == "", "address-like %q, extra field %q", leaks, extra)

	// The game filter: every room returned has the game asked for, the
	// other game's list leaves our room out, and ours lists it. Another
	// public room of either game on the server does not matter.
	_, other, _, errO := fetchRooms(httpURL, "GALE01")
	_, mine, _, errM := fetchRooms(httpURL, "GM4E01")
	filterOK := errO == nil && errM == nil
	hasMine := false
	for _, rm := range other {
		if rm.Game != "GALE01" || rm.Code == pubCode {
			filterOK = false
		}
	}
	for _, rm := range mine {
		if rm.Game != "GM4E01" {
			filterOK = false
		}
		hasMine = hasMine || rm.Code == pubCode
	}
	r.check("the game filter works", filterOK && hasMine, "errors %v / %v; own game lists the room: %v", errO, errM, hasMine)

	P.leave()
	var goneErr error
	gone := waitFor(12*time.Second, func() bool {
		_, rooms, _, goneErr = fetchRooms(httpURL, "")
		if goneErr != nil {
			return false // a failed fetch proves nothing
		}
		for _, rm := range rooms {
			if rm.Code == pubCode {
				return false
			}
		}
		return true
	})
	r.check("a room disappears once closed", gone, "last fetch error: %v", goneErr)
	Q.leave()
}

// localAddrStrings are this machine's own addresses, plus the server's host,
// used as the "test IPs" that must never show up in the list.
func localAddrStrings(serverHost string) []string {
	out := []string{"127.0.0.1"}
	if serverHost != "" && net.ParseIP(serverHost) != nil {
		out = append(out, serverHost)
	}
	if as, err := net.InterfaceAddrs(); err == nil {
		for _, a := range as {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				out = append(out, ipn.IP.String())
			}
		}
	}
	return out
}
