package main

// A follower says how its last song change went in its heartbeat, and the
// server writes one log line per change (2026-12-04: "cuts out after each
// song when the phone is locked" could not be settled from a log that
// showed only that a follower was alive).

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"testing"
)

func TestAFollowersSongChangeIsLoggedOncePerChange(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("Host", "Host PC", false, false)
	phone := s.partyDevice(host, "Phone")
	s.hostParty(host)

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	lines := func() []string {
		var out []string
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.Contains(l, "party: follower") {
				out = append(out, l)
			}
		}
		return out
	}
	beat := func(change map[string]any) {
		t.Helper()
		body := map[string]any{}
		if change != nil {
			body["lastChange"] = change
		}
		s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", body, phone.h())
	}

	// An older app: no report, no line.
	beat(nil)
	if n := len(lines()); n != 0 {
		t.Fatalf("a heartbeat without a report logged %d lines", n)
	}

	change := map[string]any{
		"path": "latched", "silentMs": 680, "lateMs": -55, "reopens": 0,
		"net": "cellular", "background": true, "frozenMs": 0, "atMs": 1796400000000,
	}
	beat(change)
	got := lines()
	if len(got) != 1 {
		t.Fatalf("a song change logged %d lines, want 1: %v", len(got), got)
	}
	for _, want := range []string{"song change", "path=latched", "silent=680ms", "late=-55ms",
		"reopens=0", "net=cellular", "background=true", "frozen=0ms", " d:"} {
		if !strings.Contains(got[0], want) {
			t.Fatalf("the line lacks %q: %s", want, got[0])
		}
	}

	// The heartbeat repeats the same change until the next one: no new line.
	beat(change)
	beat(change)
	if n := len(lines()); n != 1 {
		t.Fatalf("a repeated change was logged again: %d lines", n)
	}

	// The same change repeated, but the app was frozen 40 s since: a line.
	frozen := map[string]any{}
	for k, v := range change {
		frozen[k] = v
	}
	frozen["frozenMs"] = 40000
	beat(frozen)
	got = lines()
	if len(got) != 2 || !strings.Contains(got[1], "was frozen") || !strings.Contains(got[1], "frozen=40000ms") {
		t.Fatalf("a freeze was not logged: %v", got)
	}

	// The next change: its own line.
	next := map[string]any{"path": "rejoin", "silentMs": 5200, "reopens": 1, "net": "wifi",
		"background": false, "frozenMs": 0, "atMs": 1796400200000}
	beat(next)
	got = lines()
	if len(got) != 3 || !strings.Contains(got[2], "path=rejoin") || !strings.Contains(got[2], "silent=5200ms") {
		t.Fatalf("the next change was not logged: %v", got)
	}

	// No song change yet, only a freeze: a line without a path.
	beat(map[string]any{"frozenMs": 12000, "net": "cellular", "background": true})
	got = lines()
	if len(got) != 4 || !strings.Contains(got[3], "was frozen") || strings.Contains(got[3], "path=") {
		t.Fatalf("a bare freeze was not logged as one: %v", got)
	}
}

func TestAFollowersReportCannotPutFreeTextInTheLog(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("Host", "Host PC", false, false)
	phone := s.partyDevice(host, "Phone")
	s.hostParty(host)

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{
		"lastChange": map[string]any{
			"path": "latched\nparty: follower forged line", "net": "<script>", "silentMs": 99999999,
			"lateMs": -99999999, "reopens": 500, "frozenMs": 99999999999, "atMs": 1796400000000,
		},
	}, phone.h())
	out := buf.String()
	if strings.Contains(out, "forged") || strings.Contains(out, "script") {
		t.Fatalf("free text reached the log: %s", out)
	}
	// An unknown path is no song change; the (clamped) freeze still gets its line.
	if !strings.Contains(out, "was frozen") || !strings.Contains(out, "frozen=3600000ms") ||
		!strings.Contains(out, "silent=600000ms") || !strings.Contains(out, "late=-600000ms") ||
		!strings.Contains(out, "reopens=9") {
		t.Fatalf("the numbers were not clamped into the line: %s", out)
	}
}
