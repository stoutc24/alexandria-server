package main

// Pending actions and the admin's notification address against the real
// route table (2026-12-02). Every webhook receiver is a local httptest TLS
// server: nothing is sent to an outside host. No t.Parallel: database.DB
// is a package global (see app_test.go).

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stoutsolutions/alexandria-server/internal/config"
	"github.com/stoutsolutions/alexandria-server/internal/database"
	"github.com/stoutsolutions/alexandria-server/internal/notify"
)

const (
	pendingPath      = "/api/v1/admin/pending-actions"
	pendingCountPath = "/api/v1/admin/pending-actions/count"
	notifyPath       = "/api/v1/admin/notify"
	notifyTestPath   = "/api/v1/admin/notify/test"
	refusedPath      = "/api/v1/accounts/services/refused"
	signedInPath     = "/api/v1/accounts/services/signed-in"
	// hookSecret is the part of the address that is the credential.
	hookSecret = "/hook-secret-topic-91c2"
)

// hookReceiver is a local TLS webhook that records each body it gets.
type hookReceiver struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []string
}

func newHookReceiver(t *testing.T) *hookReceiver {
	t.Helper()
	h := &hookReceiver{}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, r.URL.Path+" "+string(b))
		h.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hookReceiver) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string{}, h.bodies...)
}

// newNotifyServer is newTestServer that also keeps the notifier, pointed
// at the receiver's TLS client.
func newNotifyServer(t *testing.T, hook *hookReceiver, mutate ...func(*config.Config)) (*testServer, *notify.Notifier) {
	t.Helper()
	s := newTestServer(t, mutate...)
	app, n := buildAppWithNotifier(s.cfg)
	s.app = app
	if hook != nil {
		n.SetTransport(hook.srv.Client().Transport)
	}
	return s, n
}

func pendingItems(t *testing.T, r response) []map[string]any {
	t.Helper()
	list, _ := r.body["items"].([]any)
	out := []map[string]any{}
	for _, it := range list {
		out = append(out, it.(map[string]any))
	}
	return out
}

func TestPendingActionsListAWaitingDeviceUntilApproved(t *testing.T) {
	s := newTestServer(t)
	admin := bearer(testAPIToken)

	r := s.expectStatus(http.StatusOK, "GET", pendingCountPath, nil, admin)
	if r.body["count"] != float64(0) || r.str("revision") != "" {
		t.Fatalf("empty: %s", r)
	}

	code, claimSecret := s.linkRequest("Living room TV")
	r = s.expectStatus(http.StatusOK, "GET", pendingPath, nil, admin)
	items := pendingItems(t, r)
	if len(items) != 1 || items[0]["kind"] != "device-waiting" || items[0]["code"] != code ||
		items[0]["deviceLabel"] != "Living room TV" || items[0]["createdAt"] == nil ||
		!strings.HasPrefix(items[0]["id"].(string), "link-") {
		t.Fatalf("list: %s", r)
	}
	rev := r.str("revision")
	if rev == "" {
		t.Fatal("no revision")
	}
	c := s.expectStatus(http.StatusOK, "GET", pendingCountPath, nil, admin)
	if c.body["count"] != float64(1) || c.str("revision") != rev ||
		c.body["kinds"].(map[string]any)["device-waiting"] != float64(1) {
		t.Fatalf("count: %s", c)
	}
	// Polling the claim changes nothing.
	s.expectStatus(http.StatusAccepted, "POST", "/api/v1/link/claim",
		map[string]string{"claimSecret": claimSecret}, nil)
	u := s.expectStatus(http.StatusOK, "GET", pendingPath+"?since="+rev, nil, admin)
	if u.body["unchanged"] != true || u.body["items"] != nil {
		t.Fatalf("since: %s", u)
	}

	s.expectStatus(http.StatusOK, "POST", approvePath,
		map[string]string{"code": code, "name": "Someone new"}, admin)
	r = s.expectStatus(http.StatusOK, "GET", pendingPath+"?since="+rev, nil, admin)
	if len(pendingItems(t, r)) != 0 || r.body["count"] != float64(0) {
		t.Fatalf("after approval: %s", r)
	}
}

func TestPendingActionsAreForAdminsAlone(t *testing.T) {
	s := newTestServer(t)
	dev := s.linkedDevice("A person", "their phone")
	for _, path := range []string{pendingPath, pendingCountPath, notifyPath} {
		s.expectStatus(http.StatusUnauthorized, "GET", path, nil, nil)
		s.expectStatus(http.StatusUnauthorized, "GET", path, nil, dev)
	}
	s.expectStatus(http.StatusUnauthorized, "PUT", notifyPath, map[string]string{"url": "https://x.example/y"}, dev)
	s.expectStatus(http.StatusUnauthorized, "POST", notifyTestPath, nil, dev)
}

func TestNotifyAddressIsWriteOnlyAndFiresOncePerDevice(t *testing.T) {
	logs := captureServerLog(t)
	hook := newHookReceiver(t)
	s, n := newNotifyServer(t, hook, withSecretsKey)
	admin := bearer(testAPIToken)
	secretURL := hook.srv.URL + hookSecret

	r := s.expectStatus(http.StatusOK, "GET", notifyPath, nil, admin)
	if r.body["available"] != true || r.body["set"] != false {
		t.Fatalf("before: %s", r)
	}
	// Plain http is refused, and the refusal does not repeat the address.
	r = s.expectStatus(http.StatusBadRequest, "PUT", notifyPath,
		map[string]string{"url": "http://ntfy.example" + hookSecret}, admin)
	if r.str("reason") != "bad-url" || strings.Contains(string(r.raw), "hook-secret") {
		t.Fatalf("the refusal repeats the address: %s", r)
	}

	r = s.expectStatus(http.StatusOK, "PUT", notifyPath, map[string]string{"url": secretURL}, admin)
	if r.body["set"] != true || r.str("host") != "127.0.0.1" || r.str("format") != "text" {
		t.Fatalf("set: %s", r)
	}
	for _, raw := range [][]byte{r.raw, s.expectStatus(http.StatusOK, "GET", notifyPath, nil, admin).raw} {
		if strings.Contains(string(raw), "hook-secret") || strings.Contains(string(raw), hook.srv.URL) {
			t.Fatalf("the address came back: %s", raw)
		}
	}

	// A device asks for a code and polls: told once.
	_, claimSecret := s.linkRequest("New tablet")
	for i := 0; i < 3; i++ {
		s.expectStatus(http.StatusAccepted, "POST", "/api/v1/link/claim",
			map[string]string{"claimSecret": claimSecret}, nil)
	}
	n.Wait()
	got := hook.got()
	if len(got) != 1 || got[0] != hookSecret+" "+notify.Messages["device-waiting"] {
		t.Fatalf("deliveries: %q", got)
	}
	// Nothing of the device in the payload.
	if strings.Contains(got[0], "tablet") {
		t.Fatalf("the payload names the device: %q", got[0])
	}

	// A second device: a second line.
	s.linkRequest("Another device")
	n.Wait()
	if len(hook.got()) != 2 {
		t.Fatalf("second device: %q", hook.got())
	}

	// The test send.
	r = s.expectStatus(http.StatusOK, "POST", notifyTestPath, nil, admin)
	d, _ := r.body["delivery"].(map[string]any)
	if d["ok"] != true || len(hook.got()) != 3 {
		t.Fatalf("test: %s / %q", r, hook.got())
	}
	st, _ := r.body["status"].(map[string]any)
	if st["delivered"] != float64(3) {
		t.Fatalf("status after test: %s", r)
	}

	// Cleared: nothing more is sent, and the test says so.
	r = s.expectStatus(http.StatusOK, "DELETE", notifyPath, nil, admin)
	if r.body["set"] != false {
		t.Fatalf("clear: %s", r)
	}
	s.refused(http.StatusConflict, "not-set", "POST", notifyTestPath, nil, admin)
	s.linkRequest("Third device")
	n.Wait()
	if len(hook.got()) != 3 {
		t.Fatalf("after clearing: %q", hook.got())
	}

	// The stored form is sealed, and no log line carries the address.
	var stored string
	_ = database.DB.QueryRow(`SELECT value FROM meta WHERE key = 'notify.webhook'`).Scan(&stored)
	if strings.Contains(stored, "hook-secret") {
		t.Fatal("stored in the clear")
	}
	if strings.Contains(logs.String(), "hook-secret") {
		t.Fatalf("the address is in the log:\n%s", logs.String())
	}
}

func TestNotifyWithoutASecretsKey(t *testing.T) {
	s, _ := newNotifyServer(t, nil)
	admin := bearer(testAPIToken)
	r := s.expectStatus(http.StatusOK, "GET", notifyPath, nil, admin)
	if r.body["available"] != false {
		t.Fatalf("status: %s", r)
	}
	s.refused(http.StatusServiceUnavailable, "secrets-key-missing", "PUT", notifyPath,
		map[string]string{"url": "https://ntfy.example/x"}, admin)
	s.refused(http.StatusServiceUnavailable, "secrets-key-missing", "POST", notifyTestPath, nil, admin)
}

func TestRefusedServiceLoginWaitsForTheAdminUntilItWorksAgain(t *testing.T) {
	hook := newHookReceiver(t)
	s, n := newNotifyServer(t, hook, withSecretsKey)
	admin := bearer(testAPIToken)
	s.expectStatus(http.StatusOK, "PUT", notifyPath, map[string]string{"url": hook.srv.URL + hookSecret}, admin)

	profileID, _ := setUpSam(t, s)
	d := newTestDevice(t)
	claim := linkByCode(t, s, profileID, &d)
	n.Wait()
	before := len(hook.got()) // the link request's own line
	dev := bearer(claim.str("token"))

	svc := s.expectStatus(http.StatusOK, "GET", "/api/v1/admin/profiles/"+profileID+"/services", nil, admin)
	var absID string
	for _, it := range svc.body["services"].([]any) {
		m := it.(map[string]any)
		if m["type"] == "abs" {
			absID = m["id"].(string)
		}
	}
	if absID == "" {
		t.Fatalf("no abs service: %s", svc)
	}

	// Only the service id; the person's own service; their device only.
	s.expectStatus(http.StatusUnauthorized, "POST", refusedPath, map[string]string{"serviceId": absID}, nil)
	s.expectStatus(http.StatusUnauthorized, "POST", refusedPath, map[string]string{"serviceId": absID}, admin)
	s.refused(http.StatusBadRequest, "bad-request", "POST", refusedPath, map[string]string{}, dev)
	s.refused(http.StatusNotFound, "service-not-found", "POST", refusedPath, map[string]string{"serviceId": "not-theirs"}, dev)
	other := s.linkedDevice("Someone else", "their phone")
	s.refused(http.StatusNotFound, "service-not-found", "POST", refusedPath, map[string]string{"serviceId": absID}, other)

	r := s.expectStatus(http.StatusOK, "POST", refusedPath, map[string]string{"serviceId": absID}, dev)
	if r.body["new"] != true {
		t.Fatalf("report: %s", r)
	}
	r = s.expectStatus(http.StatusOK, "POST", refusedPath, map[string]string{"serviceId": absID}, dev)
	if r.body["new"] != false {
		t.Fatalf("second report: %s", r)
	}
	n.Wait()
	got := hook.got()
	// The link requests' own lines (this device's and the other's), then
	// one for the refused login, however often it was reported.
	if len(got) != before+2 || got[len(got)-1] != hookSecret+" "+notify.Messages["service-login-refused"] {
		t.Fatalf("deliveries: %q", got)
	}

	list := pendingItems(t, s.expectStatus(http.StatusOK, "GET", pendingPath, nil, admin))
	if len(list) != 1 || list[0]["kind"] != "service-login-refused" || list[0]["serviceId"] != absID ||
		list[0]["serviceType"] != "abs" || list[0]["profileId"] != profileID ||
		list[0]["profileName"] != "Sam Rivera" {
		t.Fatalf("list: %v", list)
	}

	// Works again: cleared.
	s.expectStatus(http.StatusOK, "POST", signedInPath, map[string]string{"serviceId": absID}, dev)
	if c := s.expectStatus(http.StatusOK, "GET", pendingCountPath, nil, admin); c.body["count"] != float64(0) {
		t.Fatalf("after signed-in: %s", c)
	}

	// Refused again, then the admin edits the service: cleared, and the
	// next refusal is told again.
	s.expectStatus(http.StatusOK, "POST", refusedPath, map[string]string{"serviceId": absID}, dev)
	s.expectStatus(http.StatusOK, "PATCH", "/api/v1/admin/profiles/"+profileID+"/services/"+absID,
		map[string]any{"password": "a new one"}, admin)
	if c := s.expectStatus(http.StatusOK, "GET", pendingCountPath, nil, admin); c.body["count"] != float64(0) {
		t.Fatalf("after the admin's edit: %s", c)
	}
	// And removed with the service.
	s.expectStatus(http.StatusOK, "POST", refusedPath, map[string]string{"serviceId": absID}, dev)
	s.expectStatus(http.StatusOK, "DELETE", "/api/v1/admin/profiles/"+profileID+"/services/"+absID, nil, admin)
	if c := s.expectStatus(http.StatusOK, "GET", pendingCountPath, nil, admin); c.body["count"] != float64(0) {
		t.Fatalf("after deleting the service: %s", c)
	}
}

func TestServiceReportsAreRateLimited(t *testing.T) {
	s := newTestServer(t, withSecretsKey)
	dev := s.linkedDevice("A person", "their phone")
	limited := false
	for i := 0; i < 25; i++ {
		r := s.do("POST", refusedPath, map[string]string{"serviceId": "x"}, dev)
		if r.status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("25 reports a minute were all taken")
	}
}

func TestAManageAccountReadsPendingButCannotChangeTheAddress(t *testing.T) {
	s := newTestServer(t, withSecretsKey)
	h := setUpHousehold(t, s)
	e := enrollDirect(t)
	admin := bearer(s.signIn(e, true, nil).token)
	s.expectStatus(http.StatusOK, "PUT", accessPath(h.sam), access("manage"), admin)
	phone := bearer(s.samSignsIn(h, samPassword).str("token"))

	s.expectStatus(http.StatusOK, "GET", pendingPath, nil, phone)
	s.expectStatus(http.StatusOK, "GET", pendingCountPath, nil, phone)
	s.expectStatus(http.StatusOK, "GET", notifyPath, nil, phone)
	s.refused(http.StatusForbidden, "access-denied", "PUT", notifyPath,
		map[string]string{"url": "https://ntfy.example/x"}, phone)
	s.refused(http.StatusForbidden, "access-denied", "DELETE", notifyPath, nil, phone)
	s.refused(http.StatusForbidden, "access-denied", "POST", notifyTestPath, nil, phone)
	// The admin login's own phone may.
	s.expectStatus(http.StatusOK, "PUT", notifyPath, map[string]string{"url": "https://ntfy.example/x"}, admin)
}

// A phone's backup leaves the notification address out, sealed or not, as
// it does Server Admin's sign-ins.
func TestPhoneBackupLeavesTheNotifyAddressOut(t *testing.T) {
	s := newTestServer(t, withSecretsKey)
	e := enrollDirect(t)
	phone := bearer(s.signIn(e, true, nil).token)
	s.expectStatus(http.StatusOK, "PUT", notifyPath,
		map[string]string{"url": "https://ntfy.example" + hookSecret}, phone)
	var sealed string
	if err := database.DB.QueryRow(`SELECT value FROM meta WHERE key = 'notify.webhook'`).Scan(&sealed); err != nil || sealed == "" {
		t.Fatalf("not stored: %v", err)
	}
	r := s.expectStatus(http.StatusOK, "POST", "/api/v1/admin/backup",
		map[string]string{"code": freshCode(t, e.secret)}, phone)
	if bytes.Contains(r.raw, []byte(sealed)) {
		t.Fatal("the phone's backup still holds the sealed address")
	}
	var n int
	if err := openBackup(t, r.raw).QueryRow(
		`SELECT COUNT(*) FROM meta WHERE key = 'notify.webhook'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the phone's backup kept the address row: %d %v", n, err)
	}
}

// captureServerLog sends the log to a buffer for the rest of the test.
func captureServerLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}
