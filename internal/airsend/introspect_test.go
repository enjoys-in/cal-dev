package airsend

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIntrospectURL(t *testing.T) {
	got := IntrospectURL("https://api.airsend.in/api/v1/internal/calendar/mail")
	if got != "https://api.airsend.in/api/v1/internal/mcp/introspect" {
		t.Fatalf("got %q", got)
	}
	if IntrospectURL("https://example.com/other") != "" {
		t.Fatal("unknown route shape should give no URL")
	}
}

func TestIntrospectMCPKeySignsAndParses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte("sec"))
		mac.Write([]byte(r.Header.Get("X-Caldev-Timestamp") + "."))
		mac.Write(body)
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-Caldev-Signature") != hex.EncodeToString(mac.Sum(nil)) {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"active":true,"email":"me@airsend.in","scope":"calendar","exp":0}`))
	}))
	defer srv.Close()

	c := New(srv.URL+"/calendar/mail", "tok", "sec", time.Second)
	k, err := c.IntrospectMCPKey(context.Background(), srv.URL, "as_mcp_x", "https://cal/mcp")
	if err != nil || !k.Active || k.Email != "me@airsend.in" || k.Scope != "calendar" {
		t.Fatalf("k=%+v err=%v", k, err)
	}
	bad := New(srv.URL, "tok", "wrong", time.Second)
	if _, err := bad.IntrospectMCPKey(context.Background(), srv.URL, "as_mcp_x", ""); err == nil {
		t.Fatal("a rejected request must be an error")
	}
}
