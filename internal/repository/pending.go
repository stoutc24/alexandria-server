package repository

// Pending actions: everything waiting for an admin, in one list (owner,
// 2026-12-02: "some sort of notification from Alexandria server and the
// app when a device is waiting to be approved").
//
// Two sources make the list:
//
//   - a device waiting for its code to be approved is a live row of
//     link_requests itself (LinkRepository.ListPending), so nothing is
//     copied and nothing can go stale: approved or expired, it is gone;
//   - every other kind is a row of admin_pending_actions, one per kind and
//     subject, recorded by Record and removed by Clear.
//
// A later kind adds a constant to pendingKinds and calls Record and Clear
// where its event happens; the list, the count, the revision, the admin
// page's badge and the webhook all carry it with no other change.
//
// The items are structured, never sentences: each client words them in
// its own language, and the webhook sends only a generic line per kind.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/stoutsolutions/alexandria-server/internal/database"
)

// The kinds of pending action.
const (
	// PendingDeviceWaiting: a device asked for a link code and waits for
	// an admin to approve it.
	PendingDeviceWaiting = "device-waiting"
	// PendingServiceLoginRefused: a person's app reports that a login
	// saved in their Alexandria Account was refused by that service. The
	// subject is the account service's id.
	PendingServiceLoginRefused = "service-login-refused"
)

// pendingKinds are the kinds Record accepts.
var pendingKinds = map[string]bool{
	PendingServiceLoginRefused: true,
}

// ErrBadPendingKind: Record was asked for a kind it does not keep.
var ErrBadPendingKind = errors.New("unknown pending action kind")

// PendingAction is one thing waiting for an admin. Only the fields of its
// kind are set.
type PendingAction struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"createdAt"`
	// device-waiting: the code to approve, the label the device sent and
	// when the code lapses.
	Code        string     `json:"code,omitempty"`
	DeviceLabel string     `json:"deviceLabel,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	// Every kind about a person: who.
	ProfileID   string `json:"profileId,omitempty"`
	ProfileName string `json:"profileName,omitempty"`
	// service-login-refused: which of their services, and its type.
	ServiceID   string `json:"serviceId,omitempty"`
	ServiceType string `json:"serviceType,omitempty"`
}

// PendingRepository keeps the kinds that are not a waiting device.
type PendingRepository struct {
	links *LinkRepository
}

func NewPendingRepository(links *LinkRepository) *PendingRepository {
	return &PendingRepository{links: links}
}

// Record notes that something about subject waits for an admin. It
// reports the action's id and whether it is new: a second report of the
// same kind and subject changes nothing, so it can be sent as often as
// the event happens and still be told once.
func (r *PendingRepository) Record(kind, subject, profileID string, now time.Time) (id string, created bool, err error) {
	if !pendingKinds[kind] {
		return "", false, ErrBadPendingKind
	}
	id = "pa-" + uuid.New().String()
	res, err := database.DB.Exec(`
		INSERT INTO admin_pending_actions (id, kind, subject, profile_id, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(kind, subject) DO NOTHING
	`, id, kind, subject, profileID, now.Unix())
	if err != nil {
		return "", false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return id, true, nil
	}
	err = database.DB.QueryRow(
		`SELECT id FROM admin_pending_actions WHERE kind = ? AND subject = ?`,
		kind, subject).Scan(&id)
	return id, false, err
}

// Clear removes what waits about subject, if anything. Clearing nothing
// is not an error.
func (r *PendingRepository) Clear(kind, subject string) error {
	_, err := database.DB.Exec(
		`DELETE FROM admin_pending_actions WHERE kind = ? AND subject = ?`, kind, subject)
	return err
}

// List is everything waiting, newest first.
func (r *PendingRepository) List() ([]PendingAction, error) {
	out := []PendingAction{}

	links, err := r.links.ListPending()
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		expires := l.ExpiresAt
		out = append(out, PendingAction{
			ID:          "link-" + l.ID,
			Kind:        PendingDeviceWaiting,
			CreatedAt:   l.CreatedAt.UTC(),
			Code:        l.Code,
			DeviceLabel: l.DeviceLabel,
			ExpiresAt:   &expires,
		})
	}

	// A refused login whose service has since gone is left out: the
	// handler clears it on delete, and this keeps a missed one quiet.
	rows, err := database.DB.Query(`
		SELECT a.id, a.kind, a.subject, a.profile_id, a.created_at,
		       COALESCE(p.name, ''), COALESCE(s.service_type, ''), s.id IS NOT NULL
		FROM admin_pending_actions a
		LEFT JOIN profiles p ON p.id = a.profile_id
		LEFT JOIN account_services s ON s.id = a.subject AND s.profile_id = a.profile_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a PendingAction
		var subject string
		var created int64
		var serviceExists bool
		if err := rows.Scan(&a.ID, &a.Kind, &subject, &a.ProfileID, &created,
			&a.ProfileName, &a.ServiceType, &serviceExists); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(created, 0).UTC()
		if a.Kind == PendingServiceLoginRefused {
			if !serviceExists {
				continue
			}
			a.ServiceID = subject
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// PendingRevision names a list: the same items give the same revision, so
// a client that polls compares one short string. "" for an empty list.
func PendingRevision(items []PendingAction) string {
	if len(items) == 0 {
		return ""
	}
	ids := make([]string, 0, len(items))
	for _, a := range items {
		ids = append(ids, a.ID)
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return hex.EncodeToString(sum[:8])
}

// ServiceOwnedBy checks that a service is the caller's own, for a report
// sent by one of their devices: ErrServiceNotFound when it is not theirs.
func (r *PendingRepository) ServiceOwnedBy(serviceID, profileID string) error {
	var one int
	err := database.DB.QueryRow(
		`SELECT 1 FROM account_services WHERE id = ? AND profile_id = ?`,
		serviceID, profileID).Scan(&one)
	if err == sql.ErrNoRows {
		return ErrServiceNotFound
	}
	return err
}
