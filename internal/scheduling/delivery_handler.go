package scheduling

import (
	"log"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/response"
	"github.com/gofiber/fiber/v2"
)

// GetMailDelivery shows how a calendar sends its emails and which options it has.
// GET /api/calendars/:id/mail-delivery
func (h *Handler) GetMailDelivery(c *fiber.Ctx) error {
	cal, err := h.ownCalendar(c)
	if cal == nil {
		return err
	}
	state, err := h.svc.MailDelivery(cal, h.svc.SenderLinkedFunc(c.UserContext(), cal.TenantID))
	if err != nil {
		log.Printf("scheduling: mail delivery of calendar %s: %v", cal.ID, err)
		return response.Error(c, 500, "failed to load mail delivery")
	}
	return response.Success(c, "mail delivery loaded", state)
}

// SetMailDelivery chooses how a calendar sends its emails: {"mode": "auto" | "smtp" | "relay" | "system"}.
// A mode other than auto must be available now (its own SMTP server saved, the relay usable by
// this account, the server SMTP configured).
// PUT /api/calendars/:id/mail-delivery
func (h *Handler) SetMailDelivery(c *fiber.Ctx) error {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := c.BodyParser(&req); err != nil {
		return response.Error(c, 400, "invalid request body")
	}
	mode := models.NormalizeMailDelivery(req.Mode)
	if mode == "" || req.Mode == "" {
		return response.Error(c, 400, "mode must be one of: auto, smtp, relay, system")
	}

	cal, err := h.ownCalendar(c)
	if cal == nil {
		return err
	}
	linked := h.svc.SenderLinkedFunc(c.UserContext(), cal.TenantID)
	state, err := h.svc.MailDelivery(cal, linked)
	if err != nil {
		log.Printf("scheduling: mail delivery of calendar %s: %v", cal.ID, err)
		return response.Error(c, 500, "failed to load mail delivery")
	}
	for _, o := range state.Options {
		if o.Mode == mode && !o.Available {
			return response.Error(c, 409, unavailableReason(mode))
		}
	}

	found, err := h.svc.store.SetCalendarMailDelivery(c.UserContext(), cal.TenantID, cal.ID, mode)
	if err != nil {
		log.Printf("scheduling: save mail delivery of calendar %s: %v", cal.ID, err)
		return response.Error(c, 500, "failed to save mail delivery")
	}
	if !found {
		return response.Error(c, 404, "calendar not found")
	}
	cal.MailDelivery = mode
	if state, err = h.svc.MailDelivery(cal, linked); err != nil {
		log.Printf("scheduling: mail delivery of calendar %s: %v", cal.ID, err)
		return response.Error(c, 500, "failed to load mail delivery")
	}
	return response.Success(c, "mail delivery saved", state)
}

// ownCalendar loads the calendar named in the path for the signed-in account. A nil calendar
// comes with the error response already written.
func (h *Handler) ownCalendar(c *fiber.Ctx) (*models.Calendar, error) {
	tenantID, _ := c.Locals("tenant_id").(int)
	id := c.Params("id")
	if id == "" || tenantID == 0 {
		return nil, response.Error(c, 400, "calendar id is required")
	}
	cal, err := h.svc.store.GetCalendar(c.UserContext(), tenantID, id)
	if err != nil || cal == nil {
		if err != nil {
			// a malformed id fails the uuid cast: same answer as a missing calendar
			log.Printf("scheduling: load calendar %s: %v", id, err)
		}
		return nil, response.Error(c, 404, "calendar not found")
	}
	return cal, nil
}

func unavailableReason(mode string) string {
	switch mode {
	case models.MailDeliverySMTP:
		return "save an SMTP server for this calendar first (PUT /api/calendars/:id/smtp)"
	case models.MailDeliveryRelay:
		return "the mail relay is not available for this account"
	case models.MailDeliverySystem:
		return "this server has no SMTP server configured"
	}
	return "this mail delivery is not available"
}
