package driver_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/enjoys-in/cal-dev/internal/driver"
	_ "github.com/enjoys-in/cal-dev/internal/driver/airsend"
	_ "github.com/enjoys-in/cal-dev/internal/driver/standalone"
	"github.com/enjoys-in/cal-dev/internal/models"
)

type keyStore struct{}

func (keyStore) LookupMCPKey(_ context.Context, key string) (*models.MCPKey, string, error) {
	if key == "as_mcp_good" {
		return &models.MCPKey{ID: "1"}, "me@example.com", nil
	}
	return nil, "", nil
}

func TestRegistry(t *testing.T) {
	if got := strings.Join(driver.Names(), ","); got != "airsend,standalone" {
		t.Fatalf("names = %s", got)
	}
	_, err := driver.Open("acme", driver.Deps{Config: &config.Config{}})
	if err == nil || !strings.Contains(err.Error(), "airsend, standalone") {
		t.Fatalf("unknown driver: %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("a duplicate name must panic")
		}
	}()
	driver.Register("airsend", nil)
}

func TestAirsendDriver(t *testing.T) {
	// No AIRSEND_INTERNAL_URL: no relay (a nil interface, not a typed nil) and no key check.
	d, err := driver.Open("AIRSEND", driver.Deps{Config: &config.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name() != "airsend" || d.MailRelay() != nil || d.MCPKeys() != nil || d.Directory() != nil {
		t.Fatalf("bare airsend driver: relay %v keys %v dir %v", d.MailRelay(), d.MCPKeys(), d.Directory())
	}

	cfg := &config.Config{Airsend: config.AirsendConfig{
		InternalURL: "https://api.example/api/v1/internal/calendar/mail", Token: "t", Secret: "s", Timeout: time.Second}}
	d, err = driver.Open("airsend", driver.Deps{Config: cfg, Resource: "https://cal.example/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	k := d.MCPKeys()
	if d.MailRelay() == nil || k == nil || k.Check == nil || !k.Cache || k.Issue {
		t.Fatalf("airsend driver: relay %v keys %+v", d.MailRelay(), k)
	}
}

func TestStandaloneDriver(t *testing.T) {
	if _, err := driver.Open("standalone", driver.Deps{Config: &config.Config{}}); err == nil {
		t.Fatal("standalone needs a key store")
	}
	d, err := driver.Open("standalone", driver.Deps{Config: &config.Config{}, Keys: keyStore{}})
	if err != nil {
		t.Fatal(err)
	}
	k := d.MCPKeys()
	if d.Directory() != nil || d.MailRelay() != nil || k == nil || k.Cache || !k.Issue {
		t.Fatalf("standalone driver: %+v", k)
	}
	if info, err := k.Check(context.Background(), "as_mcp_good"); err != nil || !info.Active || info.Email != "me@example.com" || info.Scope != "calendar" {
		t.Fatalf("good key: %+v %v", info, err)
	}
	if info, err := k.Check(context.Background(), "as_mcp_bad"); err != nil || info.Active {
		t.Fatalf("bad key: %+v %v", info, err)
	}
}

func TestSendError(t *testing.T) {
	e := &driver.SendError{Relay: "airsend", Status: 503, Message: "busy"}
	if e.Error() != "airsend: HTTP 503: busy" {
		t.Fatal(e.Error())
	}
	if (&driver.SendError{Message: "down"}).Error() != "relay: down" {
		t.Fatal("default relay name")
	}
}
