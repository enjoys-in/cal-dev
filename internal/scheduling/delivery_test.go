package scheduling

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/airsend"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/smtp"
)

func linkedAs(v bool) func() (bool, error) { return func() (bool, error) { return v, nil } }

func TestChooseRoute(t *testing.T) {
	asked := false
	notAsked := func() (bool, error) { asked = true; return true, nil }

	cases := []struct {
		name   string
		in     deliveryInput
		route  string
		reason bool // a reason is expected (no route)
	}{
		// auto: own SMTP, then relay for linked senders, then server SMTP
		{"auto own smtp first", deliveryInput{Mode: "auto", SMTPStatus: "active", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(true)}, models.MailDeliverySMTP, false},
		{"empty mode is auto", deliveryInput{SMTPStatus: "active"}, models.MailDeliverySMTP, false},
		{"auto failing smtp → relay", deliveryInput{Mode: "auto", SMTPStatus: "failing", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(true)}, models.MailDeliveryRelay, false},
		{"auto disabled smtp → relay", deliveryInput{Mode: "auto", SMTPStatus: "disabled", RelayOn: true, SenderLinked: linkedAs(true)}, models.MailDeliveryRelay, false},
		{"auto local account → server smtp", deliveryInput{Mode: "auto", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(false)}, models.MailDeliverySystem, false},
		{"auto no relay → server smtp", deliveryInput{Mode: "auto", SystemOn: true, SenderLinked: linkedAs(true)}, models.MailDeliverySystem, false},
		{"auto nothing", deliveryInput{Mode: "auto", RelayOn: true, SenderLinked: linkedAs(false)}, "", true},
		{"auto nothing at all", deliveryInput{Mode: "auto"}, "", true},

		// smtp only
		{"smtp active", deliveryInput{Mode: "smtp", SMTPStatus: "active", SystemOn: true}, models.MailDeliverySMTP, false},
		{"smtp failing still tried", deliveryInput{Mode: "smtp", SMTPStatus: "failing", SystemOn: true}, models.MailDeliverySMTP, false},
		{"smtp disabled", deliveryInput{Mode: "smtp", SMTPStatus: "disabled", SystemOn: true}, "", true},
		{"smtp none saved: no fallback", deliveryInput{Mode: "smtp", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(true)}, "", true},

		// relay only
		{"relay linked", deliveryInput{Mode: "relay", SMTPStatus: "active", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(true)}, models.MailDeliveryRelay, false},
		{"relay not linked", deliveryInput{Mode: "relay", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(false)}, "", true},
		{"relay off", deliveryInput{Mode: "relay", SystemOn: true, SenderLinked: linkedAs(true)}, "", true},

		// server smtp only
		{"system on", deliveryInput{Mode: "system", SMTPStatus: "active", RelayOn: true, SystemOn: true, SenderLinked: linkedAs(true)}, models.MailDeliverySystem, false},
		{"system off", deliveryInput{Mode: "system", SMTPStatus: "active"}, "", true},

		{"unknown mode", deliveryInput{Mode: "carrier-pigeon", SMTPStatus: "active"}, "", true},
	}
	for _, c := range cases {
		route, reason, err := chooseRoute(c.in)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
			continue
		}
		if route != c.route || (reason != "") != c.reason {
			t.Errorf("%s: got route %q reason %q, want route %q (reason expected: %v)", c.name, route, reason, c.route, c.reason)
		}
	}

	// The sender is only looked up when the relay could be used.
	for _, in := range []deliveryInput{
		{Mode: "auto", SMTPStatus: "active", RelayOn: true, SenderLinked: notAsked},
		{Mode: "auto", RelayOn: false, SystemOn: true, SenderLinked: notAsked},
		{Mode: "smtp", SMTPStatus: "active", RelayOn: true, SenderLinked: notAsked},
		{Mode: "system", SystemOn: true, RelayOn: true, SenderLinked: notAsked},
	} {
		asked = false
		if _, _, err := chooseRoute(in); err != nil || asked {
			t.Errorf("%+v: sender looked up (asked=%v, err=%v)", in, asked, err)
		}
	}

	// A failed lookup is an error (retry), not "cannot send".
	boom := errors.New("db down")
	if _, _, err := chooseRoute(deliveryInput{Mode: "auto", RelayOn: true, SystemOn: true,
		SenderLinked: func() (bool, error) { return false, boom }}); !errors.Is(err, boom) {
		t.Errorf("lookup error: got %v, want %v", err, boom)
	}
}

func TestNormalizeMailDelivery(t *testing.T) {
	for in, want := range map[string]string{"": "auto", " Relay ": "relay", "SMTP": "smtp", "system": "system", "airmail": ""} {
		if got := models.NormalizeMailDelivery(in); got != want {
			t.Errorf("NormalizeMailDelivery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestServerSender(t *testing.T) {
	cfg := &smtp.Config{FromEmail: "calendar@example.com", FromName: "Calendar"}
	cases := []struct {
		sender                   *models.User
		fromEmail, name, replyTo string
	}{
		{&models.User{Name: "Alice Smith", Email: "alice@corp.test"}, "calendar@example.com", "Alice Smith via Calendar", "alice@corp.test"},
		{&models.User{Email: "bob@corp.test"}, "calendar@example.com", "bob@corp.test via Calendar", "bob@corp.test"},
		{nil, "calendar@example.com", "Calendar", ""},
	}
	for _, c := range cases {
		from, name, reply := serverSender(cfg, c.sender)
		if from != c.fromEmail || name != c.name || reply != c.replyTo {
			t.Errorf("serverSender(%+v) = %q, %q, %q; want %q, %q, %q", c.sender, from, name, reply, c.fromEmail, c.name, c.replyTo)
		}
	}
	if _, name, _ := serverSender(&smtp.Config{FromEmail: "c@example.com"}, &models.User{Name: "Alice"}); name != "Alice" {
		t.Errorf("no SMTP_FROM_NAME: name = %q, want Alice", name)
	}
}

func TestMailDeliveryOptions(t *testing.T) {
	svc := &Service{}
	cal := &models.Calendar{ID: "c1", MailDelivery: "", ByoSmtpStatus: ""}

	// Nothing configured: only auto is available, and it cannot send.
	st, err := svc.MailDelivery(cal, linkedAs(false))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode != "auto" || st.Route != "" || st.Reason == "" {
		t.Fatalf("bare server: %+v", st)
	}
	avail := func(st *MailDeliveryState) map[string]bool {
		m := map[string]bool{}
		for _, o := range st.Options {
			m[o.Mode] = o.Available
		}
		return m
	}
	if got := avail(st); !got["auto"] || got["smtp"] || got["relay"] || got["system"] {
		t.Fatalf("bare server options: %v", got)
	}

	// Relay, server SMTP and a saved calendar SMTP server.
	relay := airsend.New("https://relay.invalid/mail", "token", "secret", time.Second)
	if relay == nil {
		t.Fatal("airsend.New returned nil for a complete config")
	}
	svc.SetMailRelay(relay)
	svc.SetServerSMTP(&smtp.Config{Host: "smtp.example.com", FromEmail: "calendar@example.com"})
	svc.SetRelayLabel("Company mail")
	cal.ByoSmtpStatus, cal.ByoSmtpFrom = "failing", "me@corp.test"

	st, err = svc.MailDelivery(cal, linkedAs(true))
	if err != nil {
		t.Fatal(err)
	}
	if got := avail(st); !got["auto"] || !got["smtp"] || !got["relay"] || !got["system"] {
		t.Fatalf("full server options: %v", got)
	}
	if st.Route != models.MailDeliveryRelay {
		t.Fatalf("auto with a failing own SMTP and a linked account: route %q, want relay", st.Route)
	}
	for _, o := range st.Options {
		switch o.Mode {
		case "relay":
			if o.Label != "Company mail" {
				t.Errorf("relay label %q", o.Label)
			}
		case "system":
			if o.FromEmail != "calendar@example.com" {
				t.Errorf("system from %q", o.FromEmail)
			}
		case "smtp":
			if o.Status != "failing" || o.FromEmail != "me@corp.test" {
				t.Errorf("smtp option %+v", o)
			}
		}
	}

	// A local account cannot use the relay.
	st, _ = svc.MailDelivery(cal, linkedAs(false))
	if avail(st)["relay"] || st.Route != models.MailDeliverySystem {
		t.Fatalf("local account: relay available=%v route=%q", avail(st)["relay"], st.Route)
	}

	// An empty host turns the server SMTP off.
	svc.SetServerSMTP(&smtp.Config{Host: " "})
	if svc.serverSMTP != nil {
		t.Fatal("empty host must leave server SMTP off")
	}
}

// TestSendServerMail sends one invitation through a fake SMTP server and checks the envelope
// and headers: the server's address sends, the person is named and gets the replies.
func TestSendServerMail(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot listen: %v", err)
	}
	defer ln.Close()

	type received struct{ from, to, data string }
	got := make(chan received, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		r := bufio.NewReader(conn)
		say := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
		var rec received
		say("220 fake ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.TrimRight(line, "\r\n")
			switch up := strings.ToUpper(cmd); {
			case strings.HasPrefix(up, "EHLO"), strings.HasPrefix(up, "HELO"):
				say("250 fake")
			case strings.HasPrefix(up, "MAIL FROM:"):
				rec.from = strings.Trim(cmd[len("MAIL FROM:"):], "<> ")
				say("250 ok")
			case strings.HasPrefix(up, "RCPT TO:"):
				rec.to = strings.Trim(cmd[len("RCPT TO:"):], "<> ")
				say("250 ok")
			case up == "DATA":
				say("354 go ahead")
				var b strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					b.WriteString(l)
				}
				rec.data = b.String()
				say("250 queued")
				got <- rec
			case up == "QUIT":
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()

	port := ln.Addr().(*net.TCPAddr).Port
	cfg := &smtp.Config{Host: "127.0.0.1", Port: port, Encryption: "none", FromEmail: "calendar@example.com", FromName: "Calendar"}
	svc := &Service{publicBaseURL: "https://cal.example.com", jwtSecret: "unit-test-secret-not-a-real-one"}
	start := time.Date(2027, 1, 5, 15, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	event := &models.Event{UID: "ev-1", Summary: "Planning", DTStart: start, DTEnd: &end, Organizer: "mailto:alice@corp.test"}
	msg := &models.SchedulingMessage{ID: "m1", TenantID: 7, EventUID: "ev-1", Method: "REQUEST",
		RecipientEmail: "guest@other.test", RawICS: "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nEND:VCALENDAR\r\n"}

	if err := svc.sendServerMail(cfg, msg, event, &models.User{Name: "Alice Smith", Email: "alice@corp.test"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case rec := <-got:
		if rec.from != "calendar@example.com" || rec.to != "guest@other.test" {
			t.Errorf("envelope from %q to %q", rec.from, rec.to)
		}
		if !strings.Contains(rec.data, "Alice Smith via Calendar") || !strings.Contains(rec.data, "<calendar@example.com>") {
			t.Errorf("From header does not name the sender via the server address:\n%s", headerBlock(rec.data))
		}
		if !strings.Contains(rec.data, "Reply-To: alice@corp.test") {
			t.Errorf("Reply-To is not the sender:\n%s", headerBlock(rec.data))
		}
		if !strings.Contains(rec.data, "Subject:") || !strings.Contains(rec.data, "text/calendar") {
			t.Errorf("not an invitation email:\n%s", headerBlock(rec.data))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fake SMTP server received nothing")
	}
}

func headerBlock(data string) string {
	if i := strings.Index(data, "\r\n\r\n"); i >= 0 {
		return data[:i]
	}
	return data
}
