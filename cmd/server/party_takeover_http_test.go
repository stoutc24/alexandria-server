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

// Stop-aware clients (2026-12-08: "I can't rejoin the party on any other
// device"): a stopped device that sends stopAware reads the LIVE party
// with stoppedByTakeover, so its card (and Join) stays; one that does not
// still reads the tombstone.
func TestPartyTakeOverStopAwareReadsTheLivePartyOverHTTP(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("A host", "Host phone", true, false)
	tv := s.partyDevice(host, "Host TV")
	tablet := s.partyDevice(host, "Host tablet")

	found := false
	for _, c := range s.expectStatus(http.StatusOK, "GET", "/health", nil, nil).body["capabilities"].([]any) {
		found = found || c == "nowplaying.takeover-stop-aware"
	}
	if !found {
		t.Fatal("/health does not list nowplaying.takeover-stop-aware")
	}

	s.hostParty(host)
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid"}, tv.h())
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower"}, tablet.h())
	took := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/takeover", map[string]any{"stopOthers": true}, tablet.h())
	rev := took.body["state"].(map[string]any)["revision"]

	flagOf := func(name string, st map[string]any) map[string]any {
		t.Helper()
		f, _ := st["stoppedByTakeover"].(map[string]any)
		if f == nil || f["byLabel"] != "Host tablet" || f["atMs"].(float64) <= 0 {
			t.Fatalf("%s: no stoppedByTakeover in %v", name, st)
		}
		return f
	}
	// Stop-aware GET (plain and long-poll): live, flagged.
	for name, path := range map[string]string{"get": "/api/v1/nowplaying/?stopAware=1", "long-poll": "/api/v1/nowplaying/?stopAware=1&waitFor=0"} {
		for who, hdr := range map[string]map[string]string{"tv": tv.h(), "old leader": host.h()} {
			r := s.expectStatus(http.StatusOK, "GET", path, nil, hdr)
			if r.body["ended"] == true || r.body["isPlaying"] != true || r.str("leaderLabel") != "Host tablet" {
				t.Fatalf("%s %s reads %v", who, name, r)
			}
			flagOf(who+" "+name, r.body)
		}
	}
	// Without stopAware: the tombstone, exactly as before, no flag.
	old := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, tv.h())
	if old.body["ended"] != true || old.body["stoppedByTakeover"] != nil {
		t.Fatalf("an old client reads %v", old)
	}
	// The taker never sees the flag.
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/?stopAware=1", nil, tablet.h()); r.body["stoppedByTakeover"] != nil {
		t.Fatalf("the taker reads %v", r)
	}
	// A stop-aware heartbeat (body field, and query): stopped, live, flagged, not re-added.
	hb := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid", "stopAware": true}, tv.h())
	hst := hb.body["state"].(map[string]any)
	if hb.body["stopped"] != true || hst["ended"] == true || hst["isPlaying"] != true {
		t.Fatalf("a stop-aware heartbeat: %v", hb)
	}
	flagOf("heartbeat", hst)
	hq := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow?stopAware=1", map[string]any{"role": "viewer"}, host.h())
	if hq.body["stopped"] != true {
		t.Fatalf("a stop-aware viewer heartbeat: %v", hq)
	}
	flagOf("viewer heartbeat", hq.body["state"].(map[string]any))
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, tablet.h()); r.body["followerCount"].(float64) != 0 {
		t.Fatalf("a stop-aware heartbeat put a device back: %v", r)
	}
	// The old leader's stop-aware report: still refused with the tombstone,
	// now flagged; without stopAware no flag.
	body := map[string]any{"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true, "basedOnRevision": rev, "stopAware": true}
	rep := s.do("PUT", "/api/v1/nowplaying/", body, host.h())
	rst := rep.body["state"].(map[string]any)
	if rep.status != http.StatusConflict || rep.str("code") != "seat-held" || rst["ended"] != true {
		t.Fatalf("the old leader's stop-aware report: %d %v", rep.status, rep)
	}
	flagOf("report", rst)
	delete(body, "stopAware")
	if rep := s.do("PUT", "/api/v1/nowplaying/", body, host.h()); rep.body["state"].(map[string]any)["stoppedByTakeover"] != nil {
		t.Fatalf("an old leader's report carries the flag: %v", rep)
	}
	// A report cannot plant the flag on the party.
	s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true, "basedOnRevision": rev,
		"stoppedByTakeover": map[string]any{"byLabel": "x", "atMs": 1},
	}, tablet.h())
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/?stopAware=1", nil, tablet.h()); r.body["stoppedByTakeover"] != nil {
		t.Fatalf("a report planted the flag: %v", r)
	}
	// Join with rejoin: back in, no flag.
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid", "rejoin": true, "stopAware": true}, tv.h())
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/?stopAware=1", nil, tv.h()); r.body["stoppedByTakeover"] != nil || r.body["followerCount"].(float64) != 1 {
		t.Fatalf("after the rejoin the TV reads %v", r)
	}
}
