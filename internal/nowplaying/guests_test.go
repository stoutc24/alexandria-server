package nowplaying

import (
	"testing"
	"time"
)

func guestParty(t *testing.T) *Store {
	t.Helper()
	s := NewStore()
	zero := int64(0)
	if _, out := s.Report("host", State{Source: "plex", ItemID: "plex:1", Title: "x", IsPlaying: true},
		ReportOpts{DeviceID: "tok-host", BasedOnRevision: &zero}); out != OutcomeOK {
		t.Fatalf("report: %v", out)
	}
	return s
}

func TestAnExpiredInviteIsRefused(t *testing.T) {
	s := guestParty(t)
	_, invites, token, out := s.CreateInvites("host", "A host", []InvitePerson{{ProfileID: "guest", Name: "A guest"}}, true)
	if out != GuestOK || len(invites) != 2 || token == "" {
		t.Fatalf("create: %v %v", out, invites)
	}
	s.mu.Lock()
	for _, inv := range s.guests["host"].invites {
		inv.expires = time.Now().Add(-time.Second)
	}
	s.mu.Unlock()
	if got := s.InvitesFor("guest"); len(got) != 0 {
		t.Fatalf("an expired invite is listed: %v", got)
	}
	var personInvite string
	for _, inv := range invites {
		if !inv.Link {
			personInvite = inv.ID
		}
	}
	if _, _, out := s.AcceptInvite("guest", "A guest", personInvite); out != GuestNoInvite {
		t.Fatalf("an expired invite accepted: %v", out)
	}
	if _, _, out := s.JoinByToken("someone", "Someone", token); out != GuestNoInvite {
		t.Fatalf("an expired link opened: %v", out)
	}
}

func TestAWithdrawnInviteIsRefused(t *testing.T) {
	s := guestParty(t)
	_, invites, _, _ := s.CreateInvites("host", "A host", []InvitePerson{{ProfileID: "guest", Name: "A guest"}}, false)
	if !s.WithdrawInvite("host", invites[0].ID) {
		t.Fatal("withdraw found nothing")
	}
	if _, _, out := s.AcceptInvite("guest", "A guest", invites[0].ID); out != GuestNoInvite {
		t.Fatalf("a withdrawn invite accepted: %v", out)
	}
	// Another host cannot withdraw it either way.
	_, again, _, _ := s.CreateInvites("host", "A host", []InvitePerson{{ProfileID: "guest", Name: "A guest"}}, false)
	if s.WithdrawInvite("someone-else", again[0].ID) {
		t.Fatal("another profile withdrew the host's invite")
	}
}

func TestAGuestOfAStaleOrEndedPartyIsOut(t *testing.T) {
	s := guestParty(t)
	partyID, invites, _, _ := s.CreateInvites("host", "A host", []InvitePerson{{ProfileID: "guest", Name: "A guest"}}, false)
	if _, _, out := s.AcceptInvite("guest", "A guest", invites[0].ID); out != GuestOK {
		t.Fatalf("accept: %v", out)
	}
	if _, ok := s.GuestAccess(partyID, "guest", "tok-guest"); !ok {
		t.Fatal("a guest refused")
	}
	if _, ok := s.GuestAccess(partyID, "someone", "tok-x"); ok {
		t.Fatal("a non-member let in")
	}
	// The party goes stale (the host's device died): the guest is out.
	s.mu.Lock()
	st := s.m["host"]
	st.UpdatedAtMs = time.Now().Add(-2 * staleAfter).UnixMilli()
	s.m["host"] = st
	s.lastActivity["host"] = time.Now().Add(-2 * staleAfter)
	s.mu.Unlock()
	if _, ok := s.GuestAccess(partyID, "guest", "tok-guest"); ok {
		t.Fatal("a guest of a stale party let in")
	}
	if len(s.guests) != 0 || len(s.partyHosts) != 0 {
		t.Fatalf("a stale party kept its guests: %v %v", s.guests, s.partyHosts)
	}
}

func TestInvitesAndGuestsAreBounded(t *testing.T) {
	s := guestParty(t)
	people := make([]InvitePerson, 0, MaxOpenInvites+1)
	for i := 0; i <= MaxOpenInvites; i++ {
		people = append(people, InvitePerson{ProfileID: "p" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Name: "x"})
	}
	if _, _, _, out := s.CreateInvites("host", "A host", people, false); out != GuestFull {
		t.Fatalf("%d invites at once: %v", len(people), out)
	}
}

func TestGuestLabel(t *testing.T) {
	for _, c := range [][3]string{
		{"Sam", "iPhone", "Sam · iPhone"},
		{"Sam", "Sam's iPhone", "Sam's iPhone"},
		{"", "iPhone", "iPhone"},
		{"Sam", "", "Sam"},
	} {
		if got := GuestLabel(c[0], c[1]); got != c[2] {
			t.Errorf("GuestLabel(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}
