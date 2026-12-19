// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

// NewHTTPHandler serves the public room list (docs/PROTOCOL.md, "Room
// list"): GET /v1/rooms and GET /v1/stats, read-only JSON built from the
// cached Snapshot. origin, if not empty, is sent as
// Access-Control-Allow-Origin.
func NewHTTPHandler(core *Core, origin string) http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, r *http.Request, v any) {
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Cache-Control", "public, max-age=10")
		h.Set("X-Content-Type-Options", "nosniff")
		if origin != "" {
			h.Set("Access-Control-Allow-Origin", origin)
		}
		body, err := json.Marshal(v)
		if err != nil {
			http.Error(w, "error", http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodHead {
			return
		}
		w.Write(append(body, '\n'))
	}
	get := func(f func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			f(w, r)
		}
	}
	mux.HandleFunc("/v1/rooms", get(func(w http.ResponseWriter, r *http.Request) {
		rooms := core.Snapshot().Rooms
		if g := r.URL.Query().Get("game"); g != "" {
			var id proto.GameID
			if len(g) != proto.GameIDLen {
				http.Error(w, "game must be a 6-character game ID", http.StatusBadRequest)
				return
			}
			copy(id[:], g)
			if !proto.ValidGameID(id) {
				http.Error(w, "game must be a 6-character game ID", http.StatusBadRequest)
				return
			}
			sel := make([]RoomInfo, 0, len(rooms))
			for _, ri := range rooms {
				if ri.Game == g {
					sel = append(sel, ri)
				}
			}
			rooms = sel
		}
		write(w, r, map[string]any{"rooms": rooms})
	}))
	mux.HandleFunc("/v1/stats", get(func(w http.ResponseWriter, r *http.Request) {
		write(w, r, core.Snapshot().Totals)
	}))
	return mux
}

// NewHTTPServer wraps the handler with timeouts and small limits.
func NewHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    4 << 10,
	}
}

// ServeHTTP serves on ln until ctx ends.
func ServeHTTP(ctx context.Context, ln net.Listener, srv *http.Server) error {
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}
