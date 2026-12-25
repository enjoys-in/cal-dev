package config

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config holds all configuration for the server.
type Config struct {
	// Mode is CALDEV_MODE: ModeAirsend (default) or ModeStandalone.
	Mode     string
	Server   ServerConfig
	Database DatabaseConfig
	Redis    RedisConfig // Valkey-compatible (wire protocol == Redis)
	Auth     AuthConfig
	App      AppConfig
	TLS      TLSConfig
	Worker   WorkerConfig
	Sharing  SharingConfig
	Airsend  AirsendConfig
	Mail     MailConfig
	MCP      MCPConfig
	Brand    BrandConfig
	// DefaultContact is the contact every new default address book starts with
	// (DEFAULT_CONTACT_NAME, _EMAIL, _ORG, _URL, _PHONE, _TITLE, _NOTE). Name and email both set empty: none.
	DefaultContact DefaultContactConfig
}

// DefaultContactConfig is the starter contact of new address books.
type DefaultContactConfig struct {
	Name         string
	Email        string
	Organization string
	URL          string
	Phone        string
	Title        string
	Note         string
}

// Modes (CALDEV_MODE).
const (
	// ModeAirsend: linked to Airsend. Airsend mailboxes become accounts (public.mail_accounts),
	// invitations of those accounts go through airsend-api (AIRSEND_INTERNAL_*), and personal MCP
	// API keys are created in Airsend and checked with it.
	ModeAirsend = "airsend"
	// ModeStandalone: CalDev on its own. Airsend's tables and AIRSEND_* settings are not used;
	// personal MCP API keys are created with /api/mcp-keys and checked in CalDev's database.
	ModeStandalone = "standalone"
)

// Standalone reports whether CalDev runs without Airsend (CALDEV_MODE=standalone).
func (c *Config) Standalone() bool { return c.Mode == ModeStandalone }

// MCPConfig controls the Model Context Protocol endpoint (/mcp), which lets AI clients use the
// calendar with the account's Airsend JWT (the same token as JMAP).
type MCPConfig struct {
	// Enabled serves /mcp and its OAuth protected-resource metadata (MCP_ENABLED, default true).
	Enabled bool
	// AuthorizationServers are the OAuth authorization server issuer URLs advertised in the
	// protected-resource metadata (RFC 9728), comma-separated in MCP_AUTHORIZATION_SERVERS —
	// airsend-api, which issues the Airsend JWTs. Default DefaultMCPAuthorizationServer in airsend
	// mode, none in standalone; set empty to advertise none. Empty: none advertised; clients must then be
	// given a token directly (Authorization: Bearer <jwt>). OAuth access tokens must carry one
	// of these as their iss. They are signed with a key derived from AUTH_JWT_SECRET
	// (mcpserver.AccessTokenKey), so there is no separate secret to configure.
	AuthorizationServers []string
	// IntrospectURL is airsend-api's MCP API key check (AIRSEND_MCP_INTROSPECT_URL, default
	// derived from AIRSEND_INTERNAL_URL). Signed with AIRSEND_INTERNAL_TOKEN / _SECRET.
	IntrospectURL string
	// AccessTokenKeyLabel derives the key OAuth access tokens are signed with:
	// HMAC-SHA256(AUTH_JWT_SECRET, label) (MCP_ACCESS_TOKEN_KEY_LABEL). Must match the
	// authorization server. Default DefaultAccessTokenKeyLabel.
	AccessTokenKeyLabel string
}

// BrandConfig is the product name shown in emails, .ics files and to MCP clients.
type BrandConfig struct {
	// Name (BRAND_NAME): .ics PRODID "-//<Name>//Calendar//EN", email footer
	// "Sent with <Name> Calendar", MCP server "<Name> Calendar".
	Name string
	// PoweredBy (BRAND_POWERED_BY): adds "Powered by <PoweredBy>" to the email footer and the MCP
	// server description. Set it empty to leave it out.
	PoweredBy string
	// URL (BRAND_URL): website shown to MCP clients. Set it empty for none.
	URL string
}

// Defaults of the deployment CalDev was built for. Each can be changed with the setting named in
// its comment.
const (
	DefaultBrandName      = "Airsend"            // BRAND_NAME
	DefaultBrandPoweredBy = "Enjoys"             // BRAND_POWERED_BY
	DefaultBrandURL       = "https://airsend.in" // BRAND_URL
	// The contact every new default address book starts with. Set DEFAULT_CONTACT_NAME and
	// DEFAULT_CONTACT_EMAIL empty for none.
	DefaultContactName         = "Mulayam Singh"               // DEFAULT_CONTACT_NAME
	DefaultContactEmail        = "mullayam06@outlook.com"      // DEFAULT_CONTACT_EMAIL
	DefaultContactOrg          = "Enjoys"                      // DEFAULT_CONTACT_ORG
	DefaultContactURL          = "https://enjoys.in"           // DEFAULT_CONTACT_URL
	DefaultContactPhone        = "+91 93063 73743"             // DEFAULT_CONTACT_PHONE
	DefaultContactTitle        = "Software Engineer"           // DEFAULT_CONTACT_TITLE
	DefaultContactNote         = "enjoys.in"                   // DEFAULT_CONTACT_NOTE
	DefaultAccessTokenKeyLabel = "airsend:mcp:access-token:v1" // MCP_ACCESS_TOKEN_KEY_LABEL
	// DefaultMCPAuthorizationServer is advertised to MCP clients in airsend mode
	// (MCP_AUTHORIZATION_SERVERS; set it empty to advertise none). Standalone has no default.
	DefaultMCPAuthorizationServer = "https://api.airsend.in"
	// DefaultCORSOrigins are allowed besides CORS_ALLOWED_ORIGINS (CORS_DEFAULT_ORIGINS; set it
	// empty to allow only CORS_ALLOWED_ORIGINS and the local dev ports).
	DefaultCORSOrigins = "https://airsend.in,https://calender.airsend.in"
)

// AirsendConfig is the airsend-api internal route that sends calendar emails of internal
// Airsend accounts (mail_accounts.account_origin = 'internal').
type AirsendConfig struct {
	// InternalURL is the full route, e.g. https://api.airsend.in/api/v1/internal/calendar/mail.
	// Empty = off: internal accounts then cannot send invitations (only a calendar's own SMTP can).
	InternalURL string
	Token       string        // Authorization: Bearer <Token>
	Secret      string        // HMAC-SHA256 key for X-Caldev-Signature (separate from Token)
	Timeout     time.Duration // per request
}

// MailConfig is outgoing mail that does not belong to one calendar.
//
// Each calendar picks how it sends (calendars.mail_delivery): auto, or only one of its own SMTP
// server, the mail relay or the server-wide SMTP server. auto tries them in that order.
type MailConfig struct {
	// SMTP is the server-wide SMTP server, the last step of auto. Off while SMTP_HOST is empty.
	SMTP SMTPConfig
	// RelayLabel is the name shown to users for the mail relay option (MAIL_RELAY_LABEL).
	RelayLabel string
}

// SMTPConfig is the server-wide SMTP server (SMTP_*). Emails go out From: "<sender> via
// FromName" <FromEmail> with Reply-To: the sender, so the domain of FromEmail must allow this
// server to send (SPF/DKIM), whoever the sender is.
type SMTPConfig struct {
	Host       string
	Port       int
	Username   string
	Password   string
	FromEmail  string
	FromName   string
	Encryption string // "" (by port: 465 ssl, 587 starttls), none, ssl or starttls
}

// Enabled reports whether the server-wide SMTP server is configured.
func (s *SMTPConfig) Enabled() bool { return strings.TrimSpace(s.Host) != "" }

// SharingConfig controls who can see whose free/busy.
type SharingConfig struct {
	// OrgVisible lets users with the same non-empty mail_accounts.tenant_name see each
	// other's free/busy (never event details) without an explicit share. Default false.
	OrgVisible bool
}

// AppConfig holds application-level header validation settings. X-App-Name and X-App-Version are
// required on every request but their values are free-form, so they are not configured here.
type AppConfig struct {
	APIKey    string // expected value of x-api-key header
	Signature string // expected value of x-signature header
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Host            string
	Port            int
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	IdleTimeout     time.Duration
	ShutdownTimeout time.Duration
	Prefork         bool
}

// DatabaseConfig holds PostgreSQL connection settings.
type DatabaseConfig struct {
	Host            string
	Port            int
	User            string
	Password        string
	DBName          string
	SSLMode         string
	Schema          string // DB_SCHEMA (default "caldev"): CalDev's own schema, first on search_path
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// RedisConfig holds Redis connection settings.
// Uses a URL so credentials can be added later: redis://user:pass@host:6379/0
type RedisConfig struct {
	URL string
}

// AuthConfig holds authentication settings.
type AuthConfig struct {
	JWTSecret string // AUTH_JWT_SECRET: signs and verifies (no default: required)
	// AUTH_JWT_SECRET_PREVIOUS: comma-separated older secrets, accepted for verification only
	// (rotation): logins, MCP access tokens, RSVP links and stored SMTP passwords.
	JWTSecretPrevious []string
	JWTIssuer         string // shared issuer with mail/other services
	RequireExp        bool   // reject tokens without an exp claim (AUTH_REQUIRE_EXP, default true)
	TokenExpiry       time.Duration
	OAuth2Enabled     bool
	BasicAuthEnabled  bool
	AdminAPIKey       string // API key for admin endpoints (user provisioning, etc.)
}

// WorkerConfig holds background job worker settings.
type WorkerConfig struct {
	Concurrency     int
	QueuePrefix     string
	RetryMax        int
	RetryDelay      time.Duration
	ShutdownTimeout time.Duration
}

// TLSConfig holds TLS/HTTPS settings.
type TLSConfig struct {
	Enabled  bool
	CertFile string
	KeyFile  string
}

// DSN returns the PostgreSQL connection string. Values are quoted so spaces, quotes or
// backslashes (e.g. in the password) cannot break the string or inject extra parameters.
func (d *DatabaseConfig) DSN() string {
	dsn := fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
		dsnQuote(d.Host), d.Port, dsnQuote(d.User), dsnQuote(d.Password), dsnQuote(d.DBName), dsnQuote(d.SSLMode),
	)
	// Every CalDev object lives in its own schema (DB_SCHEMA, default "caldev"); public stays on the
	// path only for extension functions (uuid_generate_v4) and the mail system's tables, which CalDev
	// always names explicitly (public.mail_accounts, public.account_settings).
	dsn += " search_path=" + dsnQuote(d.SchemaName()+",public")
	return dsn
}

// schemaNameRe is what DB_SCHEMA may be: a plain lower-case SQL identifier.
var schemaNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// SchemaName returns CalDev's schema, "caldev" unless DB_SCHEMA names a valid identifier.
func (d *DatabaseConfig) SchemaName() string {
	if schemaNameRe.MatchString(d.Schema) && d.Schema != "public" {
		return d.Schema
	}
	return "caldev"
}

// dsnQuote quotes a key/value connection-string value per lib/pq: single quotes, with
// backslash and single quote escaped by a backslash.
func dsnQuote(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// Addr returns the server listen address.
func (s *ServerConfig) Addr() string {
	return fmt.Sprintf("%s:%d", s.Host, s.Port)
}

// DefaultPublicURL is where Airsend Calendar is served. It is used for the links in emails
// (RSVP), feeds and the JMAP session unless CALDEV_PUBLIC_URL overrides it.
const DefaultPublicURL = "https://calender.airsend.in"

// PublicURL returns the public base URL of CalDev: CALDEV_PUBLIC_URL, or DefaultPublicURL.
// For local development set CALDEV_PUBLIC_URL=http://localhost:8443.
func (s *ServerConfig) PublicURL() string {
	if u := strings.TrimSpace(os.Getenv("CALDEV_PUBLIC_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return DefaultPublicURL
}

// Load reads configuration from environment variables with sensible defaults.
func Load() *Config {
	c := &Config{
		Mode: strings.ToLower(strings.TrimSpace(envStr("CALDEV_MODE", ModeAirsend))),
		Server: ServerConfig{
			Host:            envStr("SERVER_HOST", "0.0.0.0"),
			Port:            envInt("SERVER_PORT", 8443),
			ReadTimeout:     envDuration("SERVER_READ_TIMEOUT", 30*time.Second),
			WriteTimeout:    envDuration("SERVER_WRITE_TIMEOUT", 60*time.Second),
			IdleTimeout:     envDuration("SERVER_IDLE_TIMEOUT", 120*time.Second),
			ShutdownTimeout: envDuration("SERVER_SHUTDOWN_TIMEOUT", 15*time.Second),
			Prefork:         envBool("SERVER_PREFORK", false),
		},
		Database: DatabaseConfig{
			Host:            envStr("DB_HOST", "localhost"),
			Port:            envInt("DB_PORT", 5432),
			User:            envStr("DB_USER", "caldev"),
			Password:        envStr("DB_PASSWORD", "caldev"),
			DBName:          envStr("DB_NAME", "caldev"),
			SSLMode:         envStr("DB_SSLMODE", "disable"),
			Schema:          envStr("DB_SCHEMA", "caldev"),
			MaxOpenConns:    envInt("DB_MAX_OPEN_CONNS", 50),
			MaxIdleConns:    envInt("DB_MAX_IDLE_CONNS", 10),
			ConnMaxLifetime: envDuration("DB_CONN_MAX_LIFETIME", 30*time.Minute),
			ConnMaxIdleTime: envDuration("DB_CONN_MAX_IDLE_TIME", 5*time.Minute),
		},
		Redis: RedisConfig{
			URL: envStr("REDIS_URL", "redis://localhost:6379/0"),
		},
		Auth: AuthConfig{
			JWTSecret:         envStr("AUTH_JWT_SECRET", ""),
			JWTSecretPrevious: splitList(envStr("AUTH_JWT_SECRET_PREVIOUS", "")),
			JWTIssuer:         envStr("AUTH_JWT_ISSUER", ""),
			RequireExp:        envBool("AUTH_REQUIRE_EXP", true),
			TokenExpiry:       envDuration("AUTH_TOKEN_EXPIRY", 24*time.Hour),
			OAuth2Enabled:     envBool("AUTH_OAUTH2_ENABLED", false),
			BasicAuthEnabled:  envBool("AUTH_BASIC_ENABLED", true),
			AdminAPIKey:       envStr("ADMIN_API_KEY", ""),
		},
		App: AppConfig{
			APIKey:    envStr("APP_API_KEY", ""),
			Signature: envStr("APP_SIGNATURE", ""),
		},

		TLS: TLSConfig{
			Enabled:  envBool("TLS_ENABLED", false),
			CertFile: envStr("TLS_CERT_FILE", ""),
			KeyFile:  envStr("TLS_KEY_FILE", ""),
		},
		Sharing: SharingConfig{
			OrgVisible: envBool("AVAILABILITY_ORG_VISIBLE", false),
		},
		Airsend: AirsendConfig{
			InternalURL: envStr("AIRSEND_INTERNAL_URL", ""),
			Token:       envStr("AIRSEND_INTERNAL_TOKEN", ""),
			Secret:      envStr("AIRSEND_INTERNAL_SECRET", ""),
			Timeout:     envDuration("AIRSEND_INTERNAL_TIMEOUT", 10*time.Second),
		},
		Mail: MailConfig{
			SMTP: SMTPConfig{
				Host:       strings.TrimSpace(envStr("SMTP_HOST", "")),
				Port:       envInt("SMTP_PORT", 587),
				Username:   envStr("SMTP_USERNAME", ""),
				Password:   envStr("SMTP_PASSWORD", ""),
				FromEmail:  strings.TrimSpace(envStr("SMTP_FROM_EMAIL", "")),
				FromName:   strings.TrimSpace(envStr("SMTP_FROM_NAME", "Calendar")),
				Encryption: strings.ToLower(strings.TrimSpace(envStr("SMTP_ENCRYPTION", ""))),
			},
			RelayLabel: strings.TrimSpace(envStr("MAIL_RELAY_LABEL", "Mail relay")),
		},
		MCP: MCPConfig{
			Enabled:              envBool("MCP_ENABLED", true),
			AuthorizationServers: envList("MCP_AUTHORIZATION_SERVERS"),
			IntrospectURL:        envStr("AIRSEND_MCP_INTROSPECT_URL", ""),
			AccessTokenKeyLabel:  envStr("MCP_ACCESS_TOKEN_KEY_LABEL", DefaultAccessTokenKeyLabel),
		},
		Brand: BrandConfig{
			Name:      BrandText(envStr("BRAND_NAME", DefaultBrandName), DefaultBrandName),
			PoweredBy: BrandText(envOpt("BRAND_POWERED_BY", DefaultBrandPoweredBy), ""),
			URL:       strings.TrimSpace(envOpt("BRAND_URL", DefaultBrandURL)),
		},
		DefaultContact: DefaultContactConfig{
			Name:         strings.TrimSpace(envOpt("DEFAULT_CONTACT_NAME", DefaultContactName)),
			Email:        strings.TrimSpace(envOpt("DEFAULT_CONTACT_EMAIL", DefaultContactEmail)),
			Organization: strings.TrimSpace(envOpt("DEFAULT_CONTACT_ORG", DefaultContactOrg)),
			URL:          strings.TrimSpace(envOpt("DEFAULT_CONTACT_URL", DefaultContactURL)),
			Phone:        strings.TrimSpace(envOpt("DEFAULT_CONTACT_PHONE", DefaultContactPhone)),
			Title:        strings.TrimSpace(envOpt("DEFAULT_CONTACT_TITLE", DefaultContactTitle)),
			Note:         strings.TrimSpace(envOpt("DEFAULT_CONTACT_NOTE", DefaultContactNote)),
		},
		Worker: WorkerConfig{
			Concurrency:     envInt("WORKER_CONCURRENCY", 4),
			QueuePrefix:     envStr("WORKER_QUEUE_PREFIX", "caldev:jobs"),
			RetryMax:        envInt("WORKER_RETRY_MAX", 3),
			RetryDelay:      envDuration("WORKER_RETRY_DELAY", 5*time.Second),
			ShutdownTimeout: envDuration("WORKER_SHUTDOWN_TIMEOUT", 10*time.Second),
		},
	}
	if c.Worker.Concurrency <= 0 {
		log.Printf("config: WARNING WORKER_CONCURRENCY=%d is not positive, using 1", c.Worker.Concurrency)
		c.Worker.Concurrency = 1
	}
	if c.Standalone() {
		// Standalone never talks to Airsend: no mail route, no MCP key checks.
		c.Airsend = AirsendConfig{}
		c.MCP.IntrospectURL = ""
		// CalDev is its own OAuth server for MCP clients (internal/oauthserver)
		if _, set := os.LookupEnv("MCP_AUTHORIZATION_SERVERS"); !set {
			c.MCP.AuthorizationServers = []string{c.Server.PublicURL()}
		}
	} else if _, set := os.LookupEnv("MCP_AUTHORIZATION_SERVERS"); !set && (c.Mode == ModeAirsend || c.Mode == "") {
		c.MCP.AuthorizationServers = []string{DefaultMCPAuthorizationServer}
	}
	return c
}

// weakSecrets are well-known placeholder values that must never sign production tokens.
var weakSecrets = map[string]bool{
	"":                        true,
	"change-me-in-production": true,
	"changeme":                true,
	"secret":                  true,
	"test":                    true,
	"default_jwt_secret":      true,
	"jwt_secret":              true,
	"your_jwt_secret":         true,
	"your-shared-secret":      true,
	"change_me_to_the_shared_airsend_jwt_secret": true,
}

// MinJWTSecretBytes is the shortest AUTH_JWT_SECRET accepted (HS256 key size).
const MinJWTSecretBytes = 32

// weakJWTSecret says why a secret must not sign tokens ("" = fine). Never includes the value.
func weakJWTSecret(secret string) string {
	l := strings.ToLower(strings.TrimSpace(secret))
	if weakSecrets[l] {
		return "a well-known placeholder"
	}
	for _, p := range []string{"change-me", "change_me", "changeme", "replace-me", "replace_me"} {
		if strings.Contains(l, p) {
			return "a well-known placeholder"
		}
	}
	if len(secret) < MinJWTSecretBytes {
		return "shorter than 32 bytes"
	}
	return ""
}

// PreviousJWTSecrets returns AUTH_JWT_SECRET_PREVIOUS trimmed, without empties, repeats or the
// primary itself.
func (a *AuthConfig) PreviousJWTSecrets() []string {
	seen := map[string]bool{a.JWTSecret: true}
	var out []string
	for _, s := range a.JWTSecretPrevious {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// JWTSecrets is the verification order: AUTH_JWT_SECRET, then each previous secret.
func (a *AuthConfig) JWTSecrets() []string {
	return append([]string{a.JWTSecret}, a.PreviousJWTSecrets()...)
}

// defaultAdminKey is the value shipped in docker-compose.yml.
const defaultAdminKey = "caldev-admin-secret-key-change-me"

// Validate checks security-critical settings. Fatal problems should stop startup; warnings
// should be logged. Set ALLOW_INSECURE_DEFAULTS=true to downgrade fatal problems to warnings
// (local development only).
func (c *Config) Validate() (fatal, warnings []string) {
	allowInsecure := envBool("ALLOW_INSECURE_DEFAULTS", false)
	add := func(msg string) {
		if allowInsecure {
			warnings = append(warnings, msg+" (allowed by ALLOW_INSECURE_DEFAULTS)")
		} else {
			fatal = append(fatal, msg+" (set ALLOW_INSECURE_DEFAULTS=true to bypass in local development)")
		}
	}

	if strings.TrimSpace(c.Auth.JWTSecret) == "" {
		// No fallback secret any more, so there is nothing to sign with: not bypassable.
		fatal = append(fatal, "AUTH_JWT_SECRET is not set (use a long random value, e.g. openssl rand -hex 32)")
	} else if why := weakJWTSecret(c.Auth.JWTSecret); why != "" {
		add("AUTH_JWT_SECRET is " + why + ": anyone could forge login tokens")
	}
	weakPrev := 0
	for _, s := range c.Auth.PreviousJWTSecrets() {
		if weakJWTSecret(s) != "" {
			weakPrev++
		}
	}
	if weakPrev > 0 {
		warnings = append(warnings, fmt.Sprintf("%d AUTH_JWT_SECRET_PREVIOUS entr(y/ies) are short or placeholders: remove them once what they signed has expired", weakPrev))
	}
	if c.Auth.JWTIssuer == "" {
		warnings = append(warnings, "AUTH_JWT_ISSUER is not set: tokens from any issuer with the same secret are accepted")
	}
	if !c.Auth.RequireExp {
		warnings = append(warnings, "AUTH_REQUIRE_EXP=false: tokens without an expiry are accepted forever")
	}
	if u := strings.ToLower(os.Getenv("CALDEV_PUBLIC_URL")); u != "" && (strings.Contains(u, "://localhost") || strings.Contains(u, "://127.0.0.1") || strings.Contains(u, "://[::1]")) {
		warnings = append(warnings, "CALDEV_PUBLIC_URL points at localhost: links in emails and feeds will not work for other people")
	}
	switch c.Mode {
	case ModeAirsend, "":
	case ModeStandalone:
		for _, k := range []string{"AIRSEND_INTERNAL_URL", "AIRSEND_MCP_INTROSPECT_URL"} {
			if os.Getenv(k) != "" {
				warnings = append(warnings, k+" is ignored: CALDEV_MODE=standalone does not use Airsend")
			}
		}
	default:
		// another driver (internal/driver/<name>): cmd/server refuses a name no driver has
		if !validModeName(c.Mode) {
			fatal = append(fatal, "CALDEV_MODE="+c.Mode+" is not valid: use airsend, standalone or the name of another driver")
		}
	}
	if c.Airsend.InternalURL != "" && (c.Airsend.Token == "" || c.Airsend.Secret == "") {
		fatal = append(fatal, "AIRSEND_INTERNAL_URL is set but AIRSEND_INTERNAL_TOKEN or AIRSEND_INTERNAL_SECRET is empty")
	}
	if c.Airsend.InternalURL != "" && !strings.HasPrefix(strings.ToLower(c.Airsend.InternalURL), "https://") &&
		!strings.Contains(c.Airsend.InternalURL, "://localhost") && !strings.Contains(c.Airsend.InternalURL, "://airsend-api") {
		warnings = append(warnings, "AIRSEND_INTERNAL_URL is not https: calendar emails would cross the network unencrypted")
	}
	fatal, warnings = c.Mail.SMTP.validate(fatal, warnings)
	if c.Auth.AdminAPIKey == defaultAdminKey {
		warnings = append(warnings, "ADMIN_API_KEY is the default shipped in docker-compose.yml: anyone who has seen the repository knows it")
	}
	return fatal, warnings
}

func envStr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envOpt is like envStr, but a variable set to an empty value stays empty: that turns the
// default off.
func envOpt(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

// BrandText trims a brand text and drops what would break an .ics PRODID or a header (line
// breaks, "//"). Empty gives fallback.
func BrandText(s, fallback string) string {
	s = strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "", "//", "/").Replace(s))
	if s == "" {
		return fallback
	}
	return s
}

// splitList splits a comma-separated value into trimmed, non-empty entries.
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// envList reads a comma-separated list, dropping blank entries and trailing slashes.
func envList(key string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(key), ",") {
		if v = strings.TrimRight(strings.TrimSpace(v), "/"); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		warnInvalid(key, v, fallback)
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
		warnInvalid(key, v, fallback)
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		warnInvalid(key, v, fallback)
	}
	return fallback
}

// warnInvalid logs an unparseable environment value instead of silently using the default.
func warnInvalid(key, value string, fallback any) {
	log.Printf("config: WARNING invalid value %q for %s, using default %v (durations need a unit, e.g. 30s)", value, key, fallback)
}

// validate checks the server-wide SMTP settings; nothing to check while SMTP_HOST is empty.
func (s *SMTPConfig) validate(fatal, warnings []string) ([]string, []string) {
	if !s.Enabled() {
		return fatal, warnings
	}
	if s.FromEmail == "" || !strings.Contains(s.FromEmail, "@") {
		fatal = append(fatal, "SMTP_HOST is set but SMTP_FROM_EMAIL is not an email address")
	}
	if s.Port < 1 || s.Port > 65535 {
		fatal = append(fatal, "SMTP_PORT must be between 1 and 65535")
	}
	switch s.Encryption {
	case "", "none", "ssl", "starttls":
	default:
		fatal = append(fatal, "SMTP_ENCRYPTION must be empty (chosen by port), none, ssl or starttls")
	}
	if (s.Username == "") != (s.Password == "") {
		warnings = append(warnings, "only one of SMTP_USERNAME and SMTP_PASSWORD is set: the server-wide SMTP server is used without signing in")
	}
	host := strings.ToLower(s.Host)
	if s.Encryption == "none" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		warnings = append(warnings, "SMTP_ENCRYPTION=none: emails and the SMTP password cross the network unencrypted")
	}
	return fatal, warnings
}

// validModeName: a driver name is lower-case letters, digits, "-" and "_".
func validModeName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
