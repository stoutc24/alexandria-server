package handlers

// Pending actions and the admin's notification address (owner,
// 2026-12-02). Three audiences:
//
//   - the admin (RequireAdmin): GET /admin/pending-actions, the whole list,
//     and GET /admin/pending-actions/count, the cheap poll; GET, PUT and
//     DELETE /admin/notify, the address (write-only), and POST
//     /admin/notify/test;
//   - a person's own device (RequireProfile): POST
//     /accounts/services/refused and /accounts/services/signed-in, which
//     say only WHICH of their services: the login it holds was refused by
//     that service, or works again.
//
// Nothing a person's device sends here carries a credential or any text
// of theirs: a service id, checked to be their own, and nothing else.

import (
	"errors"
	"log"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/stoutsolutions/alexandria-server/internal/middleware"
	"github.com/stoutsolutions/alexandria-server/internal/notify"
	"github.com/stoutsolutions/alexandria-server/internal/repository"
)

type PendingHandler struct {
	pending  *repository.PendingRepository
	notifier *notify.Notifier
	now      func() time.Time
}

func NewPendingHandler(pending *repository.PendingRepository, notifier *notify.Notifier) *PendingHandler {
	return &PendingHandler{pending: pending, notifier: notifier, now: time.Now}
}

// List answers every pending action, newest first:
//
//	{"items": [{id, kind, createdAt, …kind's fields}], "count": n, "revision": "…"}
//
// ?since=<revision> answers {"unchanged": true, "count", "revision"} and
// no items when nothing changed.
func (h *PendingHandler) List(c *fiber.Ctx) error {
	items, err := h.pending.List()
	if err != nil {
		return serverError(c, "could not read what is waiting", err)
	}
	revision := repository.PendingRevision(items)
	if since, ok := c.Queries()["since"]; ok && since == revision {
		return c.JSON(fiber.Map{"unchanged": true, "count": len(items), "revision": revision})
	}
	return c.JSON(fiber.Map{"items": items, "count": len(items), "revision": revision})
}

// Count is the cheap poll: {"count": n, "revision": "…", "kinds": {kind: n}}.
func (h *PendingHandler) Count(c *fiber.Ctx) error {
	items, err := h.pending.List()
	if err != nil {
		return serverError(c, "could not read what is waiting", err)
	}
	kinds := map[string]int{}
	for _, a := range items {
		kinds[a.Kind]++
	}
	return c.JSON(fiber.Map{
		"count":    len(items),
		"revision": repository.PendingRevision(items),
		"kinds":    kinds,
	})
}

// NotifyStatus is the address setting without the address
// (notify.Status).
func (h *PendingHandler) NotifyStatus(c *fiber.Ctx) error {
	return c.JSON(h.notifier.Status())
}

type notifyBody struct {
	URL string `json:"url"`
}

// SetNotify keeps a new address: {"url": "https://…"}. The answer is the
// status, never the address; a refusal never repeats it.
func (h *PendingHandler) SetNotify(c *fiber.Ctx) error {
	var body notifyBody
	if err := c.BodyParser(&body); err != nil {
		return refuse(c, fiber.StatusBadRequest, "bad-request", "invalid request body")
	}
	err := h.notifier.Set(body.URL)
	switch {
	case err == nil:
	case errors.Is(err, notify.ErrVaultOff):
		return refuse(c, fiber.StatusServiceUnavailable, "secrets-key-missing", err.Error())
	case errors.Is(err, notify.ErrBadURL), errors.Is(err, notify.ErrNotHTTPS), errors.Is(err, notify.ErrTooLong):
		return refuse(c, fiber.StatusBadRequest, "bad-url", err.Error())
	default:
		log.Printf("notify: could not keep the address (%v)", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "could not save the address"})
	}
	log.Printf("notify: address set%s", callerForLog(c))
	return c.JSON(h.notifier.Status())
}

// ClearNotify forgets the address.
func (h *PendingHandler) ClearNotify(c *fiber.Ctx) error {
	if err := h.notifier.Clear(); err != nil {
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "could not clear the address"})
	}
	log.Printf("notify: address cleared%s", callerForLog(c))
	return c.JSON(h.notifier.Status())
}

// TestNotify sends the test line now: {"delivery": {at, ok, reason}, …status}.
func (h *PendingHandler) TestNotify(c *fiber.Ctx) error {
	if !h.notifier.Available() {
		return refuse(c, fiber.StatusServiceUnavailable, "secrets-key-missing", notify.ErrVaultOff.Error())
	}
	if !h.notifier.Status().Set {
		return refuse(c, fiber.StatusConflict, "not-set", notify.ErrNotSet.Error())
	}
	d := h.notifier.Test(c.UserContext())
	return c.JSON(fiber.Map{"delivery": d, "status": h.notifier.Status()})
}

type serviceReportBody struct {
	ServiceID string `json:"serviceId"`
}

// serviceFromReport reads a person's report: the id of one of their own
// services, nothing else. nil, err after it has answered.
func (h *PendingHandler) serviceFromReport(c *fiber.Ctx) (string, error) {
	var body serviceReportBody
	if err := c.BodyParser(&body); err != nil {
		return "", refuse(c, fiber.StatusBadRequest, "bad-request", "invalid request body")
	}
	sid := strings.TrimSpace(body.ServiceID)
	if sid == "" || len(sid) > 64 {
		return "", refuse(c, fiber.StatusBadRequest, "bad-request", "serviceId is required")
	}
	profileID := middleware.ProfileID(c)
	if profileID == "" {
		return "", refuse(c, fiber.StatusUnauthorized, "unauthorized", "a device token is required")
	}
	if err := h.pending.ServiceOwnedBy(sid, profileID); err != nil {
		if errors.Is(err, repository.ErrServiceNotFound) {
			return "", refuse(c, fiber.StatusNotFound, "service-not-found", "service not found")
		}
		return "", serverError(c, "could not read the service", err)
	}
	return sid, nil
}

// ServiceRefused records that the login saved in this person's account
// for one service was refused by that service: a pending action for the
// admin, told to the notification address once. Sent again, it changes
// nothing. {"recorded": true, "new": bool}
func (h *PendingHandler) ServiceRefused(c *fiber.Ctx) error {
	sid, err := h.serviceFromReport(c)
	if sid == "" {
		return err
	}
	id, created, err := h.pending.Record(repository.PendingServiceLoginRefused, sid,
		middleware.ProfileID(c), h.now())
	if err != nil {
		return serverError(c, "could not record the report", err)
	}
	if created {
		h.notifier.Notify(repository.PendingServiceLoginRefused, id)
	}
	return c.JSON(fiber.Map{"recorded": true, "new": created})
}

// ServiceSignedIn clears that report: the person's device signed in to
// that service with the account's login again. {"cleared": true}
func (h *PendingHandler) ServiceSignedIn(c *fiber.Ctx) error {
	sid, err := h.serviceFromReport(c)
	if sid == "" {
		return err
	}
	if err := h.pending.Clear(repository.PendingServiceLoginRefused, sid); err != nil {
		return serverError(c, "could not clear the report", err)
	}
	return c.JSON(fiber.Map{"cleared": true})
}

// ClearServiceRefused is for the admin's edits: a service changed or
// removed has nothing waiting about its old login any more.
func (h *PendingHandler) ClearServiceRefused(serviceID string) {
	if err := h.pending.Clear(repository.PendingServiceLoginRefused, serviceID); err != nil {
		log.Printf("pending: could not clear a refused login after an edit: %v", err)
	}
}
