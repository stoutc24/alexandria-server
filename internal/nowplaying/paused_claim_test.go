package nowplaying

// A device that is not playing never starts a party over other people's
// heads (2026-12-04). After a server restart an idle app's paused
// check-back arrived before the leader's next report and became the
// party: followers were steered to a paused foreign item and stopped.

import (
	"testing"
	"time"
)

func TestAPausedReportCannotStartAPartyRightAfterBoot(t *testing.T) {
	s := NewStore().QuietAfterBoot(BootQuiet)
	idle := ReportOpts{DeviceID: "tok-mac", DeviceLabel: "Mac", BasedOnRevision: rev(0), ClaimSeat: true}

	// The idle app's paused check-back comes first: swallowed, nothing stored.
	got, out := s.Report("p1", State{ItemID: "old-song", IsPlaying: false}, idle)
	if out != OutcomeIgnored {
		t.Fatalf("a paused report right after boot was %v, want ignored", out)
	}
	if got.ItemID != "" || got.LeaderTokenID != "" {
		t.Fatalf("the ignored answer carries a session: %+v", got)
	}
	if _, ok := s.Get("p1"); ok {
		t.Fatal("a paused report right after boot created a session")
	}

	// The real leader, playing, starts the party at once.
	pc := ReportOpts{DeviceID: "tok-pc", DeviceLabel: "PC", BasedOnRevision: rev(0)}
	st, out := s.Report("p1", State{ItemID: "party-song", IsPlaying: true}, pc)
	if out != OutcomeOK || st.LeaderTokenID != "tok-pc" || st.ItemID != "party-song" {
		t.Fatalf("the playing leader did not start the party: %v %+v", out, st)
	}
	// The idle app is now refused the ordinary way.
	idle.BasedOnRevision = rev(st.Revision)
	if _, out := s.Report("p1", State{ItemID: "old-song", IsPlaying: false}, idle); out != OutcomeSeatHeld {
		t.Fatalf("the idle app against a live seat was %v, want seat-held", out)
	}
}

func TestAPlayingReportAndATakeOverStartAPartyRightAfterBoot(t *testing.T) {
	s := NewStore().QuietAfterBoot(BootQuiet)
	if _, out := s.Report("p1", State{ItemID: "t1", IsPlaying: true},
		ReportOpts{DeviceID: "tok-a", BasedOnRevision: rev(0)}); out != OutcomeOK {
		t.Fatalf("a playing report right after boot was %v", out)
	}
	if _, out := s.Report("p2", State{ItemID: "t2", IsPlaying: false},
		ReportOpts{DeviceID: "tok-b", BasedOnRevision: rev(0), TakeOver: true}); out != OutcomeOK {
		t.Fatalf("an explicit take-over right after boot was %v", out)
	}
}

func TestAPausedReportStartsASessionOnceTheBootQuietIsOver(t *testing.T) {
	s := NewStore().QuietAfterBoot(BootQuiet)
	s.mu.Lock()
	s.quietUntilMs = time.Now().Add(-time.Second).UnixMilli()
	s.mu.Unlock()
	st, out := s.Report("p1", State{ItemID: "book", IsPlaying: false},
		ReportOpts{DeviceID: "tok-phone", BasedOnRevision: rev(0)})
	if out != OutcomeOK || st.LeaderTokenID != "tok-phone" {
		t.Fatalf("a paused report after the quiet was %v %+v", out, st)
	}
	// And a store that never armed it (every other test) takes one at once.
	if _, out := NewStore().Report("p1", State{ItemID: "book", IsPlaying: false},
		ReportOpts{DeviceID: "tok-phone", BasedOnRevision: rev(0)}); out != OutcomeOK {
		t.Fatalf("an unarmed store ignored a paused report: %v", out)
	}
}

// dormant makes p1's seat holder silent for longer than leaderLostAfter.
func dormant(s *Store) {
	s.mu.Lock()
	cur := s.m["p1"]
	cur.LeaderReportedAtMs = time.Now().Add(-45 * time.Second).UnixMilli()
	s.m["p1"] = cur
	s.mu.Unlock()
}

func TestAPausedReportDoesNotTakeADormantSeatFromUnderFollowers(t *testing.T) {
	s := NewStore()
	pc := ReportOpts{DeviceID: "tok-pc", DeviceLabel: "PC", BasedOnRevision: rev(0)}
	st, _ := s.Report("p1", State{ItemID: "party-song", IsPlaying: true}, pc)
	s.Following("p1", "tok-tv")
	dormant(s)

	idle := ReportOpts{DeviceID: "tok-mac", DeviceLabel: "Mac", BasedOnRevision: rev(st.Revision), ClaimSeat: true}
	got, out := s.Report("p1", State{ItemID: "old-song", IsPlaying: false}, idle)
	if out != OutcomeIgnored {
		t.Fatalf("a paused report over followers was %v, want ignored", out)
	}
	if got.ItemID != "party-song" {
		t.Fatalf("the ignored answer does not carry the party: %+v", got)
	}
	if read, _ := s.Get("p1"); read.ItemID != "party-song" {
		t.Fatalf("the party was replaced: %+v", read)
	}

	// The seat's own holder coming back paused is still the leader.
	pc.BasedOnRevision = rev(got.Revision)
	back, out := s.Report("p1", State{ItemID: "party-song", IsPlaying: false}, pc)
	if out != OutcomeOK || back.LeaderTokenID != "tok-pc" {
		t.Fatalf("the holder's own paused report was %v %+v", out, back)
	}
	// A device that PLAYS takes a dormant seat, followers or not, as before.
	dormant(s)
	tv := ReportOpts{DeviceID: "tok-tv2", DeviceLabel: "TV 2", BasedOnRevision: rev(back.Revision), ClaimSeat: true}
	if got, out := s.Report("p1", State{ItemID: "party-song", IsPlaying: true}, tv); out != OutcomeOK || got.LeaderTokenID != "tok-tv2" {
		t.Fatalf("a playing claim on a dormant seat was %v %+v", out, got)
	}
}

func TestAPausedReportStillTakesADormantSeatNobodyFollows(t *testing.T) {
	s := NewStore()
	st, _ := s.Report("p1", State{ItemID: "t1", IsPlaying: true},
		ReportOpts{DeviceID: "tok-pc", BasedOnRevision: rev(0)})
	dormant(s)
	got, out := s.Report("p1", State{ItemID: "book", IsPlaying: false},
		ReportOpts{DeviceID: "tok-phone", BasedOnRevision: rev(st.Revision)})
	if out != OutcomeOK || got.LeaderTokenID != "tok-phone" {
		t.Fatalf("a paused report on a dormant seat with no followers was %v %+v", out, got)
	}
}
