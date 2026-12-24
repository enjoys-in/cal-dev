// Package airsend is the driver for Airsend (CALDEV_MODE=airsend, the default):
//
//   - Directory: Airsend mailboxes (public.mail_accounts, with the calendar switch in
//     public.account_settings) in the same database.
//   - Mail relay: airsend-api's signed internal route (AIRSEND_INTERNAL_URL).
//   - MCP API keys: as_mcp_ keys made in Airsend, checked with airsend-api
//     (AIRSEND_MCP_INTROSPECT_URL, default derived from AIRSEND_INTERNAL_URL), cached briefly.
package airsend

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	airsendapi "github.com/enjoys-in/cal-dev/internal/airsend"
	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/enjoys-in/cal-dev/internal/driver"
	"github.com/lib/pq"
)

func init() { driver.Register(config.ModeAirsend, New) }

// Driver connects CalDev to Airsend.
type Driver struct {
	dir    *Directory
	client *airsendapi.Client
	keys   *driver.MCPKeys
}

// New builds the Airsend driver from the AIRSEND_* settings.
func New(deps driver.Deps) (driver.Driver, error) {
	cfg := deps.Config
	d := &Driver{}
	if deps.DB != nil {
		d.dir = NewDirectory(deps.DB)
	}
	d.client = airsendapi.New(cfg.Airsend.InternalURL, cfg.Airsend.Token, cfg.Airsend.Secret, cfg.Airsend.Timeout)
	if d.client == nil {
		log.Printf("WARNING: AIRSEND_INTERNAL_URL is not set (check that docker-compose passes it): invitation emails of Airsend accounts cannot be sent; only calendars with their own SMTP can send")
		return d, nil
	}
	log.Printf("Calendar emails of internal accounts go to airsend-api (%s)", cfg.Airsend.InternalURL)

	introspectURL := cfg.MCP.IntrospectURL
	if introspectURL == "" {
		introspectURL = airsendapi.IntrospectURL(cfg.Airsend.InternalURL)
	}
	if introspectURL != "" {
		client, resource := d.client, deps.Resource
		d.keys = &driver.MCPKeys{
			Cache: true,
			Check: func(ctx context.Context, key string) (driver.KeyInfo, error) {
				k, err := client.IntrospectMCPKey(ctx, introspectURL, key, resource)
				if err != nil {
					return driver.KeyInfo{}, err
				}
				info := driver.KeyInfo{Active: k.Active, Email: k.Email, Scope: k.Scope}
				if k.Exp > 0 {
					info.Exp = time.Unix(k.Exp, 0)
				}
				return info, nil
			},
		}
	}
	return d, nil
}

// Name is "airsend".
func (d *Driver) Name() string { return config.ModeAirsend }

// Directory is Airsend's mailbox table.
func (d *Driver) Directory() driver.Directory {
	if d.dir == nil {
		return nil
	}
	return d.dir
}

// MailRelay is airsend-api, nil when AIRSEND_INTERNAL_URL is not set.
func (d *Driver) MailRelay() driver.MailRelay {
	if d.client == nil {
		return nil // not a typed nil inside the interface
	}
	return d.client
}

// MCPKeys checks as_mcp_ keys with airsend-api, nil without its URL.
func (d *Driver) MCPKeys() *driver.MCPKeys { return d.keys }

// Directory reads Airsend mailboxes from public.mail_accounts and their calendar switch from
// public.account_settings (calender_config->>'enable_calender'). It never writes there.
type Directory struct{ db *sql.DB }

// NewDirectory reads Airsend's tables through db.
func NewDirectory(db *sql.DB) *Directory { return &Directory{db: db} }

const hostColumns = `m.id, lower(m.email), COALESCE(m.name, ''), COALESCE(m.tenant_name, ''),
	COALESCE(m.type, 'USER'), upper(COALESCE(m.status, 'ACTIVE')),
	COALESCE(st.calender_config->>'enable_calender', 'false') = 'true'`

// LookupEmail returns the mailbox for email, a usable one first, then the lowest id.
func (d *Directory) LookupEmail(ctx context.Context, email string) (*driver.HostAccount, error) {
	return d.scan(d.db.QueryRowContext(ctx, `SELECT `+hostColumns+`
		FROM public.mail_accounts m
		LEFT JOIN public.account_settings st ON st.email_id = m.email
		WHERE lower(m.email) = $1
		ORDER BY (upper(COALESCE(m.status, 'ACTIVE')) = 'ACTIVE'
		          AND COALESCE(st.calender_config->>'enable_calender', 'false') = 'true') DESC, m.id
		LIMIT 1`, email))
}

// LookupID returns the mailbox with this id.
func (d *Directory) LookupID(ctx context.Context, id int) (*driver.HostAccount, error) {
	return d.scan(d.db.QueryRowContext(ctx, `SELECT `+hostColumns+`
		FROM public.mail_accounts m
		LEFT JOIN public.account_settings st ON st.email_id = m.email
		WHERE m.id = $1
		LIMIT 1`, id))
}

func (d *Directory) scan(row *sql.Row) (*driver.HostAccount, error) {
	var a driver.HostAccount
	err := row.Scan(&a.ID, &a.Email, &a.Name, &a.TenantName, &a.Type, &a.Status, &a.CalendarEnabled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case missingTables(err):
		return nil, driver.ErrNoDirectory
	case err != nil:
		return nil, err
	}
	return &a, nil
}

// missingTables reports a query that failed only because Airsend's tables (or a column) are not
// in this database: CalDev then runs as if there were no Airsend.
func missingTables(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && (pqErr.Code == "42P01" || pqErr.Code == "42703")
}
