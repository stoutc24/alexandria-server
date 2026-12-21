package repository

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stoutsolutions/alexandria-server/internal/database"
)

// absJWT is a token shaped like Audiobookshelf's: only the payload counts.
func absJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + enc(b) + ".c2ln"
}

func TestABSTokenKinds(t *testing.T) {
	cases := map[string]string{
		absJWT(t, map[string]any{"userId": "u1", "username": "sam", "iat": 1}):                    "legacy",
		absJWT(t, map[string]any{"userId": "u1", "username": "sam", "type": "access", "exp": 2}):  "access",
		absJWT(t, map[string]any{"userId": "u1", "username": "sam", "type": "refresh", "exp": 2}): "refresh",
		absJWT(t, map[string]any{"userId": "u1", "keyId": "k1", "name": "phone", "type": "api"}):  "api",
		absJWT(t, map[string]any{"sub": "someone"}):                                               "",
		"not-a-jwt": "",
		"a.%%%.c":   "",
		" " + absJWT(t, map[string]any{"userId": "u1", "username": "sam", "type": "access", "exp": 2}) + "\n": "access",
	}
	for tok, want := range cases {
		if got := absTokenKind(tok); got != want {
			t.Errorf("absTokenKind(%q) = %q, want %q", tok, got, want)
		}
	}
}

func TestABSShortLivedTokenIsRefusedAndALegacyOneWarned(t *testing.T) {
	acc, profiles := newAccountsDB(t, true)
	sam, _ := profiles.Create("Sam")
	now := time.Now()
	add := func(tok string) (*AccountService, error) {
		return acc.AddService(sam.ID, ServiceInput{Type: "abs", BaseURL: "https://abs.example",
			LoginKind: "token", Token: str(tok)}, now)
	}

	for _, typ := range []string{"access", "refresh"} {
		_, err := add(absJWT(t, map[string]any{"userId": "u1", "username": "sam", "type": typ, "exp": 9}))
		if !errors.Is(err, ErrABSTokenExpires) {
			t.Fatalf("%s token: %v, want ErrABSTokenExpires", typ, err)
		}
	}

	legacy, err := add(absJWT(t, map[string]any{"userId": "u1", "username": "sam"}))
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Warning != WarnABSLegacyToken {
		t.Fatalf("legacy warning %q", legacy.Warning)
	}
	key, err := add(absJWT(t, map[string]any{"userId": "u1", "keyId": "k", "type": "api"}))
	if err != nil || key.Warning != "" {
		t.Fatalf("api key: %+v %v", key, err)
	}

	// An edit that types an access token is refused too; one that leaves
	// the token alone (a new name) goes through with the warning kept.
	if _, err := acc.UpdateService(sam.ID, legacy.ID, ServiceInput{
		Token: str(absJWT(t, map[string]any{"userId": "u1", "type": "access", "exp": 9}))}, now); !errors.Is(err, ErrABSTokenExpires) {
		t.Fatalf("edit with access token: %v", err)
	}
	renamed, err := acc.UpdateService(sam.ID, legacy.ID, ServiceInput{Name: "Books"}, now)
	if err != nil || renamed.Warning != WarnABSLegacyToken {
		t.Fatalf("rename: %+v %v", renamed, err)
	}

	// Another service's token, and an ABS password login, are not looked at.
	jf, err := acc.AddService(sam.ID, ServiceInput{Type: "jellyfin", BaseURL: "https://jf.example",
		LoginKind: "token", Token: str(absJWT(t, map[string]any{"userId": "u1", "type": "access", "exp": 9}))}, now)
	if err != nil || jf.Warning != "" {
		t.Fatalf("jellyfin token: %+v %v", jf, err)
	}
	pw, err := acc.AddService(sam.ID, ServiceInput{Type: "abs", BaseURL: "https://abs2.example",
		LoginKind: "password", Username: str("sam"), Password: str("secret-1")}, now)
	if err != nil || pw.Warning != "" {
		t.Fatalf("abs password: %+v %v", pw, err)
	}

	// A device still gets exactly what was saved.
	list, err := acc.ListServices(sam.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list {
		if s.ID == pw.ID && (s.Credentials.Username != "sam" || s.Credentials.Password != "secret-1" || s.Credentials.Token != "") {
			t.Fatalf("device credentials: %+v", s.Credentials)
		}
	}
}

// One saved before the check (written straight to the store) is flagged.
func TestABSExpiringTokenSavedEarlierIsFlagged(t *testing.T) {
	acc, profiles := newAccountsDB(t, true)
	sam, _ := profiles.Create("Sam")
	now := time.Now()
	s, err := acc.AddService(sam.ID, ServiceInput{Type: "abs", BaseURL: "https://abs.example",
		LoginKind: "token", Token: str("placeholder")}, now)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := acc.sealCredentials(sam.ID, s.ID, ServiceCredentials{
		Token: absJWT(t, map[string]any{"userId": "u1", "type": "access", "exp": 9})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`UPDATE account_services SET credentials = ? WHERE id = ?`, sealed, s.ID); err != nil {
		t.Fatal(err)
	}
	got, err := acc.service(sam.ID, s.ID)
	if err != nil || got.Warning != WarnABSExpiringToken {
		t.Fatalf("%+v %v", got, err)
	}
}
