// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RiftWii/riftwii-meet/meet"
)

func TestReportFlags(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secret := strings.Repeat("s", 32)
	good := write("good", "  "+secret+"\n", 0o600)
	core := meet.New(meet.Config{})
	log := slog.Default()
	t.Setenv("CREDENTIALS_DIRECTORY", "")

	if r, err := newReporter(core, "", "", log); r != nil || err != nil {
		t.Fatal("off by default", r, err)
	}
	for _, f := range []string{good, write("ro", secret, 0o400)} {
		if r, err := newReporter(core, "http://127.0.0.1:1", f, log); r == nil || err != nil {
			t.Fatal(err)
		}
	}
	bad := map[string][2]string{
		"url only":       {"http://127.0.0.1:1", ""},
		"secret only":    {"", good},
		"world readable": {"http://127.0.0.1:1", write("loose", secret, 0o644)},
		"group readable": {"http://127.0.0.1:1", write("group", secret, 0o440)},
		"short":          {"http://127.0.0.1:1", write("short", strings.Repeat("s", 31)+"\n\n", 0o600)},
		"two lines":      {"http://127.0.0.1:1", write("lines", secret+"\n"+secret, 0o600)},
		"missing file":   {"http://127.0.0.1:1", filepath.Join(dir, "none")},
		"other scheme":   {"ftp://127.0.0.1", good},
		"no scheme":      {"127.0.0.1:1", good},
		"no host":        {"http://:80", good},
		"http, public":   {"http://203.0.113.7:8098", good},
		"http, a name":   {"http://collector.example", good},
		"user name":      {"http://user:pw@127.0.0.1", good},
	}
	for name, a := range bad {
		r, err := newReporter(core, a[0], a[1], log)
		if r != nil || err == nil {
			t.Errorf("%s: started", name)
		} else if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "pw@") {
			t.Errorf("%s: secret in the error: %v", name, err)
		}
	}

	// Plain http is fine on the machine itself or a private network.
	for _, u := range []string{"http://localhost:1", "http://[::1]:1", "http://10.1.2.3:1", "http://172.18.0.1:1", "http://192.168.1.2:1"} {
		if _, err := newReporter(core, u, good, log); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}

	// A systemd credential may be group-readable, but only in that directory.
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	if _, err := newReporter(core, "https://collector.example", filepath.Join(dir, "group"), log); err != nil {
		t.Error("systemd credential refused:", err)
	}
	if _, err := newReporter(core, "https://collector.example", filepath.Join(dir, "loose"), log); err == nil {
		t.Error("world-readable credential accepted")
	}
}
