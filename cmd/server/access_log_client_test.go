package main

// The access log names the calling device by a short id of its token
// record (2026-12-04: a party log with no device in it could not say which
// device a refused report came from), and never carries the token.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/stoutsolutions/alexandria-server/internal/middleware"
)

func TestAccessLogClientNamesTheDeviceAndNeverTheToken(t *testing.T) {
	s := newTestServer(t)
	p := s.partyPerson("Host", "Host PC", false, false)

	// The key a device is shown for itself is its token record's id.
	r := s.expectStatus(http.StatusOK, "PUT", "/api/v1/nowplaying/", map[string]any{
		"source": "plex", "itemId": "plex:1", "title": "Song one", "isPlaying": true, "positionMs": 0,
	}, p.h())
	st, _ := r.body["state"].(map[string]any)
	key, _ := st["yourDeviceKey"].(string)
	if len(key) < 6 {
		t.Fatalf("no device key in the answer: %s", r.raw)
	}

	app := fiber.New()
	var signedIn, anonymous string
	app.Get("/signed-in", func(c *fiber.Ctx) error {
		c.Locals("deviceTokenID", key)
		signedIn = middleware.LogClient(c)
		return c.SendStatus(http.StatusNoContent)
	})
	app.Get("/anonymous", func(c *fiber.Ctx) error {
		anonymous = middleware.LogClient(c)
		return c.SendStatus(http.StatusNoContent)
	})
	for _, path := range []string{"/signed-in", "/anonymous"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if _, err := app.Test(req); err != nil {
			t.Fatal(err)
		}
	}
	if want := "d:" + key[:6]; signedIn != want {
		t.Fatalf("signed-in caller logged as %q, want %q", signedIn, want)
	}
	if anonymous != "-" {
		t.Fatalf("anonymous caller logged as %q, want -", anonymous)
	}
	if len(p.token) >= 6 && signedIn == "d:"+p.token[:6] {
		t.Fatal("the log name is the start of the token itself")
	}
}
