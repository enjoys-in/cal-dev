package models

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSyncTokenPrefix(t *testing.T) {
	cases := map[string]string{
		"https://cal.example.org":  "https://cal.example.org/sync/",
		"https://cal.example.org/": "https://cal.example.org/sync/",
		" http://localhost:8443/ ": "http://localhost:8443/sync/",
		"":                         LegacySyncTokenPrefix,
		"   ":                      LegacySyncTokenPrefix,
	}
	for in, want := range cases {
		if got := SyncTokenPrefix(in); got != want {
			t.Errorf("SyncTokenPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewSyncToken(t *testing.T) {
	for _, base := range []string{"https://cal.example.org", ""} {
		prefix := SyncTokenPrefix(base)
		a, b := NewSyncToken(base), NewSyncToken(base)
		if a == b {
			t.Fatalf("NewSyncToken(%q) returned the same token twice: %q", base, a)
		}
		if !strings.HasPrefix(a, prefix) {
			t.Fatalf("NewSyncToken(%q) = %q, want prefix %q", base, a, prefix)
		}
		if _, err := uuid.Parse(strings.TrimPrefix(a, prefix)); err != nil {
			t.Fatalf("NewSyncToken(%q) = %q: suffix is not a UUID: %v", base, a, err)
		}
	}
	if got := NewSyncToken("https://cal.example.org"); strings.HasPrefix(got, LegacySyncTokenPrefix) {
		t.Fatalf("token with a public URL still uses the placeholder host: %q", got)
	}
}
