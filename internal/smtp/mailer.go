package smtp

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/google/uuid"
)

// InvitationData holds metadata required to render the invitation email.
type InvitationData struct {
	SenderEmail    string
	SenderName     string
	RecipientEmail string
	ReplyTo        string
	Subject        string
	Method         string // "REQUEST", "CANCEL", "REPLY"
	Summary        string
	Description    string
	Location       string
	StartFormatted string
	EndFormatted   string
	Organizer      string
	RawICS         string
	RSVPAcceptURL  string
	RSVPTentURL    string
	RSVPDeclURL    string

	// Shown in the HTML part
	RecipientName      string // guest's display name, for the greeting
	DayOfMonth         string // "18": the start day in the event's zone, for the calendar leaf
	MonthShort         string // "NOV": uppercase 3-letter month for the calendar leaf header
	IsUpdate           bool   // REQUEST that changes an earlier invitation
	MeetingURL         string // video meeting link, shown as "Join meeting"
	GoogleCalendarURL  string // "Add to calendar" links (REQUEST only)
	OutlookCalendarURL string
	ICSURL             string // .ics download, used for Apple and "Other"
}

// EmailIconBaseURL hosts the PNG icons of the "Add to calendar" buttons (Gmail shows no SVG).
const EmailIconBaseURL = "https://airsend.in/email-icons/"

// The email footer: "Sent with <brandName> Calendar", plus " · Powered by <brandPoweredBy>" when
// that is set. Defaults: Airsend, Enjoys. Set them once at startup with SetBrand.
var (
	brandName      = "Airsend"
	brandPoweredBy = "Enjoys"
)

// SetBrand sets the footer's product name (BRAND_NAME; empty keeps the current one) and its
// "Powered by" text (BRAND_POWERED_BY; empty leaves it out).
func SetBrand(name, poweredBy string) {
	if name = strings.TrimSpace(name); name != "" {
		brandName = name
	}
	brandPoweredBy = strings.TrimSpace(poweredBy)
}

// footerText is the line at the bottom of every email.
func footerText() string {
	s := "Sent with " + brandName + " Calendar"
	if brandPoweredBy != "" {
		s += " · Powered by " + brandPoweredBy
	}
	return s
}

// BuildInvitationMIME builds an RFC 5322 MIME multipart/alternative message
// containing a text part, an HTML part with 1-click RSVP buttons, and the RFC 5545 .ics payload.
func BuildInvitationMIME(data *InvitationData) ([]byte, error) {
	var buf bytes.Buffer

	// Headers
	// Header values must never contain CR/LF (header injection); non-ASCII is RFC 2047 encoded.
	fromHeader := stripCRLF(data.SenderEmail)
	if data.SenderName != "" {
		fromHeader = (&mail.Address{Name: stripCRLF(data.SenderName), Address: fromHeader}).String()
	}
	messageID := fmt.Sprintf("<%s@caldev>", uuid.New().String())
	dateHeader := time.Now().UTC().Format(time.RFC1123Z)

	buf.WriteString(fmt.Sprintf("From: %s\r\n", fromHeader))
	buf.WriteString(fmt.Sprintf("To: <%s>\r\n", stripCRLF(data.RecipientEmail)))
	if replyTo := stripCRLF(data.ReplyTo); replyTo != "" {
		buf.WriteString(fmt.Sprintf("Reply-To: %s\r\n", replyTo))
	}
	buf.WriteString(fmt.Sprintf("Subject: %s\r\n", mime.QEncoding.Encode("utf-8", stripCRLF(data.Subject))))
	buf.WriteString(fmt.Sprintf("Date: %s\r\n", dateHeader))
	buf.WriteString(fmt.Sprintf("Message-ID: %s\r\n", messageID))
	buf.WriteString("MIME-Version: 1.0\r\n")

	// Multipart Alternative
	writer := multipart.NewWriter(&buf)
	buf.WriteString(fmt.Sprintf("Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", writer.Boundary()))

	// 1. Text Plain Part
	textHeader := make(textproto.MIMEHeader)
	textHeader.Set("Content-Type", "text/plain; charset=UTF-8")
	textHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	textPart, err := writer.CreatePart(textHeader)
	if err != nil {
		return nil, err
	}
	if err := writeQuotedPrintable(textPart, generatePlainTextBody(data)); err != nil {
		return nil, err
	}

	// 2. HTML Part
	htmlHeader := make(textproto.MIMEHeader)
	htmlHeader.Set("Content-Type", "text/html; charset=UTF-8")
	htmlHeader.Set("Content-Transfer-Encoding", "quoted-printable")
	htmlPart, err := writer.CreatePart(htmlHeader)
	if err != nil {
		return nil, err
	}
	if err := writeQuotedPrintable(htmlPart, generateHTMLBody(data)); err != nil {
		return nil, err
	}

	// 3. Calendar .ics Part
	method := data.Method
	if method == "" {
		method = "REQUEST"
	}
	icsHeader := make(textproto.MIMEHeader)
	icsHeader.Set("Content-Type", fmt.Sprintf("text/calendar; method=%s; charset=UTF-8; name=\"invite.ics\"", method))
	icsHeader.Set("Content-Transfer-Encoding", "7bit")
	icsHeader.Set("Content-Disposition", "inline; filename=\"invite.ics\"")
	icsPart, err := writer.CreatePart(icsHeader)
	if err != nil {
		return nil, err
	}
	// Ensure CRLF endings in raw ICS
	icsNormalized := strings.ReplaceAll(data.RawICS, "\r\n", "\n")
	icsNormalized = strings.ReplaceAll(icsNormalized, "\n", "\r\n")
	if _, err := icsPart.Write([]byte(icsNormalized)); err != nil {
		return nil, err
	}

	if err := writer.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func generatePlainTextBody(d *InvitationData) string {
	var sb strings.Builder
	switch d.Method {
	case "CANCEL":
		sb.WriteString("EVENT CANCELLATION NOTICE\n\n")
		sb.WriteString(fmt.Sprintf("The event %q has been canceled.\n\n", d.Summary))
	case "REPLY":
		sb.WriteString("CALENDAR RSVP UPDATE\n\n")
		sb.WriteString(fmt.Sprintf("Response received for: %s\n\n", d.Summary))
	default:
		sb.WriteString("CALENDAR INVITATION\n\n")
		sb.WriteString(fmt.Sprintf("You are invited to: %s\n\n", d.Summary))
	}

	if d.StartFormatted != "" {
		sb.WriteString(fmt.Sprintf("When: %s", d.StartFormatted))
		if d.EndFormatted != "" {
			sb.WriteString(fmt.Sprintf(" - %s", d.EndFormatted))
		}
		sb.WriteString("\n")
	}
	if d.Location != "" {
		sb.WriteString(fmt.Sprintf("Where: %s\n", d.Location))
	}
	if d.Organizer != "" {
		sb.WriteString(fmt.Sprintf("Organizer: %s\n", d.Organizer))
	}
	if d.Description != "" {
		sb.WriteString(fmt.Sprintf("\nDetails:\n%s\n", d.Description))
	}

	if d.Method == "REQUEST" && d.RSVPAcceptURL != "" {
		sb.WriteString("\nRSVP via web:\n")
		sb.WriteString(fmt.Sprintf("  Accept:    %s\n", d.RSVPAcceptURL))
		if d.RSVPTentURL != "" {
			sb.WriteString(fmt.Sprintf("  Tentative: %s\n", d.RSVPTentURL))
		}
		sb.WriteString(fmt.Sprintf("  Decline:   %s\n", d.RSVPDeclURL))
	}

	return sb.String()
}

// Email HTML: tables and inline styles only, so Gmail, Outlook, Apple Mail and Airsend Webmail render cleanly.
const (
	mailFont     = "-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif"
	mailBlue     = "#2563EB"
	mailInk      = "#0F172A"
	mailMuted    = "#64748B"
	mailSubtle   = "#475569"
	mailCalPill  = "display:inline-block;margin:0 8px 8px 0;padding:7px 12px;border:1px solid #CBD5E1;border-radius:8px;background:#FFFFFF;color:#1E293B;font-size:12px;font-weight:600;line-height:18px;text-decoration:none;white-space:nowrap"
	mailBadgeCss = "display:inline-block;width:16px;height:16px;border-radius:4px;background:%s;color:#FFFFFF;font-size:10px;font-weight:700;line-height:16px;text-align:center;margin-right:7px;vertical-align:middle"
)

func mailCalendarBadge(bg, text string) string {
	return fmt.Sprintf("<span style=\"%s\">%s</span>", fmt.Sprintf(mailBadgeCss, bg), escapeHTML(text))
}

func mailCalPillLink(href, label, badgeBg, badgeText string) string {
	return fmt.Sprintf(
		"<a href=\"%s\" target=\"_blank\" rel=\"noopener noreferrer\" style=\"%s\">%s<span style=\"vertical-align:middle\">%s</span></a>",
		escapeHTML(href), mailCalPill, mailCalendarBadge(badgeBg, badgeText), escapeHTML(label),
	)
}

func mailRsvpButton(href, label, bg, fg, border string) string {
	style := fmt.Sprintf(
		"display:inline-block;margin:0 8px 8px 0;padding:8px 18px;border:1px solid %s;border-radius:9999px;background:%s;color:%s;font-size:13px;font-weight:600;line-height:18px;text-decoration:none;white-space:nowrap",
		border, bg, fg,
	)
	return fmt.Sprintf("<a href=\"%s\" target=\"_blank\" rel=\"noopener noreferrer\" style=\"%s\">%s</a>", escapeHTML(href), style, escapeHTML(label))
}

func mailLocationDisplay(location, meetingURL string) string {
	cleaned := location
	if meetingURL != "" {
		cleaned = strings.ReplaceAll(cleaned, meetingURL, "")
		cleaned = strings.TrimSpace(cleaned)
		cleaned = strings.Trim(cleaned, "·|,;- ")
		cleaned = strings.TrimSpace(cleaned)
	}
	return cleaned
}

// mailGreetingName: the guest's first name, else the part of the address before "@".
func mailGreetingName(name, email string) string {
	if f := strings.Fields(name); len(f) > 0 {
		return f[0]
	}
	local, _, _ := strings.Cut(email, "@")
	return local
}

func generateHTMLBody(d *InvitationData) string {
	cancelled := d.Method == "CANCEL"
	isReply := d.Method == "REPLY"
	who := mailGreetingName(d.RecipientName, d.RecipientEmail)

	eyebrow, eyebrowBg, eyebrowFg := "Invitation", "#DBEAFE", "#1D4ED8"
	subtitle := "You are invited to this event."
	if who != "" {
		subtitle = fmt.Sprintf("Hi %s, you are invited to this event.", who)
	}
	leafTopBg := mailBlue

	switch {
	case cancelled:
		eyebrow, eyebrowBg, eyebrowFg = "Cancelled", "#FEE2E2", "#B91C1C"
		leafTopBg = "#DC2626"
		if who != "" {
			subtitle = fmt.Sprintf("Hi %s, this event has been cancelled.", who)
		} else {
			subtitle = "This event has been cancelled."
		}
	case isReply:
		eyebrow, eyebrowBg, eyebrowFg = "Guest Reply", "#D1FAE5", "#047857"
		leafTopBg = "#059669"
		subtitle = "A guest replied to your invitation."
	case d.IsUpdate:
		eyebrow, eyebrowBg, eyebrowFg = "Updated Invitation", "#E0E7FF", "#4338CA"
		leafTopBg = "#4F46E5"
		if who != "" {
			subtitle = fmt.Sprintf("Hi %s, this event has been updated.", who)
		} else {
			subtitle = "This event has been updated."
		}
	}

	var sb strings.Builder
	sb.WriteString("<!DOCTYPE html><html><head><meta charset=\"UTF-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"></head>")
	sb.WriteString(fmt.Sprintf("<body style=\"margin:0;padding:0;background:#F4F6FA;font-family:%s;color:%s\">", mailFont, mailInk))
	sb.WriteString("<table role=\"presentation\" width=\"100%\" cellpadding=\"0\" cellspacing=\"0\" border=\"0\" style=\"background:#F4F6FA\"><tr><td align=\"center\" style=\"padding:28px 14px\">")
	sb.WriteString("<table role=\"presentation\" width=\"100%\" cellpadding=\"0\" cellspacing=\"0\" border=\"0\" style=\"max-width:600px;background:#FFFFFF;border:1px solid #E2E8F0;border-radius:16px;overflow:hidden\">")

	// Header
	sb.WriteString("<tr><td style=\"padding:24px 24px 20px;border-bottom:1px solid #EEF2F6\">")
	sb.WriteString("<table role=\"presentation\" width=\"100%\" cellpadding=\"0\" cellspacing=\"0\" border=\"0\"><tr>")
	sb.WriteString("<td valign=\"top\" style=\"padding-right:16px\">")
	sb.WriteString(fmt.Sprintf("<span style=\"display:inline-block;padding:3px 9px;border-radius:9999px;background:%s;color:%s;font-size:11px;font-weight:700;letter-spacing:0.06em;text-transform:uppercase\">%s</span>", eyebrowBg, eyebrowFg, escapeHTML(eyebrow)))
	titleDeco := ""
	if cancelled {
		titleDeco = "text-decoration:line-through;color:#64748B;"
	}
	summary := d.Summary
	if summary == "" {
		summary = "(no title)"
	}
	sb.WriteString(fmt.Sprintf("<p style=\"margin:10px 0 4px;font-size:21px;font-weight:700;line-height:27px;color:%s;%s\">%s</p>", mailInk, titleDeco, escapeHTML(summary)))
	sb.WriteString(fmt.Sprintf("<p style=\"margin:0;font-size:13px;line-height:19px;color:%s\">%s</p>", mailMuted, escapeHTML(subtitle)))
	sb.WriteString("</td>")

	if d.DayOfMonth != "" {
		monthHdr := strings.TrimSpace(d.MonthShort)
		if monthHdr == "" {
			monthHdr = "CAL"
		}
		sb.WriteString("<td width=\"58\" valign=\"top\" align=\"right\">")
		sb.WriteString("<table role=\"presentation\" width=\"54\" cellpadding=\"0\" cellspacing=\"0\" border=\"0\" style=\"border:1px solid #E2E8F0;border-radius:12px;overflow:hidden;background:#FFFFFF;text-align:center\">")
		sb.WriteString(fmt.Sprintf("<tr><td style=\"background:%s;color:#FFFFFF;font-size:10px;font-weight:700;letter-spacing:0.08em;line-height:18px;text-transform:uppercase;padding:2px 0\">%s</td></tr>", leafTopBg, escapeHTML(monthHdr)))
		sb.WriteString(fmt.Sprintf("<tr><td style=\"color:%s;font-size:20px;font-weight:700;line-height:32px;padding:2px 0\">%s</td></tr>", mailInk, escapeHTML(d.DayOfMonth)))
		sb.WriteString("</table>")
		sb.WriteString("</td>")
	}
	sb.WriteString("</tr></table>")
	sb.WriteString("</td></tr>")

	// Event Details
	sb.WriteString("<tr><td style=\"padding:20px 24px\">")
	sb.WriteString("<table role=\"presentation\" width=\"100%\" cellpadding=\"0\" cellspacing=\"0\" border=\"0\">")

	if d.StartFormatted != "" {
		when := d.StartFormatted
		if d.EndFormatted != "" {
			when += " – " + d.EndFormatted
		}
		sb.WriteString("<tr>")
		sb.WriteString(fmt.Sprintf("<td width=\"86\" valign=\"top\" style=\"padding:0 12px 12px 0;font-size:13px;font-weight:600;color:%s\">When</td>", mailMuted))
		sb.WriteString(fmt.Sprintf("<td valign=\"top\" style=\"padding:0 0 12px;font-size:14px;font-weight:500;line-height:20px;color:%s\">%s</td>", mailInk, escapeHTML(when)))
		sb.WriteString("</tr>")
	}

	if locText := mailLocationDisplay(d.Location, d.MeetingURL); locText != "" {
		sb.WriteString("<tr>")
		sb.WriteString(fmt.Sprintf("<td width=\"86\" valign=\"top\" style=\"padding:0 12px 12px 0;font-size:13px;font-weight:600;color:%s\">Where</td>", mailMuted))
		sb.WriteString(fmt.Sprintf("<td valign=\"top\" style=\"padding:0 0 12px;font-size:14px;line-height:20px;color:%s\">%s</td>", mailSubtle, escapeHTML(locText)))
		sb.WriteString("</tr>")
	}

	if d.Organizer != "" {
		org := strings.TrimPrefix(strings.TrimPrefix(d.Organizer, "mailto:"), "MAILTO:")
		sb.WriteString("<tr>")
		sb.WriteString(fmt.Sprintf("<td width=\"86\" valign=\"top\" style=\"padding:0 12px 12px 0;font-size:13px;font-weight:600;color:%s\">Organizer</td>", mailMuted))
		sb.WriteString(fmt.Sprintf("<td valign=\"top\" style=\"padding:0 0 12px;font-size:14px;line-height:20px;color:%s\">%s</td>", mailSubtle, escapeHTML(org)))
		sb.WriteString("</tr>")
	}
	sb.WriteString("</table>")

	if d.MeetingURL != "" && !cancelled {
		sb.WriteString("<div style=\"margin-top:6px\">")
		sb.WriteString(fmt.Sprintf("<a href=\"%s\" target=\"_blank\" rel=\"noopener noreferrer\" style=\"display:inline-block;background:%s;color:#FFFFFF;font-size:14px;font-weight:600;line-height:20px;padding:10px 20px;border-radius:8px;text-decoration:none\">Join meeting</a>", escapeHTML(d.MeetingURL), mailBlue))
		sb.WriteString(fmt.Sprintf("<div style=\"margin-top:6px;font-size:12px;color:%s;word-break:break-all\">%s</div>", mailMuted, escapeHTML(d.MeetingURL)))
		sb.WriteString("</div>")
	}

	if d.Description != "" {
		sb.WriteString(fmt.Sprintf("<div style=\"margin-top:16px;padding:12px 14px;background:#F8FAFC;border:1px solid #E2E8F0;border-radius:10px;font-size:13px;line-height:20px;color:#334155;white-space:pre-wrap\">%s</div>", escapeHTML(d.Description)))
	}
	sb.WriteString("</td></tr>")

	hasRSVP := d.Method == "REQUEST" && d.RSVPAcceptURL != ""
	hasAddLinks := d.Method == "REQUEST" && (d.GoogleCalendarURL != "" || d.OutlookCalendarURL != "" || d.ICSURL != "")
	if hasRSVP || hasAddLinks {
		sb.WriteString("<tr><td style=\"background:#F8FAFC;border-top:1px solid #EEF2F6;padding:18px 24px\">")
		if hasRSVP {
			sb.WriteString(fmt.Sprintf("<p style=\"margin:0 0 10px;font-size:13px;font-weight:600;color:%s\">Going?</p><div>", mailSubtle))
			sb.WriteString(mailRsvpButton(d.RSVPAcceptURL, "Yes", "#059669", "#FFFFFF", "#059669"))
			if d.RSVPTentURL != "" {
				sb.WriteString(mailRsvpButton(d.RSVPTentURL, "Maybe", "#FFFFFF", "#B45309", "#FCD34D"))
			}
			sb.WriteString(mailRsvpButton(d.RSVPDeclURL, "No", "#FFFFFF", "#B91C1C", "#FCA5A5"))
			sb.WriteString("</div>")
		}
		if hasAddLinks {
			topMargin := "0"
			if hasRSVP {
				topMargin = "16px"
			}
			sb.WriteString(fmt.Sprintf("<p style=\"margin:%s 0 10px;font-size:12px;font-weight:600;color:%s\">Add to calendar</p><div>", topMargin, mailMuted))
			if d.GoogleCalendarURL != "" {
				sb.WriteString(mailCalPillLink(d.GoogleCalendarURL, "Google", "#4285F4", "G"))
			}
			if d.OutlookCalendarURL != "" {
				sb.WriteString(mailCalPillLink(d.OutlookCalendarURL, "Outlook", "#0078D4", "O"))
			}
			if d.ICSURL != "" {
				sb.WriteString(mailCalPillLink(d.ICSURL, "Apple", "#111827", "A"))
				sb.WriteString(mailCalPillLink(d.ICSURL, "Other (.ics)", "#475569", "+"))
			}
			sb.WriteString("</div>")
		}
		sb.WriteString("</td></tr>")
	}

	sb.WriteString("</table>")
	sb.WriteString("<table role=\"presentation\" width=\"100%\" cellpadding=\"0\" cellspacing=\"0\" border=\"0\" style=\"max-width:600px\"><tr><td align=\"center\" style=\"padding:16px 8px 0;font-size:12px;color:#94A3B8\">" + html.EscapeString(footerText()) + "</td></tr></table>")
	sb.WriteString("</td></tr></table></body></html>")
	return sb.String()
}

var escapeHTML = html.EscapeString

var crlfStripper = strings.NewReplacer("\r", "", "\n", "")

// stripCRLF removes CR and LF so a value cannot start a new header line.
func stripCRLF(s string) string {
	return crlfStripper.Replace(s)
}

// writeQuotedPrintable writes body to w as quoted-printable (UTF-8 safe, lines wrapped at 76 chars).
func writeQuotedPrintable(w io.Writer, body string) error {
	qp := quotedprintable.NewWriter(w)
	if _, err := qp.Write([]byte(body)); err != nil {
		return err
	}
	return qp.Close()
}
