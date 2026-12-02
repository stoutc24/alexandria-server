package nowplaying

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"sort"
	"strings"
	"time"
)

// Party guests (Party Play invites, phase 1): people of OTHER profiles on
// this server who were invited into one profile's live party.
//
// A party still belongs to one profile — the HOST. Membership is explicit:
// the host profile's own devices, plus the guest profiles that accepted an
// invite (by name, or through a join link) while that party was live. A
// guest's device addresses the host's party by its party id, never by the
// host's profile id; every route checks the caller's membership on each
// request (Store.GuestAccess) and the handlers apply what a guest may do.
//
// What a guest gets is the party's STATE — what is playing, the queue, who
// is in it — and nothing of the host's: no credential, no token, no
// address. Every guest device plays each track with its OWN sign-in to the
// media server, exactly like a follower of the host's own profile.
//
// Lifetime: memory only, like everything in this package. Invites, guests
// and the party id go with the party: a stop-all, a DELETE that deletes it,
// Get's expiry, or any membership check that finds the party gone or stale
// (dropGuestsLocked). A join token is kept only as its SHA-256; the token
// itself is handed to the host once, when the link is made, and never
// stored, logged or sent again.

// Guest bounds.
const (
	// InviteTTL is how long an invite naming a person stays open (it goes
	// sooner with the party). JoinLinkTTL is a join link's: shorter, since
	// a link can be passed around a room.
	InviteTTL   = 2 * time.Hour
	JoinLinkTTL = time.Hour
	// MaxOpenInvites caps one party's open invites; MaxGuests its guests.
	// A household is a handful of people.
	MaxOpenInvites = 32
	MaxGuests      = 16
	// MaxInvitesPerRequest caps the people one POST names.
	MaxInvitesPerRequest = 16
	// MaxJoinTokenLen bounds a token a joiner sends (ours are 43 chars).
	MaxJoinTokenLen = 128
)

// Guest roles, as the state names the caller's (State.YourRole).
const (
	RoleHost  = "host"
	RoleGuest = "guest"
)

// InvitePerson is someone the host invites by name: a profile of this
// server, already checked by the handler (an Alexandria Account, not a
// Kids profile, not the host).
type InvitePerson struct {
	ProfileID string
	Name      string
}

// GuestInvite is an open invite as the host sees it.
type GuestInvite struct {
	ID          string `json:"id"`
	ProfileID   string `json:"profileId,omitempty"`
	Name        string `json:"name,omitempty"`
	Link        bool   `json:"link,omitempty"`
	ExpiresAtMs int64  `json:"expiresAtMs"`
}

// PartyGuest is a guest who joined, as the host sees them: a name, never
// anything else about the person.
type PartyGuest struct {
	ProfileID  string `json:"profileId"`
	Name       string `json:"name"`
	JoinedAtMs int64  `json:"joinedAtMs"`
	// Devices is how many of the guest's devices are in the party now.
	Devices int `json:"devices"`
}

// GuestsView is the host's view of its party's guests.
type GuestsView struct {
	PartyID          string        `json:"partyId,omitempty"`
	Invites          []GuestInvite `json:"invites"`
	Guests           []PartyGuest  `json:"guests"`
	GuestsCanControl bool          `json:"guestsCanControl"`
}

// PendingInvite is an invite as the invited person sees it: who invited
// them (the host's profile name) and until when. Nothing else.
type PendingInvite struct {
	ID          string `json:"id"`
	HostName    string `json:"hostName"`
	ExpiresAtMs int64  `json:"expiresAtMs"`
}

// GuestAccess is a guest caller's standing in the party it addressed.
type GuestAccess struct {
	Host    string // the host profile: the party's key in this store
	Name    string // the guest's profile name
	Key     string // the guest's opaque key in this party (queue attribution)
	Control bool   // the host lets guests pause, skip and seek
}

type guestInvite struct {
	id        string
	profileID string // "" for a join link
	name      string
	tokenHash string // join link only: hex SHA-256 of the token
	expires   time.Time
}

type guestMember struct {
	profileID string
	name      string
	key       string
	joined    time.Time
	tokens    map[string]struct{} // the guest's devices that took part
}

type partyGuests struct {
	partyID  string
	hostName string
	invites  map[string]*guestInvite
	members  map[string]*guestMember
	// removed are the people the host removed from this party: a join link
	// no longer lets them in. A new invite by name lifts it.
	removed map[string]bool
	control bool
}

// GuestOutcome is what the store decided about an invite or a join.
type GuestOutcome int

const (
	GuestOK GuestOutcome = iota
	// GuestNoParty: the host has no live party to invite to.
	GuestNoParty
	// GuestFull: too many open invites or guests.
	GuestFull
	// GuestNoInvite: no such open invite for this caller — unknown,
	// expired, withdrawn, another person's, or the party ended. Never
	// says which.
	GuestNoInvite
	// GuestOwnParty: the caller is the host profile itself.
	GuestOwnParty
)

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("nowplaying: no randomness: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func newJoinToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("nowplaying: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashJoinToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// partyLiveLocked: the host's party exists, has not ended and has not gone
// stale. A party found gone takes its guests with it. Caller holds the
// write lock.
func (s *Store) partyLiveLocked(host string, now time.Time) bool {
	st, ok := s.m[host]
	live := ok && !st.Ended
	if live {
		last := time.UnixMilli(st.UpdatedAtMs)
		if a, has := s.lastActivity[host]; has && a.After(last) {
			last = a
		}
		live = now.Sub(last) <= staleAfter
	}
	if !live {
		s.dropGuestsLocked(host)
	}
	return live
}

// dropGuestsLocked forgets the host's invites, guests and party id, and
// takes every guest device out of the party's presence. Caller holds the
// write lock.
func (s *Store) dropGuestsLocked(host string) {
	g := s.guests[host]
	if g == nil {
		return
	}
	for _, m := range g.members {
		s.dropGuestPresenceLocked(host, m)
	}
	delete(s.partyHosts, g.partyID)
	delete(s.guests, host)
}

// dropGuestPresenceLocked takes a guest's devices out of the party's
// presence list. Caller holds the write lock.
func (s *Store) dropGuestPresenceLocked(host string, m *guestMember) {
	for key, e := range s.followers[host] {
		_, byKey := m.tokens[key]
		_, byToken := m.tokens[e.tokenID]
		if byKey || byToken || (e.guestKey != "" && e.guestKey == m.key) {
			delete(s.followers[host], key)
		}
	}
}

// guestsLocked returns the host's guest record, made on first use. Caller
// holds the write lock.
func (s *Store) guestsLocked(host, hostName string) *partyGuests {
	g := s.guests[host]
	if g == nil {
		g = &partyGuests{
			partyID:  randomID(16),
			invites:  map[string]*guestInvite{},
			members:  map[string]*guestMember{},
			removed:  map[string]bool{},
			hostName: hostName,
		}
		s.guests[host] = g
		s.partyHosts[g.partyID] = host
	}
	if hostName != "" {
		g.hostName = hostName
	}
	return g
}

// sweepInvitesLocked drops expired invites. Caller holds the write lock.
func sweepInvitesLocked(g *partyGuests, now time.Time) {
	for id, inv := range g.invites {
		if !now.Before(inv.expires) {
			delete(g.invites, id)
		}
	}
}

// CreateInvites opens invites into the host's live party: one per person
// named, and a join link when link is set (its token is returned once and
// kept only as a hash). A person already a guest, or already invited, is
// not invited twice; inviting someone the host removed lets them back in.
func (s *Store) CreateInvites(host, hostName string, people []InvitePerson, link bool) (partyID string, invites []GuestInvite, token string, outcome GuestOutcome) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.partyLiveLocked(host, now) {
		return "", nil, "", GuestNoParty
	}
	g := s.guestsLocked(host, hostName)
	sweepInvitesLocked(g, now)
	adding := 0
	for _, p := range people {
		if p.ProfileID != host && g.members[p.ProfileID] == nil && !g.invitedLocked(p.ProfileID) {
			adding++
		}
	}
	if link {
		adding++
	}
	if len(g.invites)+adding > MaxOpenInvites {
		return g.partyID, nil, "", GuestFull
	}
	for _, p := range people {
		if p.ProfileID == "" || p.ProfileID == host {
			continue
		}
		delete(g.removed, p.ProfileID)
		if g.members[p.ProfileID] != nil {
			continue
		}
		if inv := g.inviteFor(p.ProfileID); inv != nil {
			invites = append(invites, inv.view())
			continue
		}
		inv := &guestInvite{id: randomID(16), profileID: p.ProfileID, name: p.Name, expires: now.Add(InviteTTL)}
		g.invites[inv.id] = inv
		invites = append(invites, inv.view())
	}
	if link {
		token = newJoinToken()
		inv := &guestInvite{id: randomID(16), tokenHash: hashJoinToken(token), expires: now.Add(JoinLinkTTL)}
		g.invites[inv.id] = inv
		invites = append(invites, inv.view())
	}
	if invites == nil {
		invites = []GuestInvite{}
	}
	return g.partyID, invites, token, GuestOK
}

func (g *partyGuests) invitedLocked(profileID string) bool { return g.inviteFor(profileID) != nil }

func (g *partyGuests) inviteFor(profileID string) *guestInvite {
	for _, inv := range g.invites {
		if inv.profileID == profileID {
			return inv
		}
	}
	return nil
}

func (inv *guestInvite) view() GuestInvite {
	return GuestInvite{
		ID:          inv.id,
		ProfileID:   inv.profileID,
		Name:        inv.name,
		Link:        inv.tokenHash != "",
		ExpiresAtMs: inv.expires.UnixMilli(),
	}
}

// Guests is the host's view: its open invites, its guests, and the
// control switch. ok=false when the host has no live party.
func (s *Store) Guests(host string) (GuestsView, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.partyLiveLocked(host, now) {
		return GuestsView{Invites: []GuestInvite{}, Guests: []PartyGuest{}}, false
	}
	v := GuestsView{Invites: []GuestInvite{}, Guests: []PartyGuest{}}
	g := s.guests[host]
	if g == nil {
		return v, true
	}
	sweepInvitesLocked(g, now)
	v.PartyID = g.partyID
	v.GuestsCanControl = g.control
	for _, inv := range g.invites {
		v.Invites = append(v.Invites, inv.view())
	}
	sort.Slice(v.Invites, func(i, j int) bool { return v.Invites[i].ExpiresAtMs < v.Invites[j].ExpiresAtMs })
	for _, m := range g.members {
		devices := 0
		for key, e := range s.followers[host] {
			if now.Sub(e.last) > followerTTL {
				continue
			}
			if _, mine := m.tokens[key]; mine || (e.guestKey != "" && e.guestKey == m.key) {
				devices++
			}
		}
		v.Guests = append(v.Guests, PartyGuest{ProfileID: m.profileID, Name: m.name, JoinedAtMs: m.joined.UnixMilli(), Devices: devices})
	}
	sort.Slice(v.Guests, func(i, j int) bool { return v.Guests[i].JoinedAtMs < v.Guests[j].JoinedAtMs })
	return v, true
}

// WithdrawInvite closes one of the host's open invites (a person's or a
// join link). False when there was none by that id.
func (s *Store) WithdrawInvite(host, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.guests[host]
	if g == nil || g.invites[id] == nil {
		return false
	}
	delete(g.invites, id)
	return true
}

// RemoveGuest takes a guest out of the host's party at once: their devices
// leave the presence list, their invites close, and a join link no longer
// lets them in. False when they were neither a guest nor invited.
func (s *Store) RemoveGuest(host, guestProfile string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.guests[host]
	if g == nil {
		return false
	}
	found := false
	if m := g.members[guestProfile]; m != nil {
		s.dropGuestPresenceLocked(host, m)
		delete(g.members, guestProfile)
		found = true
	}
	for id, inv := range g.invites {
		if inv.profileID == guestProfile {
			delete(g.invites, id)
			found = true
		}
	}
	g.removed[guestProfile] = true
	if found {
		if _, has := s.m[host]; has {
			s.nextRevLocked(host)
			s.notifyLocked(host)
		}
	}
	return found
}

// SetGuestControl is the host's switch: guests may pause, skip and seek
// (and nothing more). Per party: it goes with the party. The revision is
// bumped so every device's state says it at once.
func (s *Store) SetGuestControl(host, hostName string, allowed bool) (State, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.partyLiveLocked(host, now) {
		return State{}, false
	}
	g := s.guestsLocked(host, hostName)
	g.control = allowed
	st := s.m[host]
	st.Revision = s.nextRevLocked(host)
	s.m[host] = st
	s.notifyLocked(host)
	return s.readLocked(host, st, now.UnixMilli()), true
}

// InvitesFor lists the open invites naming this person, across every live
// party on the server: who invited them and until when.
func (s *Store) InvitesFor(guestProfile string) []PendingInvite {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []PendingInvite{}
	for host, g := range s.guests {
		if host == guestProfile || !s.partyLiveLocked(host, now) {
			continue
		}
		sweepInvitesLocked(g, now)
		if g.members[guestProfile] != nil {
			continue
		}
		if inv := g.inviteFor(guestProfile); inv != nil {
			out = append(out, PendingInvite{ID: inv.id, HostName: g.hostName, ExpiresAtMs: inv.expires.UnixMilli()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAtMs < out[j].ExpiresAtMs })
	return out
}

// AcceptInvite joins the person to the party that invited them by name.
// The invite is spent; the person is a guest until the party ends, they
// leave, or the host removes them.
func (s *Store) AcceptInvite(guestProfile, guestName, inviteID string) (partyID, hostName string, outcome GuestOutcome) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for host, g := range s.guests {
		inv := g.invites[inviteID]
		if inv == nil || inv.profileID == "" || inv.profileID != guestProfile {
			continue
		}
		if !now.Before(inv.expires) || !s.partyLiveLocked(host, now) {
			delete(g.invites, inviteID)
			return "", "", GuestNoInvite
		}
		if g.members[guestProfile] == nil && len(g.members) >= MaxGuests {
			return "", "", GuestFull
		}
		delete(g.invites, inviteID)
		s.addMemberLocked(host, g, guestProfile, guestName, now)
		return g.partyID, g.hostName, GuestOK
	}
	return "", "", GuestNoInvite
}

// DeclineInvite is "Not now": the invite naming this person closes. False
// when there was none.
func (s *Store) DeclineInvite(guestProfile, inviteID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.guests {
		if inv := g.invites[inviteID]; inv != nil && inv.profileID != "" && inv.profileID == guestProfile {
			delete(g.invites, inviteID)
			return true
		}
	}
	return false
}

// JoinByToken joins the caller's profile to the party whose join link
// carries this token. The link stays open for others until it expires or
// the host withdraws it; a person the host removed is refused.
func (s *Store) JoinByToken(guestProfile, guestName, token string) (partyID, hostName string, outcome GuestOutcome) {
	if token == "" || len(token) > MaxJoinTokenLen {
		return "", "", GuestNoInvite
	}
	want := hashJoinToken(token)
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for host, g := range s.guests {
		for id, inv := range g.invites {
			if inv.tokenHash == "" || subtle.ConstantTimeCompare([]byte(inv.tokenHash), []byte(want)) != 1 {
				continue
			}
			if !now.Before(inv.expires) || !s.partyLiveLocked(host, now) {
				delete(g.invites, id)
				return "", "", GuestNoInvite
			}
			if host == guestProfile {
				return g.partyID, g.hostName, GuestOwnParty
			}
			if g.removed[guestProfile] {
				return "", "", GuestNoInvite
			}
			if g.members[guestProfile] == nil && len(g.members) >= MaxGuests {
				return "", "", GuestFull
			}
			s.addMemberLocked(host, g, guestProfile, guestName, now)
			return g.partyID, g.hostName, GuestOK
		}
	}
	return "", "", GuestNoInvite
}

func (s *Store) addMemberLocked(host string, g *partyGuests, guestProfile, guestName string, now time.Time) {
	if m := g.members[guestProfile]; m != nil {
		m.name = guestName
		return
	}
	g.members[guestProfile] = &guestMember{
		profileID: guestProfile,
		name:      guestName,
		key:       randomID(8),
		joined:    now,
		tokens:    map[string]struct{}{},
	}
	// Any invite still naming them is spent.
	for id, inv := range g.invites {
		if inv.profileID == guestProfile {
			delete(g.invites, id)
		}
	}
	if _, has := s.m[host]; has {
		s.nextRevLocked(host)
		s.notifyLocked(host)
	}
}

// GuestAccess checks a caller who addressed a party by its id: the party
// is live and the caller's profile is one of its guests. tokenID (the
// caller's device) is remembered, so removing the guest takes that device
// out too. ok=false for anyone else — never says why.
func (s *Store) GuestAccess(partyID, callerProfile, tokenID string) (GuestAccess, bool) {
	if partyID == "" || len(partyID) > 64 {
		return GuestAccess{}, false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	host, ok := s.partyHosts[partyID]
	if !ok || !s.partyLiveLocked(host, now) {
		return GuestAccess{}, false
	}
	g := s.guests[host]
	m := g.members[callerProfile]
	if m == nil {
		return GuestAccess{}, false
	}
	if tokenID != "" {
		m.tokens[tokenID] = struct{}{}
	}
	return GuestAccess{Host: host, Name: m.name, Key: m.key, Control: g.control}, true
}

// PartyHostOf names the host profile of a party id ("" when none) — for
// the host's own devices sending their own party's id.
func (s *Store) PartyHostOf(partyID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.partyHosts[partyID]
}

// MarkGuestPresence tags a guest device's presence entry with the guest's
// name and key, so the host's screens can say whose it is and the guest's
// removal finds it.
func (s *Store) MarkGuestPresence(host, deviceKey, name, guestKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.followers[host][deviceKey]; ok {
		e.guest = name
		e.guestKey = guestKey
		s.followers[host][deviceKey] = e
	}
}

// LeaveAsGuest is a guest leaving the party: their devices leave the
// presence list and they are a guest no more (an invite or a link can
// bring them back).
func (s *Store) LeaveAsGuest(host, guestProfile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.guests[host]
	if g == nil {
		return
	}
	if m := g.members[guestProfile]; m != nil {
		s.dropGuestPresenceLocked(host, m)
		delete(g.members, guestProfile)
		if _, has := s.m[host]; has {
			s.nextRevLocked(host)
			s.notifyLocked(host)
		}
	}
}

// isGuestTokenLocked: tokenID is a device of one of the host's guests.
// Caller holds the lock.
func (s *Store) isGuestTokenLocked(host, tokenID string) bool {
	g := s.guests[host]
	if g == nil || tokenID == "" {
		return false
	}
	for _, m := range g.members {
		if _, ok := m.tokens[tokenID]; ok {
			return true
		}
	}
	return false
}

// GuestLabel is how a guest's device is named to the party: the guest's
// profile name with the device's own label, unless the label already
// carries the name. Every screen that shows a label today — the TVs
// included — then says whose device it is without a change.
func GuestLabel(name, label string) string {
	name = strings.TrimSpace(name)
	label = strings.TrimSpace(label)
	switch {
	case name == "":
		return label
	case label == "":
		return name
	case strings.Contains(strings.ToLower(label), strings.ToLower(name)):
		return label
	}
	return name + " · " + label
}
