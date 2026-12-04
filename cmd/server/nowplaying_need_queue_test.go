package main

// A restart drops a party's stored queue (the now-playing store is memory
// only) while the leader, which sends its queue only when it changes, keeps
// reporting: joiners then got 204 from the queue route, loaded one song and
// re-joined at every song change (2026-12-04). The answer to a report now
// asks the leader for the queue this server does not hold.

import (
	"net/http"
	"testing"
)

func TestReportAsksTheLeaderForAQueueThisServerDoesNotHold(t *testing.T) {
	s := newTestServer(t)
	leader := s.partyPerson("Host", "Host PC", false, false)
	queue := []map[string]any{
		{"source": "plex", "itemId": "plex:1", "title": "Song one"},
		{"source": "plex", "itemId": "plex:2", "title": "Song two"},
	}
	report := func(extra map[string]any) response {
		t.Helper()
		body := map[string]any{
			"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true,
			"positionMs": 1000, "queueIndex": 0, "queueLen": 2, "queueOffset": 0,
		}
		for k, v := range extra {
			body[k] = v
		}
		return s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", body, leader.h())
	}
	stateOf := func(r response) map[string]any {
		t.Helper()
		st, ok := r.body["state"].(map[string]any)
		if !ok {
			t.Fatalf("the answer carries no state: %s", r.raw)
		}
		return st
	}

	// What a leader sends right after a restart: a heartbeat that says a
	// queue exists and carries none. To this server it is a new session.
	r := report(nil)
	if r.body["needQueue"] != true || stateOf(r)["needQueue"] != true {
		t.Fatalf("a report without the queue this server lacks was not asked for it: %s", r.raw)
	}
	s.expectStatus(http.StatusNoContent, "GET", "/api/v1/nowplaying/queue", nil, leader.h())
	// It is asked every time until the queue comes.
	r = report(map[string]any{"basedOnRevision": stateOf(r)["revision"]})
	if r.body["needQueue"] != true {
		t.Fatalf("the second report was not asked: %s", r.raw)
	}

	// The leader answers with its queue: stored, and the asking stops.
	r = report(map[string]any{"basedOnRevision": stateOf(r)["revision"], "queue": queue})
	if _, asked := r.body["needQueue"]; asked {
		t.Fatalf("asked for a queue in the answer to the report that carried it: %s", r.raw)
	}
	if _, asked := stateOf(r)["needQueue"]; asked {
		t.Fatalf("the state still asks: %s", r.raw)
	}
	q := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/queue", nil, leader.h())
	if n := len(listOf(q, "items")); n != 2 {
		t.Fatalf("stored %d queue items, want 2", n)
	}
	r = report(map[string]any{"basedOnRevision": stateOf(r)["revision"]})
	if _, asked := r.body["needQueue"]; asked {
		t.Fatalf("a heartbeat was asked for a queue this server holds: %s", r.raw)
	}

	// A device that reads the state (a follower, a card) never sees the hint.
	g := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, leader.h())
	if _, there := g.body["needQueue"]; there {
		t.Fatalf("a read carries needQueue: %s", g.raw)
	}
}

func TestNeedQueueIsNeverTakenFromAReportNorAskedOfAQueuelessItem(t *testing.T) {
	s := newTestServer(t)
	reader := s.partyPerson("Reader", "Phone", false, false)

	// A book: no queueLen, nothing to ask for.
	r := s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "abs", "itemId": "abs:book-1", "title": "A book", "isPlaying": true,
		"positionMs": 5000,
	}, reader.h())
	if _, asked := r.body["needQueue"]; asked {
		t.Fatalf("a queueless item was asked for a queue: %s", r.raw)
	}

	// A report that carries the field itself does not plant it.
	planter := s.partyPerson("Planter", "Phone", false, false)
	s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true,
		"positionMs": 1000, "queueIndex": 0, "queueLen": 1, "needQueue": true,
		"queue": []map[string]any{{"source": "plex", "itemId": "plex:1", "title": "Song one"}},
	}, planter.h())
	g := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, planter.h())
	if _, there := g.body["needQueue"]; there {
		t.Fatalf("needQueue from a report was stored and served: %s", g.raw)
	}
}
