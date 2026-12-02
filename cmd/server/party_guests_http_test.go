package main

// Party Play invites, phase 1 (2026-12-02): people of other profiles join
// one profile's live party as guests — over the real routes, with real
// tokens, so every rule is checked where it is enforced: on the server.

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stoutsolutions/alexandria-server/internal/database"
	"github.com/stoutsolutions/alexandria-server/internal/repository"
)

const partyHeader = "X-Alexandria-Party"

type partyPerson struct {
	id    string
	token string
}

// person makes a profile with a linked device, and an Alexandria Account
// sign-in when account is set (who may be invited by name).
func (s *testServer) partyPerson(name, label string, account, kids bool) partyPerson {
	s.t.Helper()
	profiles := repository.NewProfileRepository()
	p, err := profiles.Create(name)
	if err != nil {
		s.t.Fatal(err)
	}
	tok, err := profiles.MintToken(p.ID, label)
	if err != nil {
		s.t.Fatal(err)
	}
	if account {
		now := time.Now().Unix()
		if _, err := database.DB.Exec(`INSERT INTO account_logins
			(profile_id, username, password_hash, created_at, updated_at) VALUES (?, ?, 'x', ?, ?)`,
			p.ID, strings.ReplaceAll(strings.ToLower(name), " ", "-"), now, now); err != nil {
			s.t.Fatal(err)
		}
	}
	if kids {
		if err := profiles.SetKids(p.ID, true); err != nil {
			s.t.Fatal(err)
		}
	}
	return partyPerson{id: p.ID, token: tok}
}

// device links one more device to an existing profile.
func (s *testServer) partyDevice(p partyPerson, label string) partyPerson {
	s.t.Helper()
	tok, err := repository.NewProfileRepository().MintToken(p.id, label)
	if err != nil {
		s.t.Fatal(err)
	}
	return partyPerson{id: p.id, token: tok}
}

func (p partyPerson) h() map[string]string { return bearer(p.token) }

func (p partyPerson) in(partyID string) map[string]string {
	h := bearer(p.token)
	h[partyHeader] = partyID
	return h
}

// hostParty starts the host phone leading a Plex song with a queue.
func (s *testServer) hostParty(host partyPerson) {
	s.t.Helper()
	s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true,
		"coverUrl":        "http://media.invalid/cover.jpg",
		"basedOnRevision": 0, "editsQueue": true, "positionMs": 1000,
		"queue": []map[string]any{
			{"source": "plex", "itemId": "plex:1", "title": "Song one"},
			{"source": "plex", "itemId": "plex:2", "title": "Song two"},
		},
	}, host.h())
}

func listOf(r response, key string) []any {
	l, _ := r.body[key].([]any)
	return l
}

func TestPartyGuestsAreAdvertised(t *testing.T) {
	s := newTestServer(t)
	health := s.expectStatus(http.StatusOK, "GET", "/health", nil, nil)
	for _, c := range health.body["capabilities"].([]any) {
		if c == "nowplaying.guests" {
			return
		}
	}
	t.Fatal("/health does not list nowplaying.guests")
}

func TestPartyGuestInviteJoinAndRules(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("A host", "Host phone", true, false)
	hostTV := s.partyDevice(host, "Host TV")
	guest := s.partyPerson("A guest", "Guest phone", true, false)
	outsider := s.partyPerson("Someone else", "Other phone", true, false)
	child := s.partyPerson("A child", "Child tablet", true, true)
	noAccount := s.partyPerson("No account", "Plain phone", false, false)

	// No party, no invite.
	if r := s.do("POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{guest.id}}, host.h()); r.status != http.StatusNotFound {
		t.Fatalf("an invite with no party: %d %v", r.status, r)
	}
	s.hostParty(host)

	// Who may be invited: people with an account, never the host or a Kids profile.
	people := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/guests/people", nil, host.h())
	names := map[string]bool{}
	for _, p := range listOf(people, "people") {
		names[p.(map[string]any)["name"].(string)] = true
	}
	if !names["A guest"] || !names["Someone else"] || names["A host"] || names["A child"] || names["No account"] {
		t.Fatalf("invitable people: %v", names)
	}
	for _, id := range []string{child.id, noAccount.id, host.id, "nobody"} {
		if r := s.do("POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{id}}, host.h()); r.status != http.StatusBadRequest || r.str("code") != "not-invitable" {
			t.Fatalf("inviting %s: %d %v", id, r.status, r)
		}
	}

	if mine := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/invites/mine", nil, guest.h()); len(listOf(mine, "invites")) != 0 {
		t.Fatalf("an invite before any: %v", mine)
	}
	made := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{guest.id}}, host.h())
	partyID := made.str("partyId")
	if partyID == "" || len(listOf(made, "invites")) != 1 || made.str("joinToken") != "" {
		t.Fatalf("invite answer: %v", made)
	}
	inviteID := listOf(made, "invites")[0].(map[string]any)["id"].(string)

	mine := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/invites/mine", nil, guest.h())
	inv := listOf(mine, "invites")
	if len(inv) != 1 || inv[0].(map[string]any)["hostName"] != "A host" {
		t.Fatalf("the invited person sees: %v", mine)
	}
	// Only the invite's own person sees it or can use it.
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/invites/mine", nil, outsider.h()); len(listOf(r, "invites")) != 0 {
		t.Fatalf("someone else sees the invite: %v", r)
	}
	s.expectStatus(http.StatusNotFound, "POST", "/api/v1/nowplaying/invites/"+inviteID+"/join", nil, outsider.h())

	// Before joining, the party header opens nothing.
	if r := s.do("GET", "/api/v1/nowplaying/", nil, guest.in(partyID)); r.status != http.StatusForbidden || r.str("code") != "not-in-party" {
		t.Fatalf("before joining: %d %v", r.status, r)
	}

	joined := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites/"+inviteID+"/join", nil, guest.h())
	if joined.str("partyId") != partyID || joined.str("hostName") != "A host" {
		t.Fatalf("join answer: %v", joined)
	}
	// Spent.
	s.expectStatus(http.StatusNotFound, "POST", "/api/v1/nowplaying/invites/"+inviteID+"/join", nil, guest.h())

	st := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, guest.in(partyID))
	if st.str("itemId") != "plex:1" || st.str("yourRole") != "guest" || st.str("coverUrl") != "" ||
		st.body["guestsCanControl"] != false || st.str("yourGuestKey") == "" {
		t.Fatalf("a guest's state: %v", st)
	}
	guestKey := st.str("yourGuestKey")
	// Without the header the guest's own profile, as ever: nothing playing.
	s.expectStatus(http.StatusNoContent, "GET", "/api/v1/nowplaying/", nil, guest.h())
	// The host's own read carries no guest stamp and keeps its cover.
	hostSt := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, host.h())
	if hostSt.str("yourRole") != "" || hostSt.str("coverUrl") == "" {
		t.Fatalf("the host's state: %v", hostSt)
	}

	// The guest's device follows as a speaker, named with the guest's name.
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "someone-elses-key"}, guest.in(partyID))
	hostSt = s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, host.h())
	var guestRow map[string]any
	for _, f := range listOf(hostSt, "followers") {
		if m := f.(map[string]any); m["guest"] == "A guest" {
			guestRow = m
		}
	}
	if guestRow == nil || guestRow["label"] != "A guest · Guest phone" || guestRow["deviceKey"] == "someone-elses-key" {
		t.Fatalf("the guest's row: %v (followers %v)", guestRow, hostSt.body["followers"])
	}
	guestKeyRow := guestRow["deviceKey"].(string)

	// Host-only and lead actions: refused for a guest.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/v1/nowplaying/", map[string]any{"source": "plex", "itemId": "plex:9", "title": "x", "basedOnRevision": 0, "takeOver": true}},
		{"POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setPlaying", "playing": false}},
		{"POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setPositionMs", "positionMs": 5}},
		{"POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setIndex", "index": 1}},
		{"POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setShuffle", "shuffle": true}},
		{"POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setRepeat", "repeat": "all"}},
		{"POST", "/api/v1/nowplaying/handover", map[string]any{"deviceKey": guestKeyRow}},
		{"POST", "/api/v1/nowplaying/volume", map[string]any{"volume": 10}},
		{"POST", "/api/v1/nowplaying/volume", map[string]any{"volume": 10, "deviceKey": "someone-else"}},
		{"POST", "/api/v1/nowplaying/announce-policy", map[string]any{"leaderOnly": true}},
		{"POST", "/api/v1/nowplaying/announcements", nil},
		{"POST", "/api/v1/nowplaying/live", nil},
		{"POST", "/api/v1/nowplaying/invites", map[string]any{"link": true}},
		{"GET", "/api/v1/nowplaying/guests", nil},
		{"POST", "/api/v1/nowplaying/guests/control", map[string]any{"allowed": true}},
		{"DELETE", "/api/v1/nowplaying/guests/" + outsider.id, nil},
	} {
		r := s.do(c.method, c.path, c.body, guest.in(partyID))
		if r.status != http.StatusForbidden || r.str("code") != "guest-not-allowed" {
			t.Errorf("guest %s %s %v: %d %v", c.method, c.path, c.body, r.status, r)
		}
	}
	// Their own device's level: allowed.
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/volume", map[string]any{"volume": 40, "deviceKey": guestKeyRow}, guest.in(partyID))

	// Adds are attributed by the server, whatever the body says.
	add := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/intent", map[string]any{
		"type": "addToQueue", "next": true,
		"items": []map[string]any{{"source": "plex", "itemId": "plex:7", "title": "Guest song", "addedBy": "The host", "addedByKey": "forged"}},
	}, guest.in(partyID))
	edits := add.body["state"].(map[string]any)["queueEdits"].([]any)
	item := edits[0].(map[string]any)["items"].([]any)[0].(map[string]any)
	if item["addedBy"] != "A guest" || item["addedByKey"] != guestKey || edits[0].(map[string]any)["byLabel"] != "A guest · Guest phone" {
		t.Fatalf("a guest's add: %v", edits[0])
	}
	hostAdd := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/intent", map[string]any{
		"type": "addToQueue", "items": []map[string]any{{"source": "plex", "itemId": "plex:8", "addedBy": "A guest", "addedByKey": guestKey}},
	}, hostTV.h())
	hEdits := hostAdd.body["state"].(map[string]any)["queueEdits"].([]any)
	hItem := hEdits[len(hEdits)-1].(map[string]any)["items"].([]any)[0].(map[string]any)
	if _, has := hItem["addedByKey"]; has {
		t.Fatalf("a host device's add carried a guest's key: %v", hItem)
	}

	// The leader carries the guest's add out and publishes it with its marks.
	s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true,
		"basedOnRevision": hostAdd.body["state"].(map[string]any)["revision"], "editsQueue": true,
		"queue": []map[string]any{
			{"source": "plex", "itemId": "plex:1"},
			{"source": "plex", "itemId": "plex:7", "addedBy": "A guest", "addedByKey": guestKey},
			{"source": "plex", "itemId": "plex:2"},
		},
	}, host.h())
	cur := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, guest.in(partyID))
	qrev := cur.body["queueRevision"]
	// Not theirs: refused. Theirs: taken.
	if r := s.do("POST", "/api/v1/nowplaying/intent", map[string]any{"type": "removeFromQueue", "index": 2, "itemId": "plex:2", "ifQueueRevision": qrev}, guest.in(partyID)); r.status != http.StatusForbidden || r.str("code") != "guest-not-allowed" {
		t.Fatalf("a guest removing the host's song: %d %v", r.status, r)
	}
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/intent", map[string]any{"type": "removeFromQueue", "index": 1, "itemId": "plex:7", "ifQueueRevision": qrev}, guest.in(partyID))

	// The host's switch lifts pause, skip and seek — and nothing more.
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/guests/control", map[string]any{"allowed": true}, host.h())
	if g := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, guest.in(partyID)); g.body["guestsCanControl"] != true {
		t.Fatalf("the switch is not in the guest's state: %v", g)
	}
	cur = s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, guest.in(partyID))
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setPlaying", "playing": false, "basedOnRevision": cur.body["revision"]}, guest.in(partyID))
	for _, b := range []map[string]any{
		{"type": "setShuffle", "shuffle": true},
		{"type": "setRepeat", "repeat": "one"},
	} {
		if r := s.do("POST", "/api/v1/nowplaying/intent", b, guest.in(partyID)); r.status != http.StatusForbidden {
			t.Fatalf("with the switch on, %v: %d %v", b, r.status, r)
		}
	}
	if r := s.do("POST", "/api/v1/nowplaying/handover", map[string]any{"deviceKey": guestKeyRow}, guest.in(partyID)); r.status != http.StatusForbidden {
		t.Fatalf("with the switch on, a hand-over: %d", r.status)
	}
	// Nor can the host hand the seat to a guest's device.
	if r := s.do("POST", "/api/v1/nowplaying/handover", map[string]any{"deviceKey": guestKeyRow}, host.h()); r.status != http.StatusConflict || r.str("code") != "guest-cannot-lead" {
		t.Fatalf("the seat handed to a guest: %d %v", r.status, r)
	}

	// A guest's DELETE is that device leaving, never the end of the party.
	if r := s.expectStatus(http.StatusOK, "DELETE", "/api/v1/nowplaying/?reason=stop-all", nil, guest.in(partyID)); r.str("outcome") != "left" {
		t.Fatalf("a guest's stop-all: %v", r)
	}
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, host.h()); r.body["ended"] == true {
		t.Fatalf("a guest ended the host's party: %v", r)
	}

	// The host sees its guest, and removes them: refused at once after.
	view := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/guests", nil, host.h())
	if g := listOf(view, "guests"); len(g) != 1 || g[0].(map[string]any)["name"] != "A guest" {
		t.Fatalf("the host's guests: %v", view)
	}
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower"}, guest.in(partyID))
	s.expectStatus(http.StatusOK, "DELETE", "/api/v1/nowplaying/guests/"+guest.id, nil, host.h())
	if r := s.do("GET", "/api/v1/nowplaying/", nil, guest.in(partyID)); r.status != http.StatusForbidden || r.str("code") != "not-in-party" {
		t.Fatalf("a removed guest: %d %v", r.status, r)
	}
	for _, f := range listOf(s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, host.h()), "followers") {
		if f.(map[string]any)["guest"] != nil {
			t.Fatalf("a removed guest's device is still in the party: %v", f)
		}
	}

	// A join link: a signed-in person of this server opens it — not a Kids
	// profile, not a removed guest; the host's own device is home already.
	link := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites", map[string]any{"link": true}, host.h())
	token := link.str("joinToken")
	if len(token) < 40 {
		t.Fatalf("join token: %q", token)
	}
	s.expectStatus(http.StatusNotFound, "POST", "/api/v1/nowplaying/join", map[string]any{"token": token + "x"}, outsider.h())
	s.expectStatus(http.StatusNotFound, "POST", "/api/v1/nowplaying/join", map[string]any{"token": token}, guest.h())
	s.expectStatus(http.StatusNotFound, "POST", "/api/v1/nowplaying/join", map[string]any{"token": token}, child.h())
	if r := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/join", map[string]any{"token": token}, hostTV.h()); r.body["own"] != true {
		t.Fatalf("the host's own device opening the link: %v", r)
	}
	if r := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/join", map[string]any{"token": token}, noAccount.h()); r.str("partyId") != partyID {
		t.Fatalf("a link join: %v", r)
	}
	s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, noAccount.in(partyID))
	// A Kids profile never sees an invite either.
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{outsider.id}}, host.h())
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/invites/mine", nil, child.h()); len(listOf(r, "invites")) != 0 {
		t.Fatalf("a Kids profile sees: %v", r)
	}
	// Withdrawn: the link no longer opens.
	linkID := ""
	for _, i := range listOf(link, "invites") {
		if i.(map[string]any)["link"] == true {
			linkID = i.(map[string]any)["id"].(string)
		}
	}
	s.expectStatus(http.StatusOK, "DELETE", "/api/v1/nowplaying/invites/"+linkID, nil, host.h())
	late := s.partyPerson("Late comer", "Late phone", false, false)
	s.expectStatus(http.StatusNotFound, "POST", "/api/v1/nowplaying/join", map[string]any{"token": token}, late.h())

	// The party ends: every guest is out, and the open invite is gone.
	s.expectStatus(http.StatusOK, "DELETE", "/api/v1/nowplaying/?reason=stop-all", nil, host.h())
	if r := s.do("GET", "/api/v1/nowplaying/", nil, noAccount.in(partyID)); r.status != http.StatusForbidden {
		t.Fatalf("a guest after the party ended: %d %v", r.status, r)
	}
	if r := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/invites/mine", nil, outsider.h()); len(listOf(r, "invites")) != 0 {
		t.Fatalf("an invite outlived its party: %v", r)
	}
	// A new party is a new party: the old id opens nothing.
	s.hostParty(host)
	if r := s.do("GET", "/api/v1/nowplaying/", nil, noAccount.in(partyID)); r.status != http.StatusForbidden {
		t.Fatalf("an old party id in a new party: %d", r.status)
	}
}

// Every party-line route, for a profile that is not a member and sends a
// party's id: refused, and the host's party untouched. For a guest: every
// route not open to guests refused. The route list is the app's own, so a
// route added later is covered without touching this test.
func TestPartyEveryRouteChecksMembership(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("A host", "Host phone", true, false)
	guest := s.partyPerson("A guest", "Guest phone", true, false)
	outsider := s.partyPerson("Someone else", "Other phone", true, false)
	s.hostParty(host)
	made := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{guest.id}}, host.h())
	partyID := made.str("partyId")
	inviteID := listOf(made, "invites")[0].(map[string]any)["id"].(string)
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites/"+inviteID+"/join", nil, guest.h())
	before := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, host.h())

	guestOpen := map[string]bool{
		"GET /api/v1/nowplaying/": true, "HEAD /api/v1/nowplaying/": true,
		"GET /api/v1/nowplaying/queue": true, "HEAD /api/v1/nowplaying/queue": true,
		"GET /api/v1/nowplaying/invites/mine": true, "HEAD /api/v1/nowplaying/invites/mine": true,
		"GET /api/v1/nowplaying/announcements/:id": true, "HEAD /api/v1/nowplaying/announcements/:id": true,
		"GET /api/v1/nowplaying/live/:id/audio": true, "HEAD /api/v1/nowplaying/live/:id/audio": true,
		"POST /api/v1/nowplaying/follow": true, "POST /api/v1/nowplaying/intent": true,
		"POST /api/v1/nowplaying/volume": true, "POST /api/v1/nowplaying/leave": true,
		"DELETE /api/v1/nowplaying/": true,
	}
	n := 0
	for _, route := range routeTable(s.app) {
		method, path, _ := strings.Cut(route, " ")
		if !strings.HasPrefix(path, "/api/v1/nowplaying") {
			continue
		}
		n++
		concrete := strings.NewReplacer(":id", "0123456789abcdef0123456789abcdef", ":profileId", host.id).Replace(path)
		if strings.Contains(concrete, "/audio") {
			concrete += "?from=0"
		}
		r := s.do(method, concrete, map[string]any{}, outsider.in(partyID))
		if r.status != http.StatusForbidden || (method != "HEAD" && r.str("code") != "not-in-party") {
			t.Errorf("a non-member: %s → %d %v", route, r.status, r)
		}
		if !guestOpen[route] {
			r := s.do(method, concrete, map[string]any{}, guest.in(partyID))
			if r.status != http.StatusForbidden || (method != "HEAD" && r.str("code") != "guest-not-allowed") {
				t.Errorf("a guest: %s → %d %v", route, r.status, r)
			}
		}
	}
	if n < 25 {
		t.Fatalf("only %d party routes found", n)
	}
	after := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, host.h())
	if after.body["ended"] == true || after.str("itemId") != before.str("itemId") || len(listOf(after, "queueEdits")) != 0 {
		t.Fatalf("the host's party changed: %v", after)
	}
}

// Joining is rate limited per client: a token cannot be guessed at speed.
func TestPartyJoinAttemptsAreRateLimited(t *testing.T) {
	s := newTestServer(t)
	someone := s.partyPerson("Someone", "Phone", false, false)
	limited := false
	for i := 0; i < 15; i++ {
		r := s.do("POST", "/api/v1/nowplaying/join", map[string]any{"token": "guess"}, someone.h())
		if r.status == http.StatusTooManyRequests {
			limited = true
			break
		}
		if r.status != http.StatusNotFound {
			t.Fatalf("guess %d: %d %v", i, r.status, r)
		}
	}
	if !limited {
		t.Fatal("15 join guesses in a row were never limited")
	}
}

// An older app — no party header — in the host's profile works exactly
// as before with guests in the party, and the host's own party id in the
// header is the host's own party.
func TestPartyHostDevicesUnchangedWithGuests(t *testing.T) {
	s := newTestServer(t)
	host := s.partyPerson("A host", "Host phone", true, false)
	tv := s.partyDevice(host, "Host TV")
	guest := s.partyPerson("A guest", "Guest phone", true, false)
	s.hostParty(host)
	made := s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites", map[string]any{"profileIds": []string{guest.id}}, host.h())
	partyID := made.str("partyId")
	inviteID := listOf(made, "invites")[0].(map[string]any)["id"].(string)
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/invites/"+inviteID+"/join", nil, guest.h())
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower"}, guest.in(partyID))

	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/follow", map[string]any{"role": "follower", "deviceKey": "tv-uuid"}, tv.h())
	cur := s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, tv.h())
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setPlaying", "playing": false, "basedOnRevision": cur.body["revision"]}, tv.h())
	cur = s.expectStatus(http.StatusOK, "GET", "/api/v1/nowplaying/", nil, tv.in(partyID))
	if cur.str("yourRole") != "" {
		t.Fatalf("the host's TV with its own party id reads as a guest: %v", cur)
	}
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/intent", map[string]any{"type": "setPositionMs", "positionMs": 3000, "basedOnRevision": cur.body["revision"]}, tv.in(partyID))
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/volume", map[string]any{"volume": 50}, tv.h())
	// Hand the seat to the host's TV: allowed, as before.
	s.expectStatus(http.StatusOK, "POST", "/api/v1/nowplaying/handover", map[string]any{"deviceKey": "tv-uuid"}, host.h())
}
