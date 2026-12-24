// Package standalone is the driver for CalDev on its own (CALDEV_MODE=standalone):
//
//   - Directory: none. Accounts are CalDev's own (onboarding API, admin API).
//   - Mail relay: none. Calendars send with their own SMTP server or the server-wide one.
//   - MCP API keys: as_mcp_ keys issued by CalDev (/api/mcp-keys), stored hashed in
//     caldev.mcp_keys and checked there on every request, so a revoked key stops at once.
package standalone

import (
	"context"
	"errors"

	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/enjoys-in/cal-dev/internal/driver"
)

func init() { driver.Register(config.ModeStandalone, New) }

// Driver is CalDev without a host system.
type Driver struct{ keys *driver.MCPKeys }

// New builds the standalone driver. It needs CalDev's key table (Deps.Keys).
func New(deps driver.Deps) (driver.Driver, error) {
	if deps.Keys == nil {
		return nil, errors.New("standalone driver: no MCP key store")
	}
	return &Driver{keys: &driver.MCPKeys{Check: CheckKey(deps.Keys), Issue: true}}, nil
}

// Name is "standalone".
func (d *Driver) Name() string { return config.ModeStandalone }

// Directory is nil: CalDev's own accounts only.
func (d *Driver) Directory() driver.Directory { return nil }

// MailRelay is nil: no mail relay.
func (d *Driver) MailRelay() driver.MailRelay { return nil }

// MCPKeys checks keys in CalDev's database, without a cache.
func (d *Driver) MCPKeys() *driver.MCPKeys { return d.keys }

// CheckKey checks as_mcp_ keys in CalDev's key table. Unknown, revoked and expired keys are
// inactive (no error); an error means the database could not be asked.
func CheckKey(keys driver.KeyStore) func(context.Context, string) (driver.KeyInfo, error) {
	return func(ctx context.Context, key string) (driver.KeyInfo, error) {
		k, email, err := keys.LookupMCPKey(ctx, key)
		if err != nil || k == nil {
			return driver.KeyInfo{}, err
		}
		info := driver.KeyInfo{Active: true, Email: email, Scope: "calendar"}
		if k.ExpiresAt != nil {
			info.Exp = *k.ExpiresAt
		}
		return info, nil
	}
}

// IssuesOAuth: users sign in to CalDev itself, so CalDev is the OAuth server for MCP clients.
func (d *Driver) IssuesOAuth() bool { return true }
