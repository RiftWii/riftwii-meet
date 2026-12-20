// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"log/slog"
	"strings"
	"sync"
)

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func newTestLogger(w *lockedBuf, debug bool) *slog.Logger {
	lv := slog.LevelInfo
	if debug {
		lv = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lv}))
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
