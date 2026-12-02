package repository

import (
	"testing"
	"time"

	"github.com/stoutsolutions/alexandria-server/internal/database"
)

func TestPendingRecordOnceClearAndCascade(t *testing.T) {
	profiles, _ := newProfileDB(t)
	links := NewLinkRepository()
	pending := NewPendingRepository(links)
	p, _ := mkProfile(t, profiles, "A person")
	now := time.Now()
	if _, err := database.DB.Exec(`INSERT INTO account_services
		(id, profile_id, service_type, base_url, login_kind, created_at, updated_at)
		VALUES ('svc-1', ?, 'abs', 'http://abs.local', 'password', 0, 0)`, p.ID); err != nil {
		t.Fatal(err)
	}

	if _, _, err := pending.Record("no-such-kind", "x", p.ID, now); err != ErrBadPendingKind {
		t.Fatalf("unknown kind: %v", err)
	}
	id, created, err := pending.Record(PendingServiceLoginRefused, "svc-1", p.ID, now)
	if err != nil || !created {
		t.Fatalf("record: %v %v", created, err)
	}
	again, created, err := pending.Record(PendingServiceLoginRefused, "svc-1", p.ID, now)
	if err != nil || created || again != id {
		t.Fatalf("second record: %q %v %v", again, created, err)
	}
	if _, _, _, err := links.CreateRequest("a device", ""); err != nil {
		t.Fatal(err)
	}
	items, err := pending.List()
	if err != nil || len(items) != 2 {
		t.Fatalf("list: %v %v", items, err)
	}
	rev := PendingRevision(items)
	if rev == "" || rev != PendingRevision([]PendingAction{items[1], items[0]}) {
		t.Fatal("the revision depends on order")
	}

	if err := pending.Clear(PendingServiceLoginRefused, "svc-1"); err != nil {
		t.Fatal(err)
	}
	if items, _ := pending.List(); len(items) != 1 || items[0].Kind != PendingDeviceWaiting {
		t.Fatalf("after clear: %v", items)
	}

	// A person removed takes their rows along.
	if _, _, err := pending.Record(PendingServiceLoginRefused, "svc-1", p.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := profiles.Delete(p.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = database.DB.QueryRow(`SELECT COUNT(*) FROM admin_pending_actions`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left after the person was removed", n)
	}
}
