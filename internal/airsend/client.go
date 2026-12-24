// Package airsend calls airsend-api's internal routes (service-to-service).
//
// Calendar emails of internal Airsend accounts are sent with
//
//	POST <AIRSEND_INTERNAL_URL>   (https://api.airsend.in/api/v1/internal/calendar/mail)
//	Authorization:      Bearer <token>
//	X-Caldev-Timestamp: <unix seconds>
//	X-Caldev-Signature: hex(HMAC_SHA256(secret, "<timestamp>.<body>"))
//
// The route is on the public domain, so the signature (exact body bytes) and the timestamp
// (±5 min on the receiver) stop a captured request from being changed or replayed.
package airsend

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/enjoys-in/cal-dev/internal/driver"
	"github.com/enjoys-in/cal-dev/internal/version"
)

// Client sends signed requests to airsend-api.
type Client struct {
	url    string
	token  string
	secret string
	http   *http.Client
}

// New returns a client, or nil when url is empty (feature off).
func New(url, token, secret string, timeout time.Duration) *Client {
	if url == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Client{url: url, token: token, secret: secret, http: &http.Client{Timeout: timeout}}
}

// The request types are the driver package's: CalDev builds a driver.CalendarMail and this
// client sends it as the JSON body.
type (
	Person        = driver.Person
	Sender        = driver.Sender
	Attendee      = driver.Attendee
	Event         = driver.Event
	RSVP          = driver.RSVP
	AddToCalendar = driver.AddToCalendar
	CalendarMail  = driver.CalendarMail
	SendError     = driver.SendError
)

// SendCalendarMail delivers one email request. nil means airsend-api accepted it
// (202) or had already handled this message id (409).
func (c *Client) SendCalendarMail(ctx context.Context, mail *CalendarMail) error {
	body, err := json.Marshal(mail)
	if err != nil {
		return &SendError{Relay: "airsend", Message: "marshal: " + err.Error()}
	}

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(c.secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return &SendError{Relay: "airsend", Message: "request: " + err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Caldev-Timestamp", ts)
	req.Header.Set("X-Caldev-Signature", hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("X-Caldev-Message-Id", mail.MessageID)
	req.Header.Set("User-Agent", version.UserAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		// network error / timeout: airsend-api may be down or restarting
		return &SendError{Relay: "airsend", Retryable: true, Message: err.Error()}
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	switch {
	case resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated:
		return nil
	case resp.StatusCode == http.StatusConflict:
		return nil // already handled on an earlier attempt
	}

	e := &SendError{Relay: "airsend", Status: resp.StatusCode, Message: responseMessage(respBody)}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusRequestTimeout,
		resp.StatusCode >= 500:
		e.Retryable = true
		e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	default:
		// 400 / 401 / 403 / 404 / 422: a bad request, token or sender won't fix itself
		e.Retryable = false
	}
	return e
}

func responseMessage(b []byte) string {
	var r struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &r) == nil && r.Message != "" {
		return r.Message
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// parseRetryAfter reads "120" (seconds) or an HTTP date; caps at 6 hours.
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = time.Until(t)
	}
	if d < 0 {
		d = 0
	}
	if d > 6*time.Hour {
		d = 6 * time.Hour
	}
	return d
}
