package main

// POST /nowplaying/takeover (owner, 2026-12-07: "join as leader and kick
// all devices"): over the real routes, with real tokens.

import (
	"net/http"
	"testing"
)

func TestPartyTakeOverStopsTheOthersOverHTTP(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("A host", "Host phone", true, false)
	tv := s.partyDevice(host, "Host TV")
	tablet := s.partyDevice(host, "Host tablet")
	other := s.partyDevice(host, "Spare phone")
	guest := s.partyPerson("A guest", "Guest phone", true, false)

	// Advertised.
	found := false
	for _, c := range s.expectStatus(http.StatusOK, "GET", "/health", nil, nil).body["capabilities"].([]any) {
		found = found || c == "nowplaying.takeover"
	}
	if !found {
		t.Fatal("/health does not list nowplaying.takeover")
	}

	if r := s.do("POST", "/api/v1/nowplaying/takeover", map[string]any{"stopOthers": true}, tablet.h()); r.status != http.StatusNotFound || r.str("code") != "no-session" {
		t.Fatalf("with no party: %d %v", r.status, r)
	}
	s.hostParty(host)
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid"}, tv.h())
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower"}, tablet.h())

	// A device of the profile that is not in the party: refused.
	if r := s.do("POST", "/api/v1/nowplaying/takeover", map[string]any{"stopOthers": true}, other.h()); r.status != http.StatusConflict || r.str("code") != "not-in-party" {
		t.Fatalf("a device in no party: %d %v", r.status, r)
	}
	// A guest: refused before the handler.
	made := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{guest.id}}, host.h())
	partyID := made.str("partyId")
	inviteID := listOf(made, "invites")[0].(map[string]any)["id"].(string)
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites/"+inviteID+"/join", nil, guest.h())
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower"}, guest.in(partyID))
	if r := s.do("POST", "/api/v1/nowplaying/takeover", map[string]any{"stopOthers": true}, guest.in(partyID)); r.status != http.StatusForbidden || r.str("code") != "guest-not-allowed" {
		t.Fatalf("a guest's take-over: %d %v", r.status, r)
	}

	took := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/takeover", map[string]any{"stopOthers": true}, tablet.h())
	st := took.body["state"].(map[string]any)
	if st["leaderLabel"] != "Host tablet" || st["ended"] == true || st["isPlaying"] != true || st["yourDeviceKey"] != st["leaderTokenId"] {
		t.Fatalf("the taker's answer: %v", took)
	}
	if n, _ := took.body["stopped"].(float64); n != 3 { // the TV, the guest's phone, the old leader
		t.Fatalf("stopped %v devices, want 3: %v", took.body["stopped"], took)
	}

	// The TV, the old leader and the guest read ended, by the tablet.
	for name, hdr := range map[string]map[string]string{"tv": tv.h(), "host": host.h(), "guest": guest.in(partyID)} {
		r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, hdr)
		if r.body["ended"] != true || r.body["isPlaying"] == true || r.str("endedByLabel") != "Host tablet" {
			t.Fatalf("%s reads %v", name, r)
		}
	}
	// The taker and a fresh device read it live.
	for name, hdr := range map[string]map[string]string{"tablet": tablet.h(), "other": other.h()} {
		r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, hdr)
		if r.body["ended"] == true || r.body["isPlaying"] != true {
			t.Fatalf("%s reads %v", name, r)
		}
	}
	// The old leader's report is refused with its tombstone.
	rep := s.do("PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true, "basedOnRevision": st["revision"],
	}, host.h())
	if rep.status != http.StatusConflict || rep.str("code") != "seat-held" || rep.body["state"].(map[string]any)["ended"] != true {
		t.Fatalf("the old leader's report: %d %v", rep.status, rep)
	}
	// The TV's heartbeat: not back in the party, told it is stopped.
	hb := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid"}, tv.h())
	if hb.body["stopped"] != true || hb.body["state"].(map[string]any)["ended"] != true {
		t.Fatalf("the TV's heartbeat: %v", hb)
	}
	// The taker leads from the new revision.
	s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true, "basedOnRevision": st["revision"],
	}, tablet.h())
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, tablet.h()); r.body["followerCount"].(float64) != 0 {
		t.Fatalf("stopped devices are still listed: %v", r)
	}
	// The TV rejoins on purpose: back in, live.
	rj := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid", "rejoin": true}, tv.h())
	if rj.body["stopped"] == true {
		t.Fatalf("the rejoin: %v", rj)
	}
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, tv.h()); r.body["ended"] == true || r.body["followerCount"].(float64) != 1 {
		t.Fatalf("after the rejoin the TV reads %v", r)
	}
}
