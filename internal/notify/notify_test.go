package notify

// Every receiver here is local (httptest): no test sends anything to an
// outside host. No t.Parallel: database.DB is a package global.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stoutsolutions/alexandria-server/internal/database"
	"github.com/stoutsolutions/alexandria-server/internal/vault"
)

func newVault(t *testing.T) *vault.Vault {
	t.Helper()
	key := make([]byte, vault.KeySize)
	_, _ = rand.Read(key)
	v, err := vault.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func newDB(t *testing.T) {
	t.Helper()
	if err := database.Connect(filepath.Join(t.TempDir(), "notify_test.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
}

// receiver is a local TLS endpoint that records what it was sent.
type receiver struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []received
}

type received struct {
	path, ctype, body string
}

func newReceiver(t *testing.T, h http.HandlerFunc) *receiver {
	t.Helper()
	r := &receiver{}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, received{req.URL.Path, req.Header.Get("Content-Type"), string(body)})
		r.mu.Unlock()
		if h != nil {
			h(w, req)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

func (r *receiver) first() received {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.got[0]
}

// captureLog sends the log to a buffer for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

const secretTopic = "/alx-secret-topic-7f3a9c"

func newNotifier(t *testing.T, r *receiver, path string) *Notifier {
	t.Helper()
	newDB(t)
	n := New(newVault(t))
	n.SetTransport(r.srv.Client().Transport)
	if err := n.Set(r.srv.URL + path); err != nil {
		t.Fatalf("set: %v", err)
	}
	return n
}

func TestFiresOncePerItemNeverOnRepeat(t *testing.T) {
	r := newReceiver(t, nil)
	n := newNotifier(t, r, secretTopic)

	n.Notify("device-waiting", "link-1")
	n.Notify("device-waiting", "link-1") // the same item again: a re-poll
	n.Wait()
	n.Notify("device-waiting", "link-1")
	n.Wait()
	if got := r.count(); got != 1 {
		t.Fatalf("one item was sent %d times", got)
	}
	n.Notify("device-waiting", "link-2")
	n.Wait()
	if got := r.count(); got != 2 {
		t.Fatalf("a second item: %d sends, want 2", got)
	}
	first := r.first()
	if first.path != secretTopic || first.body != Messages["device-waiting"] ||
		!strings.HasPrefix(first.ctype, "text/plain") {
		t.Fatalf("sent %+v", first)
	}
	s := n.Status()
	if s.Delivered != 2 || s.Failed != 0 || s.Last == nil || !s.Last.OK {
		t.Fatalf("status %+v", s)
	}
}

func TestPayloadCarriesNothingButTheKindsLine(t *testing.T) {
	for kind, line := range Messages {
		for _, word := range []string{"code", "@", "http", "192.168", ".local"} {
			if strings.Contains(strings.ToLower(line), word) {
				t.Errorf("%s's line %q contains %q", kind, line, word)
			}
		}
	}
	if got := message("some-later-kind"); got != otherMessage {
		t.Fatalf("unknown kind: %q", got)
	}
}

func TestDiscordGetsJSONContent(t *testing.T) {
	r := newReceiver(t, nil)
	newDB(t)
	n := New(newVault(t))
	// A Discord webhook is told by its host and path. The local receiver
	// stands in for discord.com: the transport sends every request there.
	local, _ := url.Parse(r.srv.URL)
	base := r.srv.Client().Transport
	n.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.URL.Host = local.Host
		req.Host = local.Host
		return base.RoundTrip(req)
	}))
	if err := n.Set("https://discord.com/api/webhooks/123/abc-secret"); err != nil {
		t.Fatal(err)
	}
	if s := n.Status(); s.Format != "discord" || s.Host != "discord.com" {
		t.Fatalf("status %+v", s)
	}
	n.Notify("service-login-refused", "pa-1")
	n.Wait()
	got := r.first()
	var body map[string]string
	if err := json.Unmarshal([]byte(got.body), &body); err != nil || got.ctype != "application/json" {
		t.Fatalf("not JSON: %+v", got)
	}
	if len(body) != 1 || body["content"] != Messages["service-login-refused"] {
		t.Fatalf("body %v", body)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIsDiscord(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://discord.com/api/webhooks/1/x":            true,
		"https://discordapp.com/api/webhooks/1/x":         true,
		"https://ptb.discord.com/api/webhooks/1/x":        true,
		"https://discord.com/channels/1":                  false,
		"https://notdiscord.com/api/webhooks/1/x":         false,
		"https://discord.com.evil.example/api/webhooks/1": false,
		"https://ntfy.sh/topic":                           false,
	} {
		u, _ := url.Parse(raw)
		if IsDiscord(u) != want {
			t.Errorf("%s: want %v", raw, want)
		}
	}
}

func TestBadAddressesAreRefusedWithoutRepeatingThem(t *testing.T) {
	newDB(t)
	n := New(newVault(t))
	for raw, want := range map[string]error{
		"http://ntfy.example/secret-topic":  ErrNotHTTPS,
		"ftp://ntfy.example/secret-topic":   ErrNotHTTPS,
		"javascript:alert(1)":               ErrNotHTTPS,
		"file:///etc/passwd":                ErrNotHTTPS,
		"ntfy.example/secret-topic":         ErrBadURL,
		"":                                  ErrBadURL,
		"https://":                          ErrBadURL,
		"https://ntfy example/secret-topic": ErrBadURL,
		"https://ntfy.example:99999/secret": ErrBadURL,
		"https://ntfy.example/" + strings.Repeat("a", 3000): ErrTooLong,
	} {
		err := n.Set(raw)
		if err != want {
			t.Errorf("%q: got %v, want %v", raw, err, want)
			continue
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "ntfy") {
			t.Errorf("the refusal repeats the address: %v", err)
		}
	}
	if n.Status().Set {
		t.Fatal("a refused address was kept")
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	elsewhere := newReceiver(t, nil)
	r := newReceiver(t, func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, elsewhere.srv.URL+"/caught", http.StatusTemporaryRedirect)
	})
	n := newNotifier(t, r, secretTopic)
	d := n.Test(context.Background())
	if d.OK || !strings.Contains(d.Reason, "redirect") {
		t.Fatalf("delivery %+v", d)
	}
	if elsewhere.count() != 0 {
		t.Fatal("the redirect was followed")
	}
	if s := n.Status(); s.Failed != 1 || s.Last == nil || s.Last.OK {
		t.Fatalf("status %+v", s)
	}
}

func TestTheAddressNeverLeaksIntoStatusOrLogs(t *testing.T) {
	buf := captureLog(t)
	failing := newReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	n := newNotifier(t, failing, secretTopic)
	n.Notify("device-waiting", "link-x")
	n.Wait()
	d := n.Test(context.Background())

	// And an address nothing answers at: Go's own error text carries it.
	dead := httptest.NewTLSServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	if err := n.Set(deadURL + secretTopic); err != nil {
		t.Fatal(err)
	}
	d2 := n.Test(context.Background())
	if d2.OK || d2.Reason == "" {
		t.Fatalf("delivery to nothing: %+v", d2)
	}

	statusJSON, _ := json.Marshal(n.Status())
	for _, where := range []string{buf.String(), string(statusJSON), d.Reason, d2.Reason} {
		if strings.Contains(where, "alx-secret-topic") {
			t.Fatalf("the address leaked: %s", where)
		}
	}
	if !strings.Contains(buf.String(), "delivery failed") {
		t.Fatalf("the failure was not logged at all: %q", buf.String())
	}
	if n.Status().Failed != 3 {
		t.Fatalf("failed %d, want 3", n.Status().Failed)
	}
}

func TestRateCapDropsAndCounts(t *testing.T) {
	r := newReceiver(t, nil)
	n := newNotifier(t, r, secretTopic)
	for i := 0; i < MaxPerMinute+3; i++ {
		n.Notify("device-waiting", "link-"+string(rune('a'+i)))
	}
	n.Wait()
	if got := r.count(); got != MaxPerMinute {
		t.Fatalf("sent %d, want the cap %d", got, MaxPerMinute)
	}
	if s := n.Status(); s.Suppressed != 3 {
		t.Fatalf("suppressed %d, want 3", s.Suppressed)
	}
	// A minute on, the minute's room is back, and the hour still counts.
	start := time.Now()
	n.now = func() time.Time { return start.Add(61 * time.Second) }
	n.Notify("device-waiting", "link-later")
	n.Wait()
	if got := r.count(); got != MaxPerMinute+1 {
		t.Fatalf("after a minute: %d sends", got)
	}
}

func TestNothingSetSendsNothingAndRemembersNothing(t *testing.T) {
	r := newReceiver(t, nil)
	newDB(t)
	n := New(newVault(t))
	n.SetTransport(r.srv.Client().Transport)
	n.Notify("device-waiting", "link-1")
	n.Wait()
	if err := n.Set(r.srv.URL + secretTopic); err != nil {
		t.Fatal(err)
	}
	n.Notify("device-waiting", "link-1")
	n.Wait()
	if r.count() != 1 {
		t.Fatalf("sent %d, want 1 (the item, once the address was set)", r.count())
	}
	if err := n.Clear(); err != nil {
		t.Fatal(err)
	}
	n.Notify("device-waiting", "link-2")
	n.Wait()
	if s := n.Status(); s.Set || r.count() != 1 {
		t.Fatalf("after clearing: %+v, %d sends", s, r.count())
	}
}

func TestWithoutAVaultNothingIsKept(t *testing.T) {
	newDB(t)
	n := New(nil)
	if err := n.Set("https://ntfy.example/x"); err != ErrVaultOff {
		t.Fatalf("set: %v", err)
	}
	if s := n.Status(); s.Available || s.Set {
		t.Fatalf("status %+v", s)
	}
	n.Notify("device-waiting", "link-1") // must not panic
}

func TestSealedUnderAnotherKeyIsUnreadable(t *testing.T) {
	newDB(t)
	a := New(newVault(t))
	if err := a.Set("https://ntfy.example/x"); err != nil {
		t.Fatal(err)
	}
	b := New(newVault(t))
	if s := b.Status(); !s.Set || !s.Unreadable || s.Host != "" {
		t.Fatalf("status %+v", s)
	}
	// And the stored form is sealed, not the address.
	raw, _ := database.MetaGet(metaKey)
	if strings.Contains(raw, "ntfy") {
		t.Fatal("the address is stored in the clear")
	}
}
