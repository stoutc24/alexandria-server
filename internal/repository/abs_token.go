package repository

// Audiobookshelf tokens kept as a "token" login (2026-12-20).
//
// Audiobookshelf 3.0 removed the legacy user token, which never expired,
// and accepts as a bearer only an access token (a JWT with type "access"
// and an exp, an hour long by default) or an API key made in its Settings
// (type "api", which lasts as long as the admin chose). A refresh token
// (type "refresh") is never a bearer, and it rotates on every use, so one
// handed to every device of a person would have them sign each other out.
//
// What a "token" login is therefore decides whether it keeps working:
//   - an API key, or anything that is not an Audiobookshelf JWT: kept as
//     it is, no remark;
//   - a legacy user token (signed with only userId and username, no type):
//     kept, since 2.x still takes it, with a warning that 3.0 does not;
//   - an access or a refresh token: refused when typed (it stops working
//     within the hour, or fights between devices), and flagged when one
//     was saved before this check.
//
// Only the payload is read, never the signature: this is advice about
// what the token is, not a check that it is genuine.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// ErrABSTokenExpires: an Audiobookshelf access or refresh token typed as
// a "token" login.
var ErrABSTokenExpires = errors.New("that is an Audiobookshelf sign-in token, which stops working within the hour " +
	"(or, a refresh token, signs other devices out); save their username and password instead, " +
	"or an API key made in Audiobookshelf's Settings")

// Service warnings (AccountService.Warning), for the admin's view.
const (
	// WarnABSLegacyToken: a legacy Audiobookshelf user token, which
	// Audiobookshelf 3.0 no longer accepts.
	WarnABSLegacyToken = "abs-legacy-token"
	// WarnABSExpiringToken: an access or refresh token saved before the
	// check; it has stopped working or soon will.
	WarnABSExpiringToken = "abs-expiring-token"
)

// absTokenKind is "legacy", "access", "refresh", "api", or "" for
// anything that is not an Audiobookshelf JWT.
func absTokenKind(token string) string {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims struct {
		UserID   string `json:"userId"`
		Username string `json:"username"`
		Type     string `json:"type"`
		KeyID    string `json:"keyId"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	switch claims.Type {
	case "access", "refresh", "api":
		return claims.Type
	case "":
		if claims.UserID != "" {
			return "legacy"
		}
	}
	return ""
}

// absTokenWarning is the warning for a kept Audiobookshelf "token" login,
// "" when there is none.
func absTokenWarning(serviceType, loginKind, token string) string {
	if serviceType != "abs" || loginKind != "token" || token == "" {
		return ""
	}
	switch absTokenKind(token) {
	case "legacy":
		return WarnABSLegacyToken
	case "access", "refresh":
		return WarnABSExpiringToken
	}
	return ""
}

// checkABSToken refuses a typed Audiobookshelf token that cannot last.
func checkABSToken(in ServiceInput) error {
	if in.Type != "abs" || in.LoginKind != "token" || in.Token == nil {
		return nil
	}
	switch absTokenKind(*in.Token) {
	case "access", "refresh":
		return ErrABSTokenExpires
	}
	return nil
}
