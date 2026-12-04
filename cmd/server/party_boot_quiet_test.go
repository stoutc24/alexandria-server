package main

// Right after the server starts, a device that is not playing cannot start
// a party (nowplaying.BootQuiet): a restart forgets a live party, and an
// idle app's paused check-back must not become it before the leader
// reports again (2026-12-04).

import (
	"net/http"
	"testing"

	"github.com/stoutsolutions/alexandria-server/internal/config"
	"github.com/stoutsolutions/alexandria-server/internal/nowplaying"
)

func TestTheServerArmsTheBootQuiet(t *testing.T) {
	if config.DefaultPartyBootQuiet != nowplaying.BootQuiet {
		t.Fatalf("the config's boot quiet is %v, want %v", config.DefaultPartyBootQuiet, nowplaying.BootQuiet)
	}

	s := newTestServer(t, func(c *config.Config) { c.PartyBootQuiet = nowplaying.BootQuiet })
	idle := s.partyPerson("Host", "Idle Mac", false, false)
	leader := s.partyDevice(idle, "Host PC")

	// The idle app's paused check-back: answered 200 "ignored", nothing stored.
	r := s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:9", "title": "Old song", "isPlaying": false,
		"positionMs": 1000, "basedOnRevision": 0, "claimSeat": true,
	}, idle.h())
	if r.body["ignored"] != true {
		t.Fatalf("a paused report right after start was not ignored: %s", r.raw)
	}
	s.expectStatus(http.StatusNoContent, "GET", "/api/v1/nowplaying/", nil, leader.h())

	// The leader, playing, starts the party.
	r = s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Party song", "isPlaying": true,
		"positionMs": 0, "basedOnRevision": 0,
	}, leader.h())
	if r.body["ignored"] == true {
		t.Fatalf("the playing leader was ignored: %s", r.raw)
	}
	g := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, idle.h())
	if g.body["itemId"] != "plex:1" {
		t.Fatalf("the party is not the leader's: %s", g.raw)
	}
}
