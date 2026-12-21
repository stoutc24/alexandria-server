package showcase

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// absAuthRig is the ABS dialect in one auth mode, on a clock the test moves.
type absAuthRig struct {
	t    *testing.T
	s    *Server
	srv  *httptest.Server
	mu   sync.Mutex
	now  time.Time
	book string
}

func newABSAuthRig(t *testing.T, mode string) *absAuthRig {
	t.Helper()
	cat := Build(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), nil)
	s := New(cat, "")
	s.log.SetOutput(io.Discard)
	s.ABSAuth = mode
	s.ABSAccessTTL = 30 * time.Second
	s.ABSRefreshGrace = 10 * time.Second
	g := &absAuthRig{t: t, s: s, now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	s.absAuth.now = func() time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.now }
	g.srv = httptest.NewServer(s.ABSHandler())
	t.Cleanup(g.srv.Close)
	if len(cat.Books) == 0 {
		t.Fatal("no books")
	}
	g.book = cat.Books[0].ID
	return g
}

func (g *absAuthRig) advance(d time.Duration) { g.mu.Lock(); g.now = g.now.Add(d); g.mu.Unlock() }

type absAnswer struct {
	status int
	body   map[string]any
	raw    string
	res    *http.Response
}

func (g *absAuthRig) do(method, path string, headers map[string]string, body string) absAnswer {
	g.t.Helper()
	req, _ := http.NewRequest(method, g.srv.URL+path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	a := absAnswer{status: res.StatusCode, raw: string(raw), res: res}
	_ = json.Unmarshal(raw, &a.body)
	return a
}

func (a absAnswer) user() map[string]any {
	u, _ := a.body["user"].(map[string]any)
	return u
}

func (g *absAuthRig) login(returnTokens bool) absAnswer {
	g.t.Helper()
	h := map[string]string{}
	if returnTokens {
		h["x-return-tokens"] = "true"
	}
	a := g.do("POST", "/login", h, `{"username":"sam","password":"pw"}`)
	if a.status != 200 {
		g.t.Fatalf("login: %d %s", a.status, a.raw)
	}
	return a
}

func (g *absAuthRig) me(bearer string) int {
	return g.do("GET", "/api/me", map[string]string{"Authorization": "Bearer " + bearer}, "").status
}

func TestABSAuthLegacyIsTodaysMock(t *testing.T) {
	g := newABSAuthRig(t, "")
	u := g.login(true).user()
	if u["token"] != "showcase-token" {
		t.Fatalf("token %v", u["token"])
	}
	if _, has := u["accessToken"]; has {
		t.Fatalf("legacy login carries accessToken: %v", u)
	}
	if st := g.do("GET", "/api/me", nil, "").status; st != 200 {
		t.Fatalf("legacy API without a token: %d", st)
	}
	// /auth/refresh did not exist before 2.26: it falls to the root page.
	if a := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": "x"}, ""); a.body != nil {
		t.Fatalf("legacy /auth/refresh answered JSON: %s", a.raw)
	}
}

func TestABSAuthBothGivesAllThreeAndHonoursTheHeader(t *testing.T) {
	g := newABSAuthRig(t, ABSAuthBoth)

	plain := g.login(false)
	u := plain.user()
	if u["token"] != "showcase-token" || u["accessToken"] == "" || u["refreshToken"] != nil {
		t.Fatalf("login without header: %v", u)
	}
	if !strings.Contains(plain.res.Header.Get("Set-Cookie"), "refresh_token=") {
		t.Fatal("no refresh_token cookie without the header")
	}
	if plain.body["userDefaultLibraryId"] != absLibrary || plain.body["serverSettings"] == nil {
		t.Fatalf("payload shape: %v", plain.body)
	}

	withHeader := g.login(true).user()
	access, _ := withHeader["accessToken"].(string)
	if refresh, _ := withHeader["refreshToken"].(string); refresh == "" || access == "" {
		t.Fatalf("login with header: %v", withHeader)
	}
	if g.me("showcase-token") != 200 || g.me(access) != 200 {
		t.Fatal("legacy or access token refused on 2.x")
	}
	g.advance(31 * time.Second)
	if g.me(access) != 401 {
		t.Fatal("expired access token accepted")
	}
	if g.me("showcase-token") != 200 {
		t.Fatal("legacy token stopped on 2.x")
	}
}

func TestABSAuthV3(t *testing.T) {
	g := newABSAuthRig(t, ABSAuthV3)

	if v := g.do("GET", "/status", nil, "").body["serverVersion"]; v != "3.0.0" {
		t.Fatalf("status version %v", v)
	}
	first := g.login(true).user()
	if _, has := first["token"]; has {
		t.Fatalf("v3 login carries the legacy token: %v", first)
	}
	access, _ := first["accessToken"].(string)
	refresh, _ := first["refreshToken"].(string)
	if access == "" || refresh == "" {
		t.Fatalf("tokens: %v", first)
	}

	// The gate: access tokens only, header or ?token=.
	if g.me(access) != 200 {
		t.Fatal("access token refused")
	}
	if st := g.do("GET", "/api/me?token="+access, nil, "").status; st != 200 {
		t.Fatalf("?token=access: %d", st)
	}
	for name, st := range map[string]int{
		"legacy bearer":   g.me("showcase-token"),
		"legacy ?token=":  g.do("GET", "/api/me?token=showcase-token", nil, "").status,
		"refresh bearer":  g.me(refresh),
		"no token":        g.do("GET", "/api/me", nil, "").status,
		"forged":          g.me(access[:len(access)-2] + "xx"),
		"stream no token": g.do("GET", "/api/items/"+g.book+"/file", nil, "").status,
	} {
		if st != 401 {
			t.Errorf("%s: %d, want 401", name, st)
		}
	}
	if st := g.do("GET", "/api/items/"+g.book+"/cover", nil, "").status; st != 200 {
		t.Fatalf("cover without a token: %d (ABS needs none)", st)
	}
	if u := g.do("GET", "/api/me", map[string]string{"Authorization": "Bearer " + access}, "").body; u["token"] != nil {
		t.Fatalf("/api/me carries the legacy token: %v", u["token"])
	}

	// Expiry, then refresh: a new pair, rotated.
	g.advance(31 * time.Second)
	if g.me(access) != 401 {
		t.Fatal("expired access token accepted")
	}
	r1 := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": refresh}, "")
	access2, _ := r1.user()["accessToken"].(string)
	refresh2, _ := r1.user()["refreshToken"].(string)
	if r1.status != 200 || access2 == "" || refresh2 == "" || refresh2 == refresh || access2 == access {
		t.Fatalf("refresh: %d %s", r1.status, r1.raw)
	}
	if r1.body["userDefaultLibraryId"] != absLibrary {
		t.Fatalf("refresh payload: %v", r1.body)
	}
	if g.me(access2) != 200 {
		t.Fatal("refreshed access token refused")
	}

	// The replaced refresh token, inside the grace window, answers the
	// pair already rotated; after it, 401.
	g.advance(5 * time.Second)
	retry := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": refresh}, "")
	if retry.status != 200 || retry.user()["refreshToken"] != refresh2 {
		t.Fatalf("grace retry: %d %s", retry.status, retry.raw)
	}
	if a, _ := retry.user()["accessToken"].(string); a == "" || g.me(a) != 200 {
		t.Fatal("grace retry gave no working access token")
	}
	g.advance(6 * time.Second)
	if late := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": refresh}, ""); late.status != 401 ||
		late.body["error"] != "Invalid refresh token" {
		t.Fatalf("after grace: %d %s", late.status, late.raw)
	}

	// Rotating again still works from the current token; an access token
	// is no refresh token; nothing at all is its own error.
	r2 := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": refresh2}, "")
	refresh3, _ := r2.user()["refreshToken"].(string)
	if r2.status != 200 || refresh3 == "" || refresh3 == refresh2 {
		t.Fatalf("second rotation: %d %s", r2.status, r2.raw)
	}
	if bad := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": access2}, ""); bad.status != 401 ||
		bad.body["error"] != "Invalid token type" {
		t.Fatalf("access as refresh: %d %s", bad.status, bad.raw)
	}
	if none := g.do("POST", "/auth/refresh", nil, ""); none.status != 401 || none.body["error"] != "No refresh token provided" {
		t.Fatalf("no token: %d %s", none.status, none.raw)
	}

	// Logout ends the session: its refresh token no longer refreshes.
	before := g.s.absSessionCount()
	if out := g.do("POST", "/logout", map[string]string{"x-refresh-token": refresh3}, ""); out.status != 200 ||
		out.raw == "" || out.body["redirect_url"] != nil {
		t.Fatalf("logout: %d %s", out.status, out.raw)
	}
	if g.s.absSessionCount() != before-1 {
		t.Fatalf("sessions %d → %d", before, g.s.absSessionCount())
	}
	if after := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": refresh3}, ""); after.status != 401 {
		t.Fatalf("refresh after logout: %d", after.status)
	}
}

// A cookie sign-in (no x-return-tokens) refreshes by cookie and is never
// handed its refresh token in the body.
func TestABSAuthV3CookieRefresh(t *testing.T) {
	g := newABSAuthRig(t, ABSAuthV3)
	a := g.login(false)
	var cookie *http.Cookie
	for _, c := range a.res.Cookies() {
		if c.Name == "refresh_token" {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly {
		t.Fatalf("cookie %+v", cookie)
	}
	r := g.do("POST", "/auth/refresh", map[string]string{"Cookie": "refresh_token=" + cookie.Value}, "")
	if r.status != 200 || r.user()["refreshToken"] != nil || r.user()["accessToken"] == "" {
		t.Fatalf("cookie refresh: %d %s", r.status, r.raw)
	}
}

// The refresh token itself expires: refused, and its session goes.
func TestABSAuthV3RefreshTokenExpires(t *testing.T) {
	g := newABSAuthRig(t, ABSAuthV3)
	g.s.ABSRefreshTTL = time.Minute
	refresh, _ := g.login(true).user()["refreshToken"].(string)
	g.advance(61 * time.Second)
	r := g.do("POST", "/auth/refresh", map[string]string{"x-refresh-token": refresh}, "")
	if r.status != 401 || r.body["error"] != "Refresh token expired" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if n := g.s.absSessionCount(); n != 0 {
		t.Fatalf("sessions left %d", n)
	}
}

func TestValidABSAuth(t *testing.T) {
	for _, m := range []string{"", "legacy", "both", "v3"} {
		if !ValidABSAuth(m) {
			t.Errorf("%q refused", m)
		}
	}
	if ValidABSAuth("v4") {
		t.Error("v4 accepted")
	}
}
