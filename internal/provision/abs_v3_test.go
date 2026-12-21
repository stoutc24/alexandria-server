package provision

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// absV3Fake answers like Audiobookshelf 3.0: /login gives an accessToken,
// a refreshToken only with x-return-tokens: true, and no legacy token;
// the API takes only the access token; /logout ends the session the
// x-refresh-token names.
type absV3Fake struct {
	*fake
	mu      sync.Mutex
	logouts []string
	open    map[string]bool // refresh tokens of live sessions
	n       int
}

func newABSV3Fake(t *testing.T, users []map[string]any) (*absV3Fake, string) {
	f, srv := newFake(t)
	v := &absV3Fake{fake: f, open: map[string]bool{}}
	f.on("POST /login", func(w http.ResponseWriter, r *http.Request, body []byte) {
		var in map[string]string
		_ = json.Unmarshal(body, &in)
		if in["password"] == "" || strings.Contains(in["password"], "wrong") {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		v.mu.Lock()
		v.n++
		refresh := "refresh-" + string(rune('a'+v.n))
		v.open[refresh] = true
		v.mu.Unlock()
		user := map[string]any{"id": "u0", "username": in["username"], "accessToken": "access-v3", "refreshToken": nil}
		if r.Header.Get("x-return-tokens") == "true" {
			user["refreshToken"] = refresh
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"user": user, "userDefaultLibraryId": "lib1"})
	})
	f.on("POST /logout", func(w http.ResponseWriter, r *http.Request, _ []byte) {
		v.mu.Lock()
		rt := r.Header.Get("x-refresh-token")
		v.logouts = append(v.logouts, rt)
		delete(v.open, rt)
		v.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"redirect_url": nil})
	})
	api := func(h func(w http.ResponseWriter, r *http.Request, body []byte)) func(http.ResponseWriter, *http.Request, []byte) {
		return func(w http.ResponseWriter, r *http.Request, body []byte) {
			if r.Header.Get("Authorization") != "Bearer access-v3" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r, body)
		}
	}
	reply := func(v any) func(http.ResponseWriter, *http.Request, []byte) {
		return func(w http.ResponseWriter, _ *http.Request, _ []byte) { _ = json.NewEncoder(w).Encode(v) }
	}
	f.on("GET /api/users", api(reply(map[string]any{"users": users})))
	f.on("POST /api/users", api(reply(map[string]any{"user": map[string]any{"id": "new"}})))
	f.on("PATCH /api/users/u7", api(reply(map[string]any{"success": true})))
	f.on("DELETE /api/users/u9", api(reply(map[string]any{"success": true})))
	f.on("GET /api/libraries", api(reply(map[string]any{"libraries": []map[string]any{{"id": "lib1", "name": "Audiobooks"}}})))
	return v, srv.URL
}

func (v *absV3Fake) leftOpen() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.open)
}

func TestABSV3ProvisioningUsesTheAccessTokenAndLeavesNoSession(t *testing.T) {
	v, base := newABSV3Fake(t, []map[string]any{{"id": "u7", "username": "kate", "type": "user"}})
	admin := Admin{BaseURL: base, Username: "admin", Password: "admin-pass"}
	ctx := context.Background()

	res, err := Ensure(ctx, http.DefaultClient, "abs", admin, emily, false)
	if err != nil || res.Outcome != Created {
		t.Fatalf("create: %+v %v", res, err)
	}
	if res, err := Ensure(ctx, http.DefaultClient, "abs", admin, Person{Username: "kate", Password: "pw-123456"}, true); err != nil || res.Outcome != Reset {
		t.Fatalf("reset: %+v %v", res, err)
	}
	if _, err := Libraries(ctx, http.DefaultClient, "abs", admin); err != nil {
		t.Fatalf("libraries: %v", err)
	}
	if _, err := GetAccess(ctx, http.DefaultClient, "abs", admin, "kate"); err != nil {
		t.Fatalf("get access: %v", err)
	}
	logins := v.called("POST /login")
	if len(logins) != 4 {
		t.Fatalf("logins: %d", len(logins))
	}
	if v.leftOpen() != 0 {
		t.Fatalf("%d sessions left open; logouts %v", v.leftOpen(), v.logouts)
	}
	if len(v.logouts) != 4 {
		t.Fatalf("logouts %v", v.logouts)
	}
	for _, c := range v.called("POST /api/users") {
		if c.auth != "Bearer access-v3" {
			t.Fatalf("create sent %q", c.auth)
		}
	}
}

func TestABSV3SelfTestSignInsEndTheirSessions(t *testing.T) {
	v, base := newABSV3Fake(t, []map[string]any{
		{"id": "u9", "username": SelfTestPrefix + "old", "type": "user"},
		{"id": "u1", "username": "root", "type": "root"},
	})
	admin := Admin{BaseURL: base, Username: "admin", Password: "admin-pass"}
	p := absProvider{}
	removed, err := p.removeTestAccounts(context.Background(), http.DefaultClient, admin, SelfTestPrefix)
	if err != nil || len(removed) != 1 {
		t.Fatalf("removed %v %v", removed, err)
	}
	if err := p.signInAs(context.Background(), http.DefaultClient, base, SelfTestPrefix+"x", "pw"); err != nil {
		t.Fatal(err)
	}
	if v.leftOpen() != 0 || len(v.logouts) != 2 {
		t.Fatalf("open %d, logouts %v", v.leftOpen(), v.logouts)
	}
}

func TestABSV3WrongPasswordIsStillASignInError(t *testing.T) {
	_, base := newABSV3Fake(t, nil)
	_, err := Libraries(context.Background(), http.DefaultClient, "abs",
		Admin{BaseURL: base, Username: "admin", Password: "wrong"})
	var s *SignInError
	if !errors.As(err, &s) {
		t.Fatalf("got %v", err)
	}
}

// A server older than 2.26 answers only the legacy token: it is used, and
// there is no session to end, so no /logout is sent.
func TestABSOldServerOnlyTokenStillWorks(t *testing.T) {
	f, srv := newFake(t)
	f.json("POST /login", 200, map[string]any{"user": map[string]any{"token": "legacy-only"}})
	f.json("GET /api/libraries", 200, map[string]any{"libraries": []map[string]any{{"id": "l", "name": "Books"}}})
	list, err := Libraries(context.Background(), srv.Client(), "abs",
		Admin{BaseURL: srv.URL, Username: "admin", Password: "admin-pass"})
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	if got := f.called("GET /api/libraries")[0].auth; got != "Bearer legacy-only" {
		t.Fatalf("auth %q", got)
	}
	if n := len(f.called("POST /logout")); n != 0 {
		t.Fatalf("logout calls %d", n)
	}
}
