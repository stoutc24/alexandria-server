package nowplaying

// A follower's own account of its last song change (2026-12-04).
//
// "The music cuts out after each song when the phone is locked" could not
// be settled from this server's log: a follower shows only a heartbeat, and
// what it did between two songs (took the announced start, held for the
// leader, re-joined, opened the song again, was frozen by its system for a
// while) left no trace anywhere. A follower that knows how now says it in
// its heartbeat (POST /nowplaying/follow, "lastChange"), and the server
// writes one log line per change. Nothing is stored and nothing is acted
// on: timings and a path name only, never a title, an id or an address.

import (
	"fmt"
	"strings"
)

// FollowerChange is what a follower reports. Every field is optional; a
// device that has not changed song since it joined sends only the last
// three.
type FollowerChange struct {
	// Path: how the new song was reached.
	Path string `json:"path"`
	// SilentMs: from the device's previous song ending to the new song's
	// sound really rolling.
	SilentMs *int64 `json:"silentMs"`
	// LateMs: the new song's first sound against the party's instant for
	// it; positive = late.
	LateMs *int64 `json:"lateMs"`
	// Reopens: how many times the song had to be opened again.
	Reopens *int64 `json:"reopens"`
	// AtMs: the device's wall clock when the new song's sound rolled. It
	// names the change: a repeat of the same one is not logged twice.
	AtMs *int64 `json:"atMs"`
	// Net: "wifi", "cellular" or "other".
	Net string `json:"net"`
	// Background: the app was not in front.
	Background *bool `json:"background"`
	// FrozenMs: the longest stretch since the device's previous heartbeat
	// in which its app did not run at all (suspended by its system).
	FrozenMs *int64 `json:"frozenMs"`
}

var followerChangePaths = map[string]bool{
	"latched": true, "held-latched": true, "timed": true, "own-advance": true,
	"rejoin": true, "restart": true, "reopen": true,
}

var followerChangeNets = map[string]bool{"wifi": true, "cellular": true, "other": true}

// FrozenWorthALine is the freeze that is logged even when no song changed.
const FrozenWorthALine = 3000

func clampPtr(v *int64, lo, hi int64) *int64 {
	if v == nil {
		return nil
	}
	x := *v
	if x < lo {
		x = lo
	}
	if x > hi {
		x = hi
	}
	return &x
}

// Clean keeps only what the contract allows: a known path and net (anything
// else becomes empty), numbers inside their ranges. The result is safe to
// write to a log: no free text survives.
func (f FollowerChange) Clean() FollowerChange {
	out := FollowerChange{Background: f.Background}
	if followerChangePaths[f.Path] {
		out.Path = f.Path
	}
	if followerChangeNets[f.Net] {
		out.Net = f.Net
	}
	out.SilentMs = clampPtr(f.SilentMs, 0, 600_000)
	out.LateMs = clampPtr(f.LateMs, -600_000, 600_000)
	out.Reopens = clampPtr(f.Reopens, 0, 9)
	out.FrozenMs = clampPtr(f.FrozenMs, 0, 3_600_000)
	if f.AtMs != nil && *f.AtMs > 0 {
		at := *f.AtMs
		out.AtMs = &at
	}
	return out
}

// IsChange reports whether the (cleaned) report describes a song change,
// as opposed to a bare "how long was I frozen".
func (f FollowerChange) IsChange() bool { return f.Path != "" && f.AtMs != nil }

// Frozen reports a freeze long enough to log on its own.
func (f FollowerChange) Frozen() bool {
	return f.FrozenMs != nil && *f.FrozenMs >= FrozenWorthALine
}

// LogFields is the (cleaned) report as "key=value" words for one log line.
func (f FollowerChange) LogFields() string {
	var b strings.Builder
	word := func(format string, a ...any) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, format, a...)
	}
	if f.Path != "" {
		word("path=%s", f.Path)
	}
	if f.SilentMs != nil {
		word("silent=%dms", *f.SilentMs)
	}
	if f.LateMs != nil {
		word("late=%dms", *f.LateMs)
	}
	if f.Reopens != nil {
		word("reopens=%d", *f.Reopens)
	}
	if f.Net != "" {
		word("net=%s", f.Net)
	}
	if f.Background != nil {
		word("background=%t", *f.Background)
	}
	if f.FrozenMs != nil {
		word("frozen=%dms", *f.FrozenMs)
	}
	return b.String()
}
