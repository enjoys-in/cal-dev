package airsend

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/enjoys-in/cal-dev/internal/version"
)

// MCPKey is airsend-api's answer about a personal MCP API key ("as_mcp_...").
type MCPKey struct {
	Active    bool   `json:"active"`
	Email     string `json:"email,omitempty"`
	AccountID int    `json:"account_id,omitempty"`
	Scope     string `json:"scope,omitempty"`
	KeyID     string `json:"key_id,omitempty"`
	Exp       int64  `json:"exp,omitempty"` // unix seconds; 0 = no expiry
}

// IntrospectURL derives airsend-api's MCP key introspection route from the calendar mail route
// (both live under /api/v1/internal): .../internal/calendar/mail → .../internal/mcp/introspect.
func IntrospectURL(mailURL string) string {
	base := strings.TrimRight(mailURL, "/")
	if !strings.HasSuffix(base, "/calendar/mail") {
		return ""
	}
	return strings.TrimSuffix(base, "/calendar/mail") + "/mcp/introspect"
}

// IntrospectMCPKey asks airsend-api whether key is a valid MCP API key that may be used at
// resource (this MCP server's URL). The request is signed like SendCalendarMail. An inactive
// key is (&MCPKey{Active: false}, nil); an error means airsend-api could not be asked.
func (c *Client) IntrospectMCPKey(ctx context.Context, url, key, resource string) (*MCPKey, error) {
	body, err := json.Marshal(map[string]string{"token": key, "resource": resource})
	if err != nil {
		return nil, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(c.secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Caldev-Timestamp", ts)
	req.Header.Set("X-Caldev-Signature", hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("User-Agent", version.UserAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("airsend: introspect: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("airsend: introspect: HTTP %d: %s", resp.StatusCode, summarize(raw))
	}
	var out MCPKey
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("airsend: introspect: bad response: %w", err)
	}
	return &out, nil
}

func summarize(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
