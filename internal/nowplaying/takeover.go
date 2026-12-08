package nowplaying

import "time"

// Take over and stop the others (owner, 2026-12-07: "join as leader and
// kick all devices as an option"). A device in the party, or the seat
// holder, takes the seat (as a self hand-over would) and, with
// stopOthers, every other device of the party is STOPPED: for
// stoppedTTL each one reads a tombstone made for it — ended, paused,
// endedByLabel the taker — exactly what a stop-all gives every device,
// so the apps that already stop on `ended` stop with no change of their
// own. The party itself plays on for the taker, and for any device that
// joins it fresh. A stopped device's follow heartbeats in that window
// do not put it back in the party; a follow with `rejoin: true` does.
//
// Stop-aware clients (2026-12-08: "I can't rejoin the party on any other
// device"). The tombstone hid every stopped device's party card, so it
// had no Join to press for two minutes. A client that sends stopAware
// (GET ?stopAware=1, the follow body, the report body) reads the LIVE
// party instead, with stoppedByTakeover {byLabel, atMs} beside it: it
// stops and leaves on that flag itself and keeps the card, so Join is
// right there. Its heartbeats still do not put it back; a refused report
// keeps the tombstone (ended), with the flag added. Clients without it
// read exactly what they read before.

// stoppedTTL is how long a device stopped by a take-over is told the
// party ended for it. Long enough for a sleeping TV or a phone in a
// pocket to wake, poll and stop; short enough that a device which never
// heard is not shut out of the party for long.
const stoppedTTL = 2 * time.Minute

// maxStoppedPerProfile bounds one profile's stopped keys. One take-over
// stops at most MaxFollowersPerProfile entries (two keys each, with a
// TV's token) and the old holder.
const maxStoppedPerProfile = 4 * MaxFollowersPerProfile

// stoppedEntry is one device key (or token id) a take-over stopped.
type stoppedEntry struct {
	at      time.Time
	byLabel string
}

// TakeoverStop is State.StoppedByTakeover: who took the party over and
// stopped the requesting device, and when (server ms).
type TakeoverStop struct {
	ByLabel string `json:"byLabel"`
	AtMs    int64  `json:"atMs"`
}

// flag is the entry as a stop-aware client reads it.
func (e stoppedEntry) flag() *TakeoverStop {
	return &TakeoverStop{ByLabel: e.byLabel, AtMs: e.at.UnixMilli()}
}

// stoppedLocked returns the entry for the first of keys a take-over
// stopped within stoppedTTL, sweeping the profile's lapsed entries.
// Caller holds the write lock.
func (s *Store) stoppedLocked(profileID string, now time.Time, keys ...string) (stoppedEntry, bool) {
	m := s.stopped[profileID]
	if len(m) == 0 {
		return stoppedEntry{}, false
	}
	for k, e := range m {
		if now.Sub(e.at) > stoppedTTL {
			delete(m, k)
		}
	}
	if len(m) == 0 {
		delete(s.stopped, profileID)
		return stoppedEntry{}, false
	}
	for _, k := range keys {
		if k == "" {
			continue
		}
		if e, ok := m[k]; ok {
			return e, true
		}
	}
	return stoppedEntry{}, false
}

// unstopLocked lets keys back into the party (an explicit rejoin, or the
// device taking the seat). Caller holds the write lock.
func (s *Store) unstopLocked(profileID string, keys ...string) {
	m := s.stopped[profileID]
	if m == nil {
		return
	}
	for _, k := range keys {
		delete(m, k)
	}
	if len(m) == 0 {
		delete(s.stopped, profileID)
	}
}

// stoppedViewLocked is the tombstone a stopped device reads: the party's
// state, paused where the party is now, nothing scheduled, ended by the
// taker. Built like the stop-all one (EndBy) but never stored: the party
// goes on for everybody else. Caller holds the write lock.
func (s *Store) stoppedViewLocked(profileID string, st State, e stoppedEntry, nowMs int64) State {
	pos := s.extrapolatedLocked(profileID, st, nowMs)
	st.IsPlaying = false
	st.PositionMs = pos
	st.PositionSec = int(pos / 1000)
	st.StartAtMs, st.StartPositionMs, st.StartItemID = 0, 0, ""
	st.Ended = true
	st.EndedByLabel = e.byLabel
	st.EndedAtMs = e.at.UnixMilli()
	return s.readLocked(profileID, st, nowMs)
}

// StoppedView is the state the device reads when a take-over stopped it
// (any of keys: the key it follows under, its token id) and the window
// still stands on a live party; ok=false otherwise.
func (s *Store) StoppedView(profileID string, keys ...string) (State, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	st, has := s.m[profileID]
	if !has || st.Ended {
		return State{}, false
	}
	e, stopped := s.stoppedLocked(profileID, now, keys...)
	if !stopped {
		return State{}, false
	}
	return s.stoppedViewLocked(profileID, st, e, now.UnixMilli()), true
}

// TakeOver moves the seat to tokenID — a device in the party (any live
// presence of its token, as memberLocked) or the seat holder, never a
// guest's — and, with stopOthers, stops every other device of the
// party: all its followers, viewers and remotes, and the old seat
// holder. The seat move is HandOver's: the anchor and position are kept,
// the revision moves (the taker's first report must be based on it), any
// schedule and the play modes go, and HandedOverFrom / HandedOverByLabel
// name the old holder and the taker. The taker already holding the seat
// with stopOthers only stops the others; without it, nothing changes.
// stopped is how many devices were stopped.
func (s *Store) TakeOver(profileID, tokenID, label string, stopOthers bool) (st State, out Outcome, stopped int) {
	now := time.Now()
	nowMs := now.UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[profileID]
	if !ok || st.Ended {
		return State{}, OutcomeNoSession, 0
	}
	if tokenID == "" {
		return s.readLocked(profileID, st, nowMs), OutcomeNotInParty, 0
	}
	if s.isGuestTokenLocked(profileID, tokenID) {
		return s.readLocked(profileID, st, nowMs), OutcomeNotAllowed, 0
	}
	holder := st.LeaderTokenID == tokenID
	if !holder {
		memberLabel, member := s.memberLocked(profileID, tokenID, now)
		if !member {
			return s.readLocked(profileID, st, nowMs), OutcomeNotInParty, 0
		}
		for key, e := range s.followers[profileID] {
			if (key == tokenID || e.tokenID == tokenID) && e.guestKey != "" {
				// A guest's device never leads the host's party.
				return s.readLocked(profileID, st, nowMs), OutcomeNotAllowed, 0
			}
		}
		if label == "" {
			label = memberLabel
		}
	}
	if label == "" {
		label = st.LeaderLabel
	}
	if holder && !stopOthers {
		return s.readLocked(profileID, st, nowMs), OutcomeOK, 0
	}
	s.unstopLocked(profileID, tokenID)
	oldHolder := st.LeaderTokenID

	if !holder {
		st.HandedOverFrom = oldHolder
		st.HandedOverByLabel = label
		pos := s.extrapolatedLocked(profileID, st, nowMs)
		st.PositionMs = pos
		st.PositionSec = int(pos / 1000)
		st.LeaderTokenID = tokenID
		st.LeaderLabel = label
		st.DeviceLabel = label
		st.LegacyLeader = false
		st.LeaderReportedAtMs = nowMs
		st.SeatVacantSinceMs = 0
		st.HandedOverAtMs = nowMs
		st.StartAtMs, st.StartPositionMs, st.StartItemID = 0, 0, ""
		st.Shuffle, st.Repeat = nil, ""
		// The taker is nobody's follower now. Its own Home card or Remote
		// (a viewer or controller entry of its token) stays.
		for key, e := range s.followers[profileID] {
			if (key == tokenID || e.tokenID == tokenID) && e.role == RoleFollower {
				delete(s.followers[profileID], key)
			}
		}
	}

	if stopOthers {
		s.stoppedLocked(profileID, now) // sweeps the lapsed ones
		if len(s.stopped[profileID]) > maxStoppedPerProfile {
			// Bounded, whatever a token holder does: take-over after
			// take-over with fresh keys forgets the older stops.
			delete(s.stopped, profileID)
		}
		if s.stopped[profileID] == nil {
			s.stopped[profileID] = make(map[string]stoppedEntry)
		}
		mark := stoppedEntry{at: now, byLabel: label}
		// devices: one per device stopped (its token, else its key), so a
		// TV's player, Home card and Remote count once.
		devices := map[string]bool{}
		for key, e := range s.followers[profileID] {
			if key == tokenID || e.tokenID == tokenID {
				continue // the taker's own entries
			}
			s.stopped[profileID][key] = mark
			id := key
			if e.tokenID != "" {
				// An Apple TV follows under a UUID but reads and reports
				// with its token: both are stopped.
				s.stopped[profileID][e.tokenID] = mark
				id = e.tokenID
			}
			devices[id] = true
			delete(s.followers[profileID], key)
		}
		if oldHolder != "" && oldHolder != tokenID {
			s.stopped[profileID][oldHolder] = mark
			devices[oldHolder] = true
			// Its refused queue must never land later.
			s.dropHeldLocked(profileID, oldHolder)
		}
		stopped = len(devices)
	}

	rev := s.nextRevLocked(profileID)
	st.Revision = rev
	if !holder {
		st.LastIntentRevision = rev
	}
	st.UpdatedAtMs = nowMs
	s.m[profileID] = st
	s.lastActivity[profileID] = now
	s.notifyLocked(profileID)
	return s.readLocked(profileID, st, nowMs), OutcomeOK, stopped
}
