// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

// The stats report: counts and a short description of each open room, sent
// to a private stats collector. It holds no room code, address, port, token,
// cookie, member id or pack hash.

const (
	maxGameKeys    = 512 // game IDs come from clients, so the table is bounded
	otherGame      = "other"
	maxReportRooms = 200

	reportEvery   = 10 * time.Second
	reportTimeout = 3 * time.Second
	minSecretLen  = 32
)

type refusalKey struct{ kind, code uint8 }

type gameKey struct {
	mode uint8
	game string
}

func modeName(m uint8) string {
	if m == proto.ModeNetplay {
		return "netplay"
	}
	return "lan"
}

// refuse counts a refused Create or Join and builds its Error reply. The
// caller holds the core lock.
func (c *Core) refuse(to netip.AddrPort, kind, code uint8) []Out {
	c.refused[refusalKey{kind, code}]++
	return errOut(to, kind, code)
}

// countGame counts a created room. The caller holds the core lock.
func (c *Core) countGame(mode uint8, game string) {
	k := gameKey{mode, game}
	if _, ok := c.games[k]; !ok && len(c.games) >= maxGameKeys {
		k.game = otherGame
	}
	c.games[k]++
}

// Report is the server's state and its counters since it started.
type Report struct {
	Instance string          `json:"instance"` // random per process
	Version  string          `json:"version"`
	UptimeS  int64           `json:"uptime_s"`
	Totals   Totals          `json:"totals"`
	Counters ReportCounters  `json:"counters"`
	Refusals []ReportRefusal `json:"refusals"`
	Games    []ReportGame    `json:"games"`
	Rooms    []ReportRoom    `json:"rooms"` // private ones too, newest first, at most 200
}

// ReportCounters are cumulative since the server started.
type ReportCounters struct {
	Created uint64 `json:"created"`
	Joined  uint64 `json:"joined"`
	Expired uint64 `json:"expired"`
}

// ReportRefusal counts refused requests of one kind ("create" or "join")
// with one protocol error code.
type ReportRefusal struct {
	Kind  string `json:"kind"`
	Code  int    `json:"code"`
	Count uint64 `json:"count"`
}

// ReportGame counts rooms created for one mode and game ID.
type ReportGame struct {
	Mode  string `json:"mode"`
	Game  string `json:"game"`
	Count uint64 `json:"count"`
}

// ReportRoom is one open room.
type ReportRoom struct {
	Serial      uint64 `json:"serial"`
	Game        string `json:"game"`
	Rev         int    `json:"rev"`
	Mode        string `json:"mode"`
	Public      bool   `json:"public"`
	Players     int    `json:"players"`
	Max         int    `json:"max"`
	OpenSeconds int    `json:"open_seconds"`
}

// Report builds a Report. Everything in it is as of the same moment.
func (c *Core) Report(version string) *Report {
	r := &Report{Version: version, Refusals: []ReportRefusal{}, Games: []ReportGame{}, Rooms: []ReportRoom{}}
	c.mu.Lock()
	now := c.cfg.Now()
	r.Instance = c.instance
	r.UptimeS = int64(now.Sub(c.started) / time.Second)
	r.Counters = ReportCounters{Created: c.stats.Created, Joined: c.stats.Joined, Expired: c.stats.Expired}
	for k, n := range c.refused {
		kind := "join"
		if k.kind == proto.KindCreate {
			kind = "create"
		}
		r.Refusals = append(r.Refusals, ReportRefusal{kind, int(k.code), n})
	}
	for k, n := range c.games {
		r.Games = append(r.Games, ReportGame{modeName(k.mode), k.game, n})
	}
	t := &r.Totals
	for _, rm := range c.rooms {
		n := len(rm.members)
		t.RoomsOpen++
		t.Players += n
		if rm.public {
			t.RoomsPublic++
			t.PlayersPublic += n
		} else {
			t.RoomsPrivate++
			t.PlayersPrivate += n
		}
		r.Rooms = append(r.Rooms, ReportRoom{
			Serial: rm.serial, Game: string(rm.game[:]), Rev: int(rm.rev), Mode: modeName(rm.mode), Public: rm.public,
			Players: n, Max: rm.max, OpenSeconds: int(now.Sub(rm.created) / time.Second)})
	}
	c.mu.Unlock()
	// Sorting is done outside the lock: the UDP side does not wait for it.
	sort.Slice(r.Rooms, func(i, j int) bool { return r.Rooms[i].Serial > r.Rooms[j].Serial }) // serials only grow
	if len(r.Rooms) > maxReportRooms {
		r.Rooms = r.Rooms[:maxReportRooms]
	}
	sort.Slice(r.Refusals, func(i, j int) bool {
		a, b := r.Refusals[i], r.Refusals[j]
		return a.Kind < b.Kind || a.Kind == b.Kind && a.Code < b.Code
	})
	sort.Slice(r.Games, func(i, j int) bool {
		a, b := r.Games[i], r.Games[j]
		return a.Game < b.Game || a.Game == b.Game && a.Mode < b.Mode
	})
	return r
}

// ReadReportSecret reads the Bearer secret from a file only its owner can
// read. A systemd credential (LoadCredential=) may also be group-readable,
// which is how systemd makes it readable to the service's own user.
func ReadReportSecret(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	loose := os.FileMode(0o077)
	if d := os.Getenv("CREDENTIALS_DIRECTORY"); d != "" && filepath.Dir(filepath.Clean(path)) == filepath.Clean(d) {
		loose = 0o037
	}
	if st.Mode().Perm()&loose != 0 {
		return nil, fmt.Errorf("%s is mode %v: must be 0600 (owner only)", path, st.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b = bytes.TrimSpace(b)
	if len(b) < minSecretLen {
		return nil, fmt.Errorf("%s holds %d bytes: the secret must be at least %d", path, len(b), minSecretLen)
	}
	for _, ch := range b {
		if ch < 0x21 || ch > 0x7e {
			return nil, fmt.Errorf("%s: the secret must be printable ASCII with no spaces", path)
		}
	}
	return b, nil
}

// Reporter posts a Report to <url>/v1/meet every few seconds.
type Reporter struct {
	core    *Core
	url     string
	auth    string // "Bearer <secret>": never logged
	version string
	log     *slog.Logger
	client  *http.Client
	every   time.Duration
	down    bool
}

// plainOK reports whether plain http may carry the secret to host: only to
// localhost or a loopback or private IP address. A name could resolve to
// anywhere, so it needs https.
func plainOK(host string) bool {
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate()
}

// NewReporter checks the URL (https, or http to a private address; a host,
// no user name) and the secret.
func NewReporter(core *Core, rawURL string, secret []byte, version string, log *slog.Logger) (*Reporter, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		// The URL itself is left out: it may hold a password.
		return nil, errors.New("report URL must be http://host or https://host, with no user name")
	}
	if u.Scheme == "http" && !plainOK(u.Hostname()) {
		return nil, errors.New("report URL must be https: plain http is only for localhost or a loopback or private IP address")
	}
	if len(secret) < minSecretLen {
		return nil, fmt.Errorf("report secret must be at least %d bytes", minSecretLen)
	}
	return &Reporter{
		core: core, url: u.JoinPath("/v1/meet").String(), auth: "Bearer " + string(secret),
		version: version, log: log, every: reportEvery,
		client: &http.Client{
			Timeout: reportTimeout,
			// The secret goes to the configured host and nowhere else: no
			// proxy from the environment, and no redirect is followed.
			Transport:     &http.Transport{Proxy: nil, IdleConnTimeout: time.Minute},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Run reports until ctx ends. Only a change between working and
// failing is logged.
func (p *Reporter) Run(ctx context.Context) {
	defer p.client.CloseIdleConnections()
	t := time.NewTicker(p.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			err := p.send(ctx)
			switch {
			case ctx.Err() != nil:
				return
			case err != nil && !p.down:
				p.log.Warn("stats report failed", "err", err)
			case err == nil && p.down:
				p.log.Info("stats reports work again")
			}
			p.down = err != nil
		}
	}
}

func (p *Reporter) send(ctx context.Context) error {
	body, err := json.Marshal(p.core.Report(p.version))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", p.auth)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
