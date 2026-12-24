package scheduling

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/enjoys-in/cal-dev/internal/jobs"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/smtp"
)

// How an invitation, update, cancellation or RSVP email leaves CalDev.
//
// Each calendar picks one of models.MailDelivery* (calendars.mail_delivery):
//
//	auto    its own SMTP server while it is active, else the mail relay when the sender's
//	        account is linked to the host mail system, else the server-wide SMTP server
//	smtp    only its own SMTP server (also while it is failing: the user chose it)
//	relay   only the mail relay
//	system  only the server-wide SMTP server
//
// When the chosen way is not available the message is marked unconfigured_smtp with the reason,
// so the user can see why nothing was sent.

// SetServerSMTP turns on the server-wide SMTP server. nil or an empty host = off.
func (svc *Service) SetServerSMTP(cfg *smtp.Config) {
	if cfg != nil && strings.TrimSpace(cfg.Host) == "" {
		cfg = nil
	}
	svc.serverSMTP = cfg
}

// SetRelayLabel sets the name users see for the mail relay option.
func (svc *Service) SetRelayLabel(label string) {
	svc.relayLabel = strings.TrimSpace(label)
}

func (svc *Service) relayName() string {
	if svc.relayLabel != "" {
		return svc.relayLabel
	}
	return "Mail relay"
}

// deliveryInput is what decides the way out of one email.
type deliveryInput struct {
	Mode       string // the calendar's mail_delivery ("" = auto)
	SMTPStatus string // its own SMTP server: "" when none is saved, else active / failing / disabled
	RelayOn    bool   // the mail relay is configured
	SystemOn   bool   // the server-wide SMTP server is configured
	// SenderLinked reports whether the sender's account is linked to the host mail system,
	// the only accounts the relay sends for. Asked only when the relay is a candidate.
	SenderLinked func() (bool, error)
}

// chooseRoute returns the way to send (models.MailDeliverySMTP / Relay / System), or "" and why
// there is none. An error means the sender could not be checked: retry, do not give up.
func chooseRoute(in deliveryInput) (route, reason string, err error) {
	relayUsable := func() (bool, error) {
		if !in.RelayOn || in.SenderLinked == nil {
			return false, nil
		}
		return in.SenderLinked()
	}

	switch models.NormalizeMailDelivery(in.Mode) {
	case models.MailDeliveryAuto:
		if in.SMTPStatus == "active" {
			return models.MailDeliverySMTP, "", nil
		}
		ok, err := relayUsable()
		if err != nil {
			return "", "", err
		}
		if ok {
			return models.MailDeliveryRelay, "", nil
		}
		if in.SystemOn {
			return models.MailDeliverySystem, "", nil
		}
		why := "the calendar has no SMTP server of its own"
		if in.SMTPStatus != "" {
			why = "the calendar's own SMTP server is " + in.SMTPStatus
		}
		return "", "No way to send: " + why + " and no server-wide SMTP server is configured. Add an SMTP server to the calendar to send invitations", nil

	case models.MailDeliverySMTP:
		switch in.SMTPStatus {
		case "":
			return "", "The calendar is set to send with its own SMTP server, but none is saved", nil
		case "disabled":
			return "", "The calendar is set to send with its own SMTP server, but it is disabled", nil
		}
		return models.MailDeliverySMTP, "", nil

	case models.MailDeliveryRelay:
		if !in.RelayOn {
			return "", "The calendar is set to send through the mail relay, but this server has no mail relay", nil
		}
		ok, err := relayUsable()
		if err != nil {
			return "", "", err
		}
		if !ok {
			return "", "The calendar is set to send through the mail relay, but this account cannot use it", nil
		}
		return models.MailDeliveryRelay, "", nil

	case models.MailDeliverySystem:
		if !in.SystemOn {
			return "", "The calendar is set to send through the server's SMTP server, but none is configured", nil
		}
		return models.MailDeliverySystem, "", nil
	}
	return "", fmt.Sprintf("The calendar's mail delivery %q is not known", in.Mode), nil
}

// deliver sends msg the way its calendar says. Returning an error makes the worker retry.
func (svc *Service) deliver(ctx context.Context, job *jobs.Job, msg *models.SchedulingMessage, event *models.Event) error {
	in := deliveryInput{
		Mode:     models.MailDeliveryAuto,
		RelayOn:  svc.airsend != nil,
		SystemOn: svc.serverSMTP != nil,
		SenderLinked: func() (bool, error) {
			return svc.isInternalSender(ctx, msg)
		},
	}
	if event != nil && event.CalendarID != "" {
		cal, err := svc.store.GetCalendar(ctx, msg.TenantID, event.CalendarID)
		if err != nil {
			err = fmt.Errorf("load calendar %s: %w", event.CalendarID, err)
			svc.recordSendFailure(ctx, job, msg, err)
			return err
		}
		if cal != nil {
			in.Mode, in.SMTPStatus = cal.MailDelivery, cal.ByoSmtpStatus
		}
	}

	route, reason, err := chooseRoute(in)
	if err != nil {
		svc.recordSendFailure(ctx, job, msg, err)
		return err
	}
	log.Printf("scheduling: %s (%s to %s) → mail delivery %s: %s", msg.ID, msg.Method, msg.RecipientEmail,
		models.NormalizeMailDelivery(in.Mode), map[bool]string{true: route, false: "none"}[route != ""])

	switch route {
	case models.MailDeliverySMTP:
		smtpCfg, err := svc.store.GetCalendarSMTP(ctx, msg.TenantID, event.CalendarID)
		if err != nil {
			err = fmt.Errorf("load calendar SMTP: %w", err)
			svc.recordSendFailure(ctx, job, msg, err)
			return err
		}
		if smtpCfg == nil { // deleted a moment ago
			svc.store.UpdateSchedulingMessageStatus(ctx, msg.ID, "unconfigured_smtp", "The calendar's SMTP server was removed")
			return nil
		}
		if err := svc.sendViaBYOSMTP(ctx, msg, event, smtpCfg); err != nil {
			svc.recordSendFailure(ctx, job, msg, err)
			return fmt.Errorf("calendar SMTP delivery for %s: %w", msg.RecipientEmail, err)
		}
		svc.store.UpdateSchedulingMessageStatus(ctx, msg.ID, "sent", "")
		log.Printf("scheduling: delivered %s via the calendar's SMTP for %s → event %s", msg.Method, msg.RecipientEmail, msg.EventUID)
		return nil

	case models.MailDeliveryRelay:
		return svc.sendViaAirsend(ctx, job, msg, event)

	case models.MailDeliverySystem:
		if err := svc.sendViaServerSMTP(ctx, msg, event); err != nil {
			svc.recordSendFailure(ctx, job, msg, err)
			return fmt.Errorf("server SMTP delivery for %s: %w", msg.RecipientEmail, err)
		}
		svc.store.UpdateSchedulingMessageStatus(ctx, msg.ID, "sent", "")
		log.Printf("scheduling: delivered %s via the server SMTP for %s → event %s", msg.Method, msg.RecipientEmail, msg.EventUID)
		return nil
	}

	svc.store.UpdateSchedulingMessageStatus(ctx, msg.ID, "unconfigured_smtp", reason)
	log.Printf("scheduling: not sending %s to %s: %s", msg.Method, msg.RecipientEmail, reason)
	return nil
}

// sendViaServerSMTP sends msg through the server-wide SMTP server. The From address is the
// server's own (so SPF/DKIM pass), shown as "<sender> via <SMTP_FROM_NAME>"; replies go to the
// sender. The calendar data inside still names the real organizer / attendee.
func (svc *Service) sendViaServerSMTP(ctx context.Context, msg *models.SchedulingMessage, event *models.Event) error {
	cfg := svc.serverSMTP
	if cfg == nil {
		return fmt.Errorf("server SMTP is not configured")
	}
	sender, err := svc.store.GetUserByID(ctx, senderAccountID(msg))
	if err != nil {
		return fmt.Errorf("load sender %d: %w", senderAccountID(msg), err)
	}
	return svc.sendServerMail(cfg, msg, event, sender)
}

// sendServerMail builds and sends msg through cfg on behalf of sender (nil when unknown).
func (svc *Service) sendServerMail(cfg *smtp.Config, msg *models.SchedulingMessage, event *models.Event, sender *models.User) error {
	invData := svc.buildInvitation(msg, event)
	invData.SenderEmail, invData.SenderName, invData.ReplyTo = serverSender(cfg, sender)
	mimeBytes, err := smtp.BuildInvitationMIME(invData)
	if err != nil {
		return fmt.Errorf("build mime: %w", err)
	}
	return smtp.SendMessage(cfg, msg.RecipientEmail, mimeBytes)
}

// serverSender returns From address, From name and Reply-To for an email sent on behalf of
// sender (nil when unknown) through the server-wide SMTP server.
func serverSender(cfg *smtp.Config, sender *models.User) (fromEmail, fromName, replyTo string) {
	fromEmail, fromName, replyTo = cfg.FromEmail, cfg.FromName, cfg.ReplyTo
	if sender == nil {
		return
	}
	who := strings.TrimSpace(sender.Name)
	if who == "" {
		who = strings.TrimSpace(sender.Email)
	}
	if who != "" {
		if fromName != "" {
			fromName = who + " via " + fromName
		} else {
			fromName = who
		}
	}
	if e := strings.TrimSpace(sender.Email); e != "" {
		replyTo = e
	}
	return
}

// ============================================================
// What users and clients see
// ============================================================

// MailDeliveryOption is one way a calendar can send, as offered to its owner.
type MailDeliveryOption struct {
	Mode      string `json:"mode"`
	Label     string `json:"label"`
	Available bool   `json:"available"`
	// FromEmail is the address emails go out from, when known.
	FromEmail string `json:"from_email,omitempty"`
	// Status of the calendar's own SMTP server (smtp option only): "" none, active, failing, disabled.
	Status string `json:"status,omitempty"`
}

// MailDeliveryState is a calendar's mail delivery setting and what it means right now.
type MailDeliveryState struct {
	Mode    string               `json:"mode"`
	Route   string               `json:"route"`            // how the next email goes out; "" = it is not sent
	Reason  string               `json:"reason,omitempty"` // why not, when Route is ""
	Options []MailDeliveryOption `json:"options"`
}

// SenderLinkedFunc returns a check, done at most once, of whether accountID may use the mail
// relay (its account is linked to the host mail system). False without a relay.
func (svc *Service) SenderLinkedFunc(ctx context.Context, accountID int) func() (bool, error) {
	var (
		once   sync.Once
		linked bool
		err    error
	)
	return func() (bool, error) {
		once.Do(func() {
			if svc.airsend == nil {
				return
			}
			linked, err = svc.isInternalSender(ctx, &models.SchedulingMessage{TenantID: accountID, SenderID: accountID})
		})
		return linked, err
	}
}

// CalendarRoute is how cal's next invitation would be sent ("" = it would not be), and why not.
// senderLinked comes from SenderLinkedFunc for the calendar's owner.
func (svc *Service) CalendarRoute(cal *models.Calendar, senderLinked func() (bool, error)) (route, reason string, err error) {
	return chooseRoute(deliveryInput{
		Mode:         cal.MailDelivery,
		SMTPStatus:   cal.ByoSmtpStatus,
		RelayOn:      svc.airsend != nil,
		SystemOn:     svc.serverSMTP != nil,
		SenderLinked: senderLinked,
	})
}

// MailDelivery describes cal's setting and every option, for its owner.
func (svc *Service) MailDelivery(cal *models.Calendar, senderLinked func() (bool, error)) (*MailDeliveryState, error) {
	route, reason, err := svc.CalendarRoute(cal, senderLinked)
	if err != nil {
		return nil, err
	}
	linked, err := senderLinked()
	if err != nil {
		return nil, err
	}

	smtpOpt := MailDeliveryOption{
		Mode:      models.MailDeliverySMTP,
		Label:     "Own SMTP server",
		Available: cal.ByoSmtpStatus != "" && cal.ByoSmtpStatus != "disabled",
		FromEmail: cal.ByoSmtpFrom,
		Status:    cal.ByoSmtpStatus,
	}
	systemOpt := MailDeliveryOption{Mode: models.MailDeliverySystem, Label: "Server SMTP", Available: svc.serverSMTP != nil}
	if svc.serverSMTP != nil {
		systemOpt.FromEmail = svc.serverSMTP.FromEmail
	}
	return &MailDeliveryState{
		Mode:   models.NormalizeMailDelivery(cal.MailDelivery),
		Route:  route,
		Reason: reason,
		Options: []MailDeliveryOption{
			{Mode: models.MailDeliveryAuto, Label: "Automatic", Available: true},
			smtpOpt,
			{Mode: models.MailDeliveryRelay, Label: svc.relayName(), Available: svc.airsend != nil && linked},
			systemOpt,
		},
	}, nil
}
