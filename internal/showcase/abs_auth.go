package showcase

// Audiobookshelf sign-in, as each generation of ABS does it (2026-12-20),
// so the apps can be tested against the token rules of the server they
// will meet. Read from advplyr/audiobookshelf v3.0.0: server/Auth.js
// (/login, /auth/refresh, /logout) and server/auth/TokenManager.js.
//
//	legacy (default) — today's mock, ABS before 2.26: /login answers only
//	  user.token, and nothing is checked. Every existing tour and test
//	  runs on this.
//	both — ABS 2.26 to 2.x: /login answers user.token (never expires) AND
//	  user.accessToken (a JWT with type "access" and exp), plus
//	  user.refreshToken when the request has x-return-tokens: true (null
//	  otherwise, and the refresh token goes in an HttpOnly refresh_token
//	  cookie). POST /auth/refresh and POST /logout exist. The API takes
//	  the legacy token or an unexpired access token.
//	v3 — ABS 3.0: as both, but no user.token at all, and the API takes
//	  only an unexpired access token: the legacy token, a refresh token or
//	  an expired access token gets 401, in the Authorization header or in
//	  ?token= alike.
//
// Refresh tokens rotate on every POST /auth/refresh; the one just
// replaced stays good for the grace window and answers the pair already
// rotated (a fresh access token, the same current refresh token), so a
// client that lost the answer can retry. A refresh token is never a
// bearer. GET /api/items/:id/cover and /api/authors/:id/image need no
// token in any mode, as in ABS.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ABS auth modes (Server.ABSAuth).
const (
	ABSAuthLegacy = "legacy"
	ABSAuthBoth   = "both"
	ABSAuthV3     = "v3"
)

// Defaults, as ABS's own (ACCESS_TOKEN_EXPIRY, REFRESH_TOKEN_EXPIRY,
// REFRESH_TOKEN_GRACE_PERIOD).
const (
	DefaultABSAccessTTL    = time.Hour
	DefaultABSRefreshTTL   = 30 * 24 * time.Hour
	DefaultABSRefreshGrace = 10 * time.Minute
)

// ValidABSAuth reports whether mode is one the mock knows.
func ValidABSAuth(mode string) bool {
	switch mode {
	case "", ABSAuthLegacy, ABSAuthBoth, ABSAuthV3:
		return true
	}
	return false
}

type absSession struct {
	refresh          string
	expiresAt        time.Time
	lastRefresh      string
	lastRefreshUntil time.Time
}

type absAuthState struct {
	once     sync.Once
	mu       sync.Mutex
	secret   []byte
	sessions map[string]*absSession // by session id
	// now is the clock; tests move it instead of sleeping.
	now func() time.Time
}

func (s *Server) absMode() string {
	if s.ABSAuth == "" {
		return ABSAuthLegacy
	}
	return s.ABSAuth
}

// absTokens is whether this mode speaks access and refresh tokens.
func (s *Server) absTokens() bool { return s.absMode() != ABSAuthLegacy }

func (s *Server) absVersion() string {
	switch s.absMode() {
	case ABSAuthBoth:
		return "2.30.0"
	case ABSAuthV3:
		return "3.0.0"
	}
	return "2.17.0"
}

func (s *Server) auth() *absAuthState {
	a := &s.absAuth
	a.once.Do(func() {
		a.secret = make([]byte, 32)
		_, _ = rand.Read(a.secret)
		a.sessions = map[string]*absSession{}
		if a.now == nil {
			a.now = time.Now
		}
	})
	return a
}

func durOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// ---- tokens ------------------------------------------------------------------

type absClaims struct {
	UserID   string `json:"userId"`
	Username string `json:"username"`
	JTI      string `json:"jti"`
	Type     string `json:"type"`
	IAT      int64  `json:"iat"`
	Exp      int64  `json:"exp"`
}

var b64 = base64.RawURLEncoding

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sign makes an HS256 JWT, the shape ABS hands out.
func (a *absAuthState) sign(typ string, ttl time.Duration) string {
	now := a.now()
	c := absClaims{UserID: absUserID, Username: absUser, JTI: randomID(), Type: typ,
		IAT: now.Unix(), Exp: now.Add(ttl).Unix()}
	body, _ := json.Marshal(c)
	unsigned := b64.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + b64.EncodeToString(body)
	m := hmac.New(sha256.New, a.secret)
	m.Write([]byte(unsigned))
	return unsigned + "." + b64.EncodeToString(m.Sum(nil))
}

// verify checks the signature; expired says whether exp has passed.
func (a *absAuthState) verify(tok string) (c absClaims, ok, expired bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return c, false, false
	}
	m := hmac.New(sha256.New, a.secret)
	m.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := b64.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, m.Sum(nil)) {
		return c, false, false
	}
	raw, err := b64.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return c, false, false
	}
	return c, true, c.Exp == 0 || !a.now().Before(time.Unix(c.Exp, 0))
}

// ---- the API's gate ----------------------------------------------------------

// absAuthorized is whether a request may use the API in this mode.
func (s *Server) absAuthorized(r *http.Request) bool {
	if !s.absTokens() {
		return true // legacy: today's mock checks nothing
	}
	if r.Method == http.MethodGet {
		p := pathParts(strings.TrimPrefix(r.URL.Path, "/api"))
		if len(p) == 3 && ((p[0] == "items" && p[2] == "cover") || (p[0] == "authors" && p[2] == "image")) {
			return true
		}
	}
	// passport-jwt: the Authorization bearer first, then ?token=.
	tok := ""
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		tok = strings.TrimSpace(h[7:])
	} else {
		tok = r.URL.Query().Get("token")
	}
	if tok == "" {
		return false
	}
	if tok == s.Token {
		return s.absMode() == ABSAuthBoth
	}
	c, ok, expired := s.auth().verify(tok)
	return ok && !expired && c.Type == "access"
}

func absUnauthorized(w http.ResponseWriter) {
	// passport's own answer.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte("Unauthorized"))
}

// ---- /login, /auth/refresh, /logout -----------------------------------------

// absLoginPayload is getUserLoginResponsePayload with the tokens set.
func (s *Server) absLoginPayload(access string, refresh any) map[string]any {
	u := s.absUser()
	u["accessToken"] = access
	u["refreshToken"] = refresh
	return map[string]any{
		"user":                 u,
		"userDefaultLibraryId": absLibrary,
		"serverSettings":       map[string]any{"id": "server-settings", "scannerFindCovers": false, "version": s.absVersion()},
		"ereaderDevices":       []any{},
		"Source":               "docker",
	}
}

func (s *Server) setRefreshCookie(w http.ResponseWriter, refresh string) {
	http.SetCookie(w, &http.Cookie{Name: "refresh_token", Value: refresh, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(durOr(s.ABSRefreshTTL, DefaultABSRefreshTTL).Seconds())})
}

// absTokenLogin answers a good /login in both and v3 modes.
func (s *Server) absTokenLogin(w http.ResponseWriter, r *http.Request) {
	a := s.auth()
	access := a.sign("access", durOr(s.ABSAccessTTL, DefaultABSAccessTTL))
	refresh := a.sign("refresh", durOr(s.ABSRefreshTTL, DefaultABSRefreshTTL))
	a.mu.Lock()
	a.sessions[randomID()] = &absSession{refresh: refresh, expiresAt: a.now().Add(durOr(s.ABSRefreshTTL, DefaultABSRefreshTTL))}
	a.mu.Unlock()

	var returned any // null unless asked for
	if r.Header.Get("x-return-tokens") == "true" {
		returned = refresh
	} else {
		s.setRefreshCookie(w, refresh)
	}
	ok(w, s.absLoginPayload(access, returned))
}

func (s *Server) absRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notFound(w)
		return
	}
	tok := ""
	if c, err := r.Cookie("refresh_token"); err == nil {
		tok = c.Value
	}
	returnIt := false
	if h := r.Header.Get("x-refresh-token"); h != "" {
		tok, returnIt = h, true
	}
	if tok == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "No refresh token provided"})
		return
	}
	access, refresh, msg := s.rotate(tok)
	if msg != "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": msg})
		return
	}
	s.setRefreshCookie(w, refresh)
	var returned any
	if returnIt {
		returned = refresh
	}
	ok(w, s.absLoginPayload(access, returned))
}

// rotate is TokenManager.handleRefreshToken: the new pair, or ABS's error.
func (s *Server) rotate(tok string) (access, refresh, errMsg string) {
	a := s.auth()
	c, valid, expired := a.verify(tok)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case !valid:
		return "", "", "Invalid refresh token"
	case expired:
		for id, se := range a.sessions {
			if se.refresh == tok {
				delete(a.sessions, id)
			}
		}
		return "", "", "Refresh token expired"
	case c.Type != "refresh":
		return "", "", "Invalid token type"
	}
	var id string
	var se *absSession
	for k, v := range a.sessions {
		if v.refresh == tok || v.lastRefresh == tok {
			id, se = k, v
			break
		}
	}
	if se == nil {
		return "", "", "Invalid refresh token"
	}
	now := a.now()
	accessTTL := durOr(s.ABSAccessTTL, DefaultABSAccessTTL)
	if se.refresh != tok {
		// The one just replaced: inside the grace window it answers the
		// pair already rotated, without rotating again.
		if now.Before(se.lastRefreshUntil) {
			return a.sign("access", accessTTL), se.refresh, ""
		}
		return "", "", "Invalid refresh token"
	}
	if !now.Before(se.expiresAt) {
		delete(a.sessions, id)
		return "", "", "Refresh token expired"
	}
	refreshTTL := durOr(s.ABSRefreshTTL, DefaultABSRefreshTTL)
	se.lastRefresh = se.refresh
	se.lastRefreshUntil = now.Add(durOr(s.ABSRefreshGrace, DefaultABSRefreshGrace))
	se.refresh = a.sign("refresh", refreshTTL)
	se.expiresAt = now.Add(refreshTTL)
	return a.sign("access", accessTTL), se.refresh, ""
}

func (s *Server) absLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		notFound(w)
		return
	}
	tok := r.Header.Get("x-refresh-token")
	if c, err := r.Cookie("refresh_token"); err == nil {
		tok = c.Value // the cookie wins, as in ABS
	}
	a := s.auth()
	a.mu.Lock()
	all := false
	if r.URL.Query().Get("allDevices") == "1" && tok != "" {
		// Every session of the user the token belongs to (there is one
		// user), found by its current or just-replaced refresh token.
		for _, se := range a.sessions {
			if se.refresh == tok || se.lastRefresh == tok {
				all = true
			}
		}
	}
	for id, se := range a.sessions {
		// Otherwise only the session whose CURRENT refresh token this is.
		if all || (tok != "" && se.refresh == tok) {
			delete(a.sessions, id)
		}
	}
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "refresh_token", Value: "", Path: "/", MaxAge: -1})
	ok(w, map[string]any{"redirect_url": nil})
}

// absSessionCount is how many sessions are live (tests).
func (s *Server) absSessionCount() int {
	a := s.auth()
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.sessions)
}
