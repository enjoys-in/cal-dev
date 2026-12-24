package store

// Integration test for a calendar's mail delivery (migration 013): the default, saving a mode,
// the database refusing unknown modes, and deleting the calendar's SMTP server resetting smtp to
// auto. Needs a disposable PostgreSQL server (see synctoken_integration_test.go):
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres:pw@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/store -run TestCalendarMailDelivery -v

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/google/uuid"
)

func TestCalendarMailDelivery(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	cal := newSyncTestCalendar(t, s, "")

	load := func() *models.Calendar {
		t.Helper()
		c, err := s.GetCalendar(ctx, 7, cal.ID)
		if err != nil || c == nil {
			t.Fatalf("GetCalendar: %v, %v", c, err)
		}
		return c
	}

	// New calendars send automatically and have no SMTP server of their own.
	if c := load(); c.MailDelivery != models.MailDeliveryAuto || c.ByoSmtpStatus != "" || c.HasByoSmtp {
		t.Fatalf("new calendar: mail_delivery %q, smtp status %q, has smtp %v", c.MailDelivery, c.ByoSmtpStatus, c.HasByoSmtp)
	}

	// Each mode is saved; another tenant cannot change it.
	for _, mode := range []string{models.MailDeliveryRelay, models.MailDeliverySystem, models.MailDeliveryAuto} {
		if ok, err := s.SetCalendarMailDelivery(ctx, 7, cal.ID, mode); err != nil || !ok {
			t.Fatalf("set %s: ok=%v err=%v", mode, ok, err)
		}
		if got := load().MailDelivery; got != mode {
			t.Fatalf("after set %s: %q", mode, got)
		}
	}
	if ok, err := s.SetCalendarMailDelivery(ctx, 8, cal.ID, models.MailDeliveryRelay); err != nil || ok {
		t.Fatalf("other tenant: ok=%v err=%v, want no row", ok, err)
	}
	if ok, err := s.SetCalendarMailDelivery(ctx, 7, uuid.New().String(), models.MailDeliveryRelay); err != nil || ok {
		t.Fatalf("missing calendar: ok=%v err=%v, want no row", ok, err)
	}
	if _, err := s.SetCalendarMailDelivery(ctx, 7, cal.ID, "pigeon"); err == nil {
		t.Fatal("the database must refuse an unknown mode")
	}

	// The calendar's own SMTP server shows up with its status, in the list as well.
	saveSMTP := func(status string) {
		t.Helper()
		if err := s.UpsertCalendarSMTP(ctx, &models.CalendarSMTP{
			CalendarID: cal.ID, TenantID: 7, UserID: 7, Host: "smtp.corp.test", Port: 587, Username: "me",
			PasswordEncrypted: "x", FromEmail: "me@corp.test", Encryption: "starttls", Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	saveSMTP("failing")
	if c := load(); c.ByoSmtpStatus != "failing" || c.HasByoSmtp || c.ByoSmtpFrom != "me@corp.test" {
		t.Fatalf("failing smtp: status %q has %v from %q", c.ByoSmtpStatus, c.HasByoSmtp, c.ByoSmtpFrom)
	}
	list, err := s.GetCalendarsByUser(ctx, 7, 7)
	if err != nil || len(list) != 1 || list[0].ByoSmtpStatus != "failing" || list[0].MailDelivery != models.MailDeliveryAuto {
		t.Fatalf("GetCalendarsByUser: %+v, %v", list, err)
	}

	// Deleting the SMTP server puts an smtp-only calendar back on auto ...
	if _, err := s.SetCalendarMailDelivery(ctx, 7, cal.ID, models.MailDeliverySMTP); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCalendarSMTP(ctx, 7, cal.ID); err != nil {
		t.Fatal(err)
	}
	if c := load(); c.MailDelivery != models.MailDeliveryAuto || c.ByoSmtpStatus != "" {
		t.Fatalf("after deleting its SMTP: mail_delivery %q, smtp status %q", c.MailDelivery, c.ByoSmtpStatus)
	}

	// ... but leaves any other choice alone, and another tenant cannot delete it.
	saveSMTP("active")
	if _, err := s.SetCalendarMailDelivery(ctx, 7, cal.ID, models.MailDeliveryRelay); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCalendarSMTP(ctx, 8, cal.ID); err != nil {
		t.Fatal(err)
	}
	if c := load(); c.ByoSmtpStatus != "active" {
		t.Fatalf("another tenant deleted the SMTP server: status %q", c.ByoSmtpStatus)
	}
	if err := s.DeleteCalendarSMTP(ctx, 7, cal.ID); err != nil {
		t.Fatal(err)
	}
	if c := load(); c.MailDelivery != models.MailDeliveryRelay || c.ByoSmtpStatus != "" {
		t.Fatalf("relay calendar after deleting its SMTP: mail_delivery %q, smtp status %q", c.MailDelivery, c.ByoSmtpStatus)
	}

	// Migration 013 is idempotent: running it again changes nothing.
	b, err := os.ReadFile(filepath.Join("..", "..", "migrations", "013_calendar_mail_delivery.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RunMigration(string(b)); err != nil {
		t.Fatalf("013 again: %v", err)
	}
	if c := load(); c.MailDelivery != models.MailDeliveryRelay {
		t.Fatalf("013 again changed the mode: %q", c.MailDelivery)
	}
}

// TestSchedulingMessageStatus: a delivered message leaves 'pending' (sent, with sent_at and no
// error), so a retried or re-delivered job does not send it again; other statuses keep the error.
func TestSchedulingMessageStatus(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	newMsg := func() *models.SchedulingMessage {
		t.Helper()
		m := &models.SchedulingMessage{ID: uuid.New().String(), TenantID: 7, SenderID: 7, RecipientEmail: "guest@outside.test",
			EventUID: "ev-" + uuid.New().String(), Method: "REQUEST", Status: "pending", RawICS: "BEGIN:VCALENDAR"}
		if err := s.CreateSchedulingMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	read := func(id string) (status, errMsg string, sent bool) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT status, error_message, sent_at IS NOT NULL FROM scheduling_messages WHERE id = $1`, id).
			Scan(&status, &errMsg, &sent); err != nil {
			t.Fatal(err)
		}
		return
	}

	m := newMsg()
	if err := s.RecordSchedulingMessageError(ctx, m.ID, "first try failed"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSchedulingMessageStatus(ctx, m.ID, "sent", ""); err != nil {
		t.Fatalf("mark sent: %v", err)
	}
	if status, errMsg, sent := read(m.ID); status != "sent" || !sent || errMsg != "" {
		t.Fatalf("after sent: status %q sent_at set %v error %q", status, sent, errMsg)
	}
	if again, err := s.GetPendingSchedulingMessage(ctx, 7, m.ID); err != nil || again != nil {
		t.Fatalf("a sent message must not be picked up again: %+v, %v", again, err)
	}

	m = newMsg()
	if err := s.UpdateSchedulingMessageStatus(ctx, m.ID, "unconfigured_smtp", "no way to send"); err != nil {
		t.Fatalf("mark unconfigured: %v", err)
	}
	if status, errMsg, sent := read(m.ID); status != "unconfigured_smtp" || sent || errMsg != "no way to send" {
		t.Fatalf("after unconfigured: status %q sent_at set %v error %q", status, sent, errMsg)
	}
}
