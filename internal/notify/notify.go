// Package notify tells the admin, at an address they choose, that
// something waits for them (owner, 2026-12-02: "a webhook (ntfy, Discord
// and similar)", so the admin hears of a device waiting for approval while
// no app is open).
//
// This is an outbound connection, the second kind this server makes (the
// first is internal/provision, to the household's own servers). It is kept
// as narrow as the job allows:
//
//   - one address, set by an admin, kept sealed with the secrets key like
//     every other secret here. A ntfy topic or a Discord webhook address IS
//     the credential: whoever has it can post to it. So it is write-only:
//     the API answers whether one is set and its host, never the address,
//     and no log line or error message ever carries it;
//   - https only, no redirects followed, a five-second wait;
//   - one POST per new pending item (an item seen before is never sent
//     again, so a device polling its code does not re-fire), at most
//     MaxPerMinute a minute and MaxPerHour an hour, the rest counted and
//     dropped;
//   - a fixed line per kind and nothing else: no names, no device labels,
//     no addresses, no codes. The admin opens Server Admin for the rest;
//   - it never blocks or fails the request that caused it: delivery runs
//     on its own goroutine and only its outcome is kept (in memory), for
//     Server Admin's "last delivery failed".
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stoutsolutions/alexandria-server/internal/database"
	"github.com/stoutsolutions/alexandria-server/internal/vault"
)

const (
	// MaxPerMinute and MaxPerHour cap what is sent, whatever causes it:
	// asking for a link code needs no sign-in, so without a cap a stranger
	// could make this server flood the admin's phone.
	MaxPerMinute = 5
	MaxPerHour   = 30
	// Timeout is the whole wait for one delivery.
	Timeout = 5 * time.Second
	// maxURL is the longest address kept.
	maxURL = 2048
	// metaKey is where the sealed address is kept (database.MetaSet), and
	// sealAD what it is sealed to, so a value copied from another secret's
	// row will not open here.
	metaKey = "notify.webhook"
	sealAD  = "notify-webhook"
	// forgetAfter is how long an item's id is remembered as sent.
	forgetAfter = 48 * time.Hour
)

// The refusals of an address. None of them repeats the address.
var (
	ErrVaultOff = errors.New("this server has no secrets key, so it cannot keep a notification address")
	ErrBadURL   = errors.New("that is not a web address")
	ErrNotHTTPS = errors.New("the address must start with https://")
	ErrTooLong  = errors.New("that address is too long")
	ErrNotSet   = errors.New("no notification address is set")
)

// Messages is the one line sent for each kind. Generic on purpose: the
// address may be a public ntfy topic, so nothing here may say who or what.
var Messages = map[string]string{
	"device-waiting":        "Alexandria: a device is waiting for approval",
	"service-login-refused": "Alexandria: a saved service login was refused and needs an admin",
	"test":                  "Alexandria: test notification. Notifications are working.",
}

const otherMessage = "Alexandria: something is waiting for an admin"

// Delivery is the outcome of one send. Reason is a fixed phrase, never an
// error's text (Go's errors for a request carry its address).
type Delivery struct {
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
	Reason string    `json:"reason,omitempty"`
}

// Status is what the API shows of the setting: never the address.
type Status struct {
	// Available: this server can keep an address (it has a secrets key).
	Available bool `json:"available"`
	Set       bool `json:"set"`
	// Host is the address's host name, so the admin can tell which
	// service it goes to; the path, which holds the secret, is not shown.
	Host string `json:"host,omitempty"`
	// Format is "discord" for a Discord webhook (sent as {"content": …}),
	// "text" for everything else (a plain-text body, which ntfy shows).
	Format string `json:"format,omitempty"`
	// Unreadable: an address is kept but was sealed under a secrets key
	// this server no longer has. Set a new one.
	Unreadable bool      `json:"unreadable,omitempty"`
	Delivered  int64     `json:"delivered"`
	Failed     int64     `json:"failed"`
	Suppressed int64     `json:"suppressed"`
	Last       *Delivery `json:"lastDelivery,omitempty"`
	// Limits, so a client can explain a suppressed count.
	MaxPerMinute int `json:"maxPerMinute"`
	MaxPerHour   int `json:"maxPerHour"`
}

// Notifier sends the notifications. Safe for concurrent use.
type Notifier struct {
	vault  *vault.Vault
	client *http.Client
	now    func() time.Time

	mu         sync.Mutex
	fired      map[string]time.Time
	sent       []time.Time
	delivered  int64
	failed     int64
	suppressed int64
	last       *Delivery

	wg sync.WaitGroup
}

// New makes a notifier; v may be nil (no secrets key), and then nothing
// can be set or sent.
func New(v *vault.Vault) *Notifier {
	return &Notifier{
		vault: v,
		client: &http.Client{
			Timeout: Timeout,
			// Never follow: the address the admin set is the only one this
			// server posts to. A 3xx is a failed delivery.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now:   time.Now,
		fired: map[string]time.Time{},
	}
}

// SetTransport replaces how requests are made (tests: a local TLS
// receiver's client). The timeout and the redirect rule stay.
func (n *Notifier) SetTransport(rt http.RoundTripper) {
	n.client.Transport = rt
}

// Available reports whether an address can be kept at all.
func (n *Notifier) Available() bool { return n.vault != nil }

// ValidateURL checks an address without repeating it in any refusal.
func ValidateURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrBadURL
	}
	if len(raw) > maxURL {
		return nil, ErrTooLong
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return nil, ErrBadURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		if err == nil && !strings.EqualFold(u.Scheme, "https") && u.Scheme != "" {
			return nil, ErrNotHTTPS
		}
		return nil, ErrBadURL
	}
	// https only. This server has no rule allowing plain http for a
	// private address elsewhere, so none is invented here: a topic sent
	// in the clear across any network could be read and reused.
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, ErrNotHTTPS
	}
	if port := u.Port(); port != "" {
		if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
			return nil, ErrBadURL
		}
	}
	u.Fragment = ""
	u.RawFragment = ""
	return u, nil
}

// IsDiscord reports whether u is a Discord webhook, which takes JSON.
func IsDiscord(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	discord := host == "discord.com" || host == "discordapp.com" ||
		strings.HasSuffix(host, ".discord.com") || strings.HasSuffix(host, ".discordapp.com")
	return discord && strings.HasPrefix(u.EscapedPath(), "/api/webhooks/")
}

// Set keeps a new address, replacing any other.
func (n *Notifier) Set(raw string) error {
	if n.vault == nil {
		return ErrVaultOff
	}
	u, err := ValidateURL(raw)
	if err != nil {
		return err
	}
	sealed, err := n.vault.Seal([]byte(u.String()), sealAD)
	if err != nil {
		return errors.New("could not seal the address")
	}
	if err := database.MetaSet(metaKey, sealed); err != nil {
		return errors.New("could not save the address")
	}
	n.mu.Lock()
	n.last = nil
	n.mu.Unlock()
	return nil
}

// Clear forgets the address.
func (n *Notifier) Clear() error {
	if err := database.MetaSet(metaKey, ""); err != nil {
		return errors.New("could not clear the address")
	}
	n.mu.Lock()
	n.last = nil
	n.mu.Unlock()
	return nil
}

// address opens the kept address: nil, nil when none is set.
func (n *Notifier) address() (*url.URL, error) {
	sealed, err := database.MetaGet(metaKey)
	if err != nil {
		return nil, errors.New("could not read the address")
	}
	if sealed == "" {
		return nil, nil
	}
	if n.vault == nil {
		return nil, ErrVaultOff
	}
	plain, err := n.vault.Open(sealed, sealAD)
	if err != nil {
		return nil, vault.ErrOpenFailed
	}
	u, err := ValidateURL(string(plain))
	if err != nil {
		return nil, err
	}
	return u, nil
}

// Status is the setting as the API shows it.
func (n *Notifier) Status() Status {
	s := Status{Available: n.vault != nil, MaxPerMinute: MaxPerMinute, MaxPerHour: MaxPerHour}
	sealed, _ := database.MetaGet(metaKey)
	if sealed != "" {
		s.Set = true
		if u, err := n.address(); err == nil && u != nil {
			s.Host = u.Hostname()
			s.Format = "text"
			if IsDiscord(u) {
				s.Format = "discord"
			}
		} else {
			s.Unreadable = true
		}
	}
	n.mu.Lock()
	s.Delivered, s.Failed, s.Suppressed = n.delivered, n.failed, n.suppressed
	if n.last != nil {
		last := *n.last
		s.Last = &last
	}
	n.mu.Unlock()
	return s
}

// allow spends one send from the rate cap; false when the cap is reached.
// Called with n.mu held.
func (n *Notifier) allow(now time.Time) bool {
	kept := n.sent[:0]
	for _, t := range n.sent {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	n.sent = kept
	lastMinute := 0
	for _, t := range n.sent {
		if now.Sub(t) < time.Minute {
			lastMinute++
		}
	}
	if lastMinute >= MaxPerMinute || len(n.sent) >= MaxPerHour {
		return false
	}
	n.sent = append(n.sent, now)
	return true
}

// Notify sends kind's line once for the item id, in the background. A
// second call with the same id sends nothing. It never blocks on the
// network and never fails its caller.
func (n *Notifier) Notify(kind, id string) {
	if n == nil || n.vault == nil {
		return
	}
	now := n.now()
	n.mu.Lock()
	for k, t := range n.fired {
		if now.Sub(t) > forgetAfter {
			delete(n.fired, k)
		}
	}
	if _, seen := n.fired[id]; seen {
		n.mu.Unlock()
		return
	}
	n.mu.Unlock()

	u, err := n.address()
	if err != nil || u == nil {
		// Nothing set (or unreadable): nothing to send, and nothing
		// remembered, so an address set in a moment still hears of the
		// next item.
		return
	}

	n.mu.Lock()
	if _, seen := n.fired[id]; seen {
		n.mu.Unlock()
		return
	}
	n.fired[id] = now
	if !n.allow(now) {
		n.suppressed++
		n.mu.Unlock()
		log.Printf("notify: not sent, %d a minute / %d an hour reached", MaxPerMinute, MaxPerHour)
		return
	}
	n.mu.Unlock()

	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), Timeout)
		defer cancel()
		n.record(n.post(ctx, u, message(kind)))
	}()
}

// Test sends the test line now and answers how it went. It counts toward
// the rate cap like any other send.
func (n *Notifier) Test(ctx context.Context) Delivery {
	if n.vault == nil {
		return Delivery{At: n.now().UTC(), Reason: "this server has no secrets key"}
	}
	u, err := n.address()
	if err != nil {
		return Delivery{At: n.now().UTC(), Reason: "the saved address cannot be read; set it again"}
	}
	if u == nil {
		return Delivery{At: n.now().UTC(), Reason: "no address is set"}
	}
	n.mu.Lock()
	ok := n.allow(n.now())
	if !ok {
		n.suppressed++
	}
	n.mu.Unlock()
	if !ok {
		return Delivery{At: n.now().UTC(), Reason: "too many notifications just now; try again in a minute"}
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	d := n.post(ctx, u, message("test"))
	n.record(d)
	return d
}

// Wait blocks until every delivery started so far has finished (tests).
func (n *Notifier) Wait() { n.wg.Wait() }

func message(kind string) string {
	if m, ok := Messages[kind]; ok {
		return m
	}
	return otherMessage
}

func (n *Notifier) record(d Delivery) {
	n.mu.Lock()
	if d.OK {
		n.delivered++
	} else {
		n.failed++
	}
	n.last = &d
	n.mu.Unlock()
	if !d.OK {
		// The reason only: never the address, never the error's text.
		log.Printf("notify: delivery failed (%s)", d.Reason)
	}
}

// post sends one line to u. Every failure becomes a fixed phrase.
func (n *Notifier) post(ctx context.Context, u *url.URL, line string) Delivery {
	at := n.now().UTC()
	var body []byte
	ctype := "text/plain; charset=utf-8"
	if IsDiscord(u) {
		body, _ = json.Marshal(map[string]string{"content": line})
		ctype = "application/json"
	} else {
		body = []byte(line)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return Delivery{At: at, Reason: "the address could not be used"}
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("User-Agent", "Alexandria-Server")
	resp, err := n.client.Do(req)
	if err != nil {
		return Delivery{At: at, Reason: failureReason(err)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return Delivery{At: at, OK: true}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return Delivery{At: at, Reason: "the address redirected elsewhere; redirects are not followed"}
	default:
		return Delivery{At: at, Reason: "the address answered " + strconv.Itoa(resp.StatusCode)}
	}
}

// failureReason names a request failure without its text, which carries
// the address.
func failureReason(err error) string {
	var nerr net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &nerr) && nerr.Timeout():
		return "no answer in time"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "the address's host was not found"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "certificate") || strings.Contains(msg, "x509") || strings.Contains(msg, "tls"):
		return "the address's certificate was not accepted"
	case strings.Contains(msg, "connection refused"):
		return "the address refused the connection"
	default:
		return "could not reach the address"
	}
}
