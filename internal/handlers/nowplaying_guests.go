package handlers

import (
	"regexp"
	"strings"

	"github.com/gofiber/fiber/v2"
	"github.com/stoutsolutions/alexandria-server/internal/middleware"
	"github.com/stoutsolutions/alexandria-server/internal/nowplaying"
	"github.com/stoutsolutions/alexandria-server/internal/repository"
)

// Party Play invites, phase 1 (owner, 2026-12-02): people of other
// profiles on this server join one profile's live party from their own
// apps, as speakers (each device plays every track with its OWN sign-in)
// and to add songs.
//
// A guest's device names the party it is in with the PartyHeader, set to
// the party id it was given when it joined. PartyScope (below) checks on
// EVERY request to the party line that the caller is a guest of that live
// party, and then the request runs against the HOST's party with the
// guest's rules. Without the header — every older app, and every device of
// the host's own profile — nothing changes: the profile's own party, as
// before.
//
// What a guest may do is decided HERE, on the server; the apps hiding a
// button is not the enforcement. A guest may read the party (state and
// queue), follow it as a speaker or watch it, add songs (attributed to
// them), remove songs THEY added, set their own device's level, hear
// announcements, and leave. Pause, skip and seek only when the host has
// switched "Guests can control playback" on. Never: lead, report,
// shuffle/repeat, hand over, party volume or another device's level,
// announce or stop one, the announce policy, or anything about invites
// and guests. Every route not on guestRoutes is refused for a guest.

// PartyHeader names the party a guest's device addresses.
const PartyHeader = "X-Alexandria-Party"

const (
	partyHostLocalsKey  = "partyHost"
	partyGuestLocalsKey = "partyGuest"
)

// PartyPeople is what the invite routes need to know about people: who
// may be invited by name (an Alexandria Account, not a Kids profile), and
// whether a caller's profile is a Kids profile (never shown invites,
// never joins). repository.ProfileRepository implements it.
type PartyPeople interface {
	InvitablePeople(exclude string) ([]repository.InvitablePerson, error)
	IsKids(profileID string) (bool, error)
}

// UsePeople wires the invite routes to the profiles. Without it every
// invite route answers 503.
func (h *NowPlayingHandler) UsePeople(p PartyPeople) { h.people = p }

// guestPathPrefix is the party line's mount; guestRoutes match what follows.
const guestPathPrefix = "/api/v1/nowplaying"

var (
	guestAnnouncementPath = regexp.MustCompile(`^/announcements/[0-9a-z]+$`)
	guestLiveAudioPath    = regexp.MustCompile(`^/live/[0-9a-z]+/audio$`)
)

// guestRoute: a guest may reach this party route at all. Default deny —
// a route added later is closed to guests until it is listed here.
func guestRoute(method, path string) bool {
	p := strings.ToLower(path)
	if !strings.HasPrefix(p, guestPathPrefix) {
		return false
	}
	p = strings.TrimSuffix(strings.TrimPrefix(p, guestPathPrefix), "/")
	switch method {
	case fiber.MethodGet, fiber.MethodHead:
		return p == "" || p == "/queue" || p == "/invites/mine" ||
			guestAnnouncementPath.MatchString(p) || guestLiveAudioPath.MatchString(p)
	case fiber.MethodPost:
		// /intent and /volume: the handler applies the guest rules.
		return p == "/follow" || p == "/intent" || p == "/volume" || p == "/leave"
	case fiber.MethodDelete:
		// DELETE / from a guest is "this device leaves" (Clear).
		return p == ""
	}
	return false
}

// PartyScope resolves whose party a party-line request is for. No header,
// or the caller's own party's id: the caller's own profile, as ever. A
// header naming another party: the caller must be a guest of that live
// party — or the request is refused (403 not-in-party), whatever it was.
func (h *NowPlayingHandler) PartyScope(c *fiber.Ctx) error {
	partyID := strings.TrimSpace(c.Get(PartyHeader))
	own := middleware.ProfileID(c)
	if partyID == "" || own == "" {
		return c.Next()
	}
	if host := h.store.PartyHostOf(partyID); host != "" && host == own {
		return c.Next()
	}
	deviceID, _ := middleware.Device(c)
	access, ok := h.store.GuestAccess(partyID, own, deviceID)
	if !ok {
		return audioRefusal(c, fiber.StatusForbidden, "not-in-party",
			"this device is not in that party")
	}
	if !guestRoute(c.Method(), c.Path()) {
		return guestRefused(c)
	}
	c.Locals(partyHostLocalsKey, access.Host)
	c.Locals(partyGuestLocalsKey, &access)
	return c.Next()
}

func guestRefused(c *fiber.Ctx) error {
	return audioRefusal(c, fiber.StatusForbidden, "guest-not-allowed",
		"guests of the party can't do that")
}

// partyProfileID is the party a request acts on: the host's for a guest,
// else the caller's own profile.
func partyProfileID(c *fiber.Ctx) string {
	if host, ok := c.Locals(partyHostLocalsKey).(string); ok && host != "" {
		return host
	}
	return middleware.ProfileID(c)
}

// partyGuest is the caller's guest standing, nil for the host's devices.
func partyGuest(c *fiber.Ctx) *nowplaying.GuestAccess {
	g, _ := c.Locals(partyGuestLocalsKey).(*nowplaying.GuestAccess)
	return g
}

// partyDevice is the calling device and the label the party shows for it:
// a guest's device carries the guest's name.
func partyDevice(c *fiber.Ctx) (id, label string) {
	id, label = middleware.Device(c)
	if g := partyGuest(c); g != nil {
		label = nowplaying.GuestLabel(g.Name, label)
	}
	return id, label
}

// guestStamped decorates a state for a guest caller: their role, key and
// the host's name; and never the host's cover address (a guest's app finds
// the cover with its own sign-in, and an address on the host's server is
// none of a guest's business).
func guestStamped(c *fiber.Ctx, st nowplaying.State) nowplaying.State {
	g := partyGuest(c)
	if g == nil {
		return st
	}
	st.YourRole = nowplaying.RoleGuest
	st.YourGuestKey = g.Key
	st.CoverURL = ""
	return st
}

// hostOnly refuses a guest, and a caller whose own party is not the one
// asked about. The invite routes act on the caller's OWN party only.
func hostOnly(c *fiber.Ctx) (string, bool) {
	if partyGuest(c) != nil {
		return "", false
	}
	return middleware.ProfileID(c), middleware.ProfileID(c) != ""
}

func (h *NowPlayingHandler) peopleReady(c *fiber.Ctx) bool {
	return h.people != nil
}

func noPeople(c *fiber.Ctx) error {
	return audioRefusal(c, fiber.StatusServiceUnavailable, "unavailable", "invites are not available on this server")
}

// callerIsKids: a Kids profile never sees or accepts an invite. A read
// that fails counts as Kids (fail closed, like the apps' Kids mode).
func (h *NowPlayingHandler) callerIsKids(profileID string) bool {
	kids, err := h.people.IsKids(profileID)
	return err != nil || kids
}

// InvitablePeople: GET /nowplaying/guests/people — who the host may invite
// by name: the server's people with an Alexandria Account, minus the
// host and any Kids profile. Names and ids only.
func (h *NowPlayingHandler) InvitablePeople(c *fiber.Ctx) error {
	host, ok := hostOnly(c)
	if !ok {
		return guestRefused(c)
	}
	if !h.peopleReady(c) {
		return noPeople(c)
	}
	people, err := h.people.InvitablePeople(host)
	if err != nil {
		return audioRefusal(c, fiber.StatusServiceUnavailable, "unavailable", "could not read the people on this server")
	}
	return c.JSON(fiber.Map{"people": people})
}

// CreateInvites: POST /nowplaying/invites {profileIds: [...], link: bool}
// — the host invites people into its live party by name, and/or makes a
// join link. The link's token is in this answer ONLY; it is never stored
// (just its hash) and never logged.
func (h *NowPlayingHandler) CreateInvites(c *fiber.Ctx) error {
	host, ok := hostOnly(c)
	if !ok {
		return guestRefused(c)
	}
	if !h.peopleReady(c) {
		return noPeople(c)
	}
	var body struct {
		ProfileIDs []string `json:"profileIds"`
		Link       bool     `json:"link"`
	}
	if err := partyAudioJSON(c, &body); err != nil ||
		len(body.ProfileIDs) > nowplaying.MaxInvitesPerRequest ||
		(len(body.ProfileIDs) == 0 && !body.Link) {
		return audioRefusal(c, fiber.StatusBadRequest, "bad-request",
			`send {"profileIds": [...]} (at most 16) and/or {"link": true}`)
	}
	var people []nowplaying.InvitePerson
	if len(body.ProfileIDs) > 0 {
		allowed, err := h.people.InvitablePeople(host)
		if err != nil {
			return audioRefusal(c, fiber.StatusServiceUnavailable, "unavailable", "could not read the people on this server")
		}
		byID := map[string]string{}
		for _, p := range allowed {
			byID[p.ID] = p.Name
		}
		for _, id := range body.ProfileIDs {
			name, ok := byID[id]
			if !ok {
				// Not a person with an account, a Kids profile, the host, or
				// nobody at all: one answer for every case.
				return audioRefusal(c, fiber.StatusBadRequest, "not-invitable",
					"one of those people can't be invited")
			}
			people = append(people, nowplaying.InvitePerson{ProfileID: id, Name: name})
		}
	}
	partyID, invites, token, outcome := h.store.CreateInvites(host, middleware.ProfileName(c), people, body.Link)
	switch outcome {
	case nowplaying.GuestNoParty:
		return noSession(c)
	case nowplaying.GuestFull:
		return audioRefusal(c, fiber.StatusTooManyRequests, "too-many-invites", "this party has too many open invites")
	}
	out := fiber.Map{"ok": true, "partyId": partyID, "invites": invites}
	if token != "" {
		out["joinToken"] = token
	}
	return c.JSON(out)
}

// GuestsView: GET /nowplaying/guests — the host's open invites, its guests
// and the control switch.
func (h *NowPlayingHandler) GuestsView(c *fiber.Ctx) error {
	host, ok := hostOnly(c)
	if !ok {
		return guestRefused(c)
	}
	v, live := h.store.Guests(host)
	if !live {
		return noSession(c)
	}
	return c.JSON(v)
}

// WithdrawInvite: DELETE /nowplaying/invites/:id — the host closes one.
func (h *NowPlayingHandler) WithdrawInvite(c *fiber.Ctx) error {
	host, ok := hostOnly(c)
	if !ok {
		return guestRefused(c)
	}
	if !h.store.WithdrawInvite(host, c.Params("id")) {
		return audioRefusal(c, fiber.StatusNotFound, "no-invite", "no such invite")
	}
	return c.JSON(fiber.Map{"ok": true})
}

// RemoveGuest: DELETE /nowplaying/guests/:profileId — the host takes a
// guest out at once: their devices leave, their invite is void.
func (h *NowPlayingHandler) RemoveGuest(c *fiber.Ctx) error {
	host, ok := hostOnly(c)
	if !ok {
		return guestRefused(c)
	}
	if !h.store.RemoveGuest(host, c.Params("profileId")) {
		return audioRefusal(c, fiber.StatusNotFound, "no-guest", "no such guest")
	}
	return c.JSON(fiber.Map{"ok": true})
}

// SetGuestControl: POST /nowplaying/guests/control {allowed: bool} — the
// host's switch: guests may pause, skip and seek. Nothing more.
func (h *NowPlayingHandler) SetGuestControl(c *fiber.Ctx) error {
	host, ok := hostOnly(c)
	if !ok {
		return guestRefused(c)
	}
	var body struct {
		Allowed *bool `json:"allowed"`
	}
	if err := partyAudioJSON(c, &body); err != nil || body.Allowed == nil {
		return audioRefusal(c, fiber.StatusBadRequest, "bad-request", `the body must be {"allowed": true|false}`)
	}
	st, live := h.store.SetGuestControl(host, middleware.ProfileName(c), *body.Allowed)
	if !live {
		return noSession(c)
	}
	return c.JSON(fiber.Map{"ok": true, "state": stamped(c, st)})
}

// MyInvites: GET /nowplaying/invites/mine — the invites naming the caller:
// who invited them and until when. Always empty for a Kids profile.
func (h *NowPlayingHandler) MyInvites(c *fiber.Ctx) error {
	me := middleware.ProfileID(c)
	if me == "" {
		return unauthorizedProfile(c)
	}
	if !h.peopleReady(c) {
		return noPeople(c)
	}
	if h.callerIsKids(me) {
		return c.JSON(fiber.Map{"invites": []nowplaying.PendingInvite{}})
	}
	return c.JSON(fiber.Map{"invites": h.store.InvitesFor(me)})
}

func joinAnswer(c *fiber.Ctx, partyID, hostName string, outcome nowplaying.GuestOutcome) error {
	switch outcome {
	case nowplaying.GuestNoInvite:
		return audioRefusal(c, fiber.StatusNotFound, "no-invite", "that invite is not open")
	case nowplaying.GuestFull:
		return audioRefusal(c, fiber.StatusTooManyRequests, "party-full", "that party has too many guests")
	case nowplaying.GuestOwnParty:
		return c.JSON(fiber.Map{"ok": true, "own": true})
	}
	return c.JSON(fiber.Map{"ok": true, "partyId": partyID, "hostName": hostName})
}

// AcceptInvite: POST /nowplaying/invites/:id/join — the invited person
// joins. Answers the party id their devices then send in the PartyHeader.
func (h *NowPlayingHandler) AcceptInvite(c *fiber.Ctx) error {
	me := middleware.ProfileID(c)
	if me == "" {
		return unauthorizedProfile(c)
	}
	if !h.peopleReady(c) {
		return noPeople(c)
	}
	if h.callerIsKids(me) {
		return audioRefusal(c, fiber.StatusNotFound, "no-invite", "that invite is not open")
	}
	partyID, hostName, outcome := h.store.AcceptInvite(me, middleware.ProfileName(c), c.Params("id"))
	return joinAnswer(c, partyID, hostName, outcome)
}

// DeclineInvite: POST /nowplaying/invites/:id/decline — "Not now".
func (h *NowPlayingHandler) DeclineInvite(c *fiber.Ctx) error {
	me := middleware.ProfileID(c)
	if me == "" {
		return unauthorizedProfile(c)
	}
	h.store.DeclineInvite(me, c.Params("id"))
	return c.JSON(fiber.Map{"ok": true})
}

// JoinByLink: POST /nowplaying/join {token} — a signed-in person of this
// server opened a join link. The token travels in the body, never a URL
// the access log would keep.
func (h *NowPlayingHandler) JoinByLink(c *fiber.Ctx) error {
	me := middleware.ProfileID(c)
	if me == "" {
		return unauthorizedProfile(c)
	}
	if !h.peopleReady(c) {
		return noPeople(c)
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := partyAudioJSON(c, &body); err != nil || body.Token == "" || len(body.Token) > nowplaying.MaxJoinTokenLen {
		return audioRefusal(c, fiber.StatusBadRequest, "bad-request", `the body must be {"token": "..."}`)
	}
	if h.callerIsKids(me) {
		return audioRefusal(c, fiber.StatusNotFound, "no-invite", "that invite is not open")
	}
	partyID, hostName, outcome := h.store.JoinByToken(me, middleware.ProfileName(c), body.Token)
	return joinAnswer(c, partyID, hostName, outcome)
}

// LeaveParty: POST /nowplaying/leave — a guest leaves the party they
// address (every device of theirs). The host's own devices leave with
// DELETE / as ever.
func (h *NowPlayingHandler) LeaveParty(c *fiber.Ctx) error {
	g := partyGuest(c)
	if g == nil {
		return audioRefusal(c, fiber.StatusBadRequest, "not-a-guest", "only a guest of a party leaves it this way")
	}
	h.store.LeaveAsGuest(g.Host, middleware.ProfileID(c))
	return c.JSON(fiber.Map{"ok": true, "outcome": "left"})
}
