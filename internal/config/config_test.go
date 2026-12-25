package config

import (
	"os"
	"strings"
	"testing"
)

func cfg(secret string) *Config {
	return &Config{Auth: AuthConfig{JWTSecret: secret, JWTIssuer: "ENJOYS", RequireExp: true}}
}

func TestValidateRejectsPlaceholderSecrets(t *testing.T) {
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "")
	for _, s := range []string{"", "change-me-in-production", "CHANGE-ME-IN-PRODUCTION", "test", "secret", " changeme "} {
		if fatal, _ := cfg(s).Validate(); len(fatal) == 0 {
			t.Errorf("secret %q should be fatal", s)
		}
	}
}

func TestValidateAcceptsRealSecret(t *testing.T) {
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "")
	if fatal, _ := cfg("unit-test-secret-not-a-real-one-0123456789").Validate(); len(fatal) != 0 {
		t.Fatalf("a real secret must pass: %v", fatal)
	}
}

func TestAllowInsecureDowngradesToWarning(t *testing.T) {
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "true")
	fatal, warnings := cfg("change-me-in-production").Validate()
	if len(fatal) != 0 || len(warnings) == 0 {
		t.Fatalf("want warning only, got fatal=%v warnings=%v", fatal, warnings)
	}
}

func TestWarnsAboutShippedAdminKey(t *testing.T) {
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "")
	c := cfg("unit-test-secret-not-a-real-one-0123456789")
	c.Auth.AdminAPIKey = defaultAdminKey
	if _, warnings := c.Validate(); len(warnings) == 0 {
		t.Fatal("default admin key should produce a warning")
	}
}

func TestDSNQuotesValues(t *testing.T) {
	if got, want := dsnQuote(`p w'd\x`), `'p w\'d\\x'`; got != want {
		t.Fatalf("dsnQuote = %s, want %s", got, want)
	}
	d := DatabaseConfig{Host: "h", Port: 5432, User: "u", Password: "a b sslmode=disable", DBName: "db", SSLMode: "require", Schema: "caldev"}
	// CalDev's schema comes first on search_path; public stays for extensions and the mail system.
	want := `host='h' port=5432 user='u' password='a b sslmode=disable' dbname='db' sslmode='require' search_path='caldev,public'`
	if got := d.DSN(); got != want {
		t.Fatalf("DSN = %s", got)
	}
}

func TestSchemaName(t *testing.T) {
	cases := map[string]string{
		"":               "caldev", // default
		"caldev":         "caldev",
		"calendar_2":     "calendar_2",
		"public":         "caldev", // never CalDev's own schema
		"Caldev":         "caldev", // not a plain lower-case identifier
		"x; drop table":  "caldev",
		`caldev",public`: "caldev",
	}
	for in, want := range cases {
		if got := (&DatabaseConfig{Schema: in}).SchemaName(); got != want {
			t.Errorf("SchemaName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublicURLDefaultAndOverride(t *testing.T) {
	s := &ServerConfig{Port: 8443}
	t.Setenv("CALDEV_PUBLIC_URL", "")
	if got := s.PublicURL(); got != "https://calender.airsend.in" {
		t.Errorf("default = %q", got)
	}
	t.Setenv("CALDEV_PUBLIC_URL", "https://cal.example.com/")
	if got := s.PublicURL(); got != "https://cal.example.com" {
		t.Errorf("override = %q (trailing slash must go)", got)
	}
	t.Setenv("CALDEV_PUBLIC_URL", "  ")
	if got := s.PublicURL(); got != "https://calender.airsend.in" {
		t.Errorf("blank = %q", got)
	}
}

func TestValidateServerSMTP(t *testing.T) {
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "")
	base := func() *Config {
		c := cfg("unit-test-secret-not-a-real-one-0123456789")
		c.Mail.SMTP = SMTPConfig{Host: "smtp.example.com", Port: 587, Username: "u", Password: "p", FromEmail: "calendar@example.com"}
		return c
	}
	if fatal, warnings := base().Validate(); len(fatal) != 0 || len(warnings) != 0 {
		t.Fatalf("a complete SMTP config must pass: fatal=%v warnings=%v", fatal, warnings)
	}

	off := base()
	off.Mail.SMTP = SMTPConfig{FromEmail: "not checked"}
	if fatal, _ := off.Validate(); len(fatal) != 0 {
		t.Fatalf("no SMTP_HOST means off, nothing to check: %v", fatal)
	}

	for name, mutate := range map[string]func(*SMTPConfig){
		"no from":        func(s *SMTPConfig) { s.FromEmail = "" },
		"bad from":       func(s *SMTPConfig) { s.FromEmail = "calendar" },
		"bad port":       func(s *SMTPConfig) { s.Port = 70000 },
		"bad encryption": func(s *SMTPConfig) { s.Encryption = "tls" },
	} {
		c := base()
		mutate(&c.Mail.SMTP)
		if fatal, _ := c.Validate(); len(fatal) == 0 {
			t.Errorf("%s: want a fatal problem", name)
		}
	}

	for name, mutate := range map[string]func(*SMTPConfig){
		"password without user": func(s *SMTPConfig) { s.Username = "" },
		"plain text remote":     func(s *SMTPConfig) { s.Encryption = "none" },
	} {
		c := base()
		mutate(&c.Mail.SMTP)
		if fatal, warnings := c.Validate(); len(fatal) != 0 || len(warnings) == 0 {
			t.Errorf("%s: want a warning only, got fatal=%v warnings=%v", name, fatal, warnings)
		}
	}
}

func TestBrandAndMCPDefaults(t *testing.T) {
	for _, k := range []string{"BRAND_NAME", "BRAND_POWERED_BY", "BRAND_URL", "MCP_ACCESS_TOKEN_KEY_LABEL"} {
		t.Setenv(k, "x")
		os.Unsetenv(k) // t.Setenv restores it afterwards
	}
	c := Load()
	if c.Brand != (BrandConfig{Name: "Airsend", PoweredBy: "Enjoys", URL: "https://airsend.in"}) {
		t.Fatalf("brand = %+v", c.Brand)
	}
	if c.MCP.AccessTokenKeyLabel != "airsend:mcp:access-token:v1" {
		t.Fatalf("mcp label = %q", c.MCP.AccessTokenKeyLabel)
	}
}

func TestBrandAndMCPOverrides(t *testing.T) {
	t.Setenv("BRAND_NAME", " Acme ")
	t.Setenv("BRAND_POWERED_BY", "Acme Inc.")
	t.Setenv("BRAND_URL", "https://acme.example")
	t.Setenv("MCP_ACCESS_TOKEN_KEY_LABEL", "acme:mcp:v1")
	c := Load()
	if c.Brand != (BrandConfig{Name: "Acme", PoweredBy: "Acme Inc.", URL: "https://acme.example"}) {
		t.Fatalf("brand = %+v", c.Brand)
	}
	if c.MCP.AccessTokenKeyLabel != "acme:mcp:v1" {
		t.Fatalf("mcp label = %q", c.MCP.AccessTokenKeyLabel)
	}

	// Set but empty: "Powered by" and the website are turned off; the name keeps its default.
	for _, k := range []string{"BRAND_NAME", "BRAND_POWERED_BY", "BRAND_URL"} {
		t.Setenv(k, "")
	}
	c = Load()
	if c.Brand != (BrandConfig{Name: "Airsend"}) {
		t.Fatalf("brand = %+v", c.Brand)
	}
}

func TestBrandText(t *testing.T) {
	for in, want := range map[string]string{
		"":                 "fallback",
		"  Acme Calendar ": "Acme Calendar",
		"Evil\r\nX-Header": "EvilX-Header",
		"A//B":             "A/B",
	} {
		if got := BrandText(in, "fallback"); got != want {
			t.Errorf("BrandText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMode(t *testing.T) {
	t.Setenv("CALDEV_MODE", "x")
	os.Unsetenv("CALDEV_MODE")
	if c := Load(); c.Mode != ModeAirsend || c.Standalone() {
		t.Fatalf("default mode = %q", c.Mode)
	}
	t.Setenv("CALDEV_MODE", " Standalone ")
	if c := Load(); c.Mode != ModeStandalone || !c.Standalone() {
		t.Fatalf("mode = %q", c.Mode)
	}

	t.Setenv("ALLOW_INSECURE_DEFAULTS", "")
	t.Setenv("AIRSEND_INTERNAL_URL", "https://api.example/api/v1/internal/calendar/mail")
	t.Setenv("AIRSEND_INTERNAL_TOKEN", "t")
	t.Setenv("AIRSEND_INTERNAL_SECRET", "s")
	c := Load()
	c.Auth = AuthConfig{JWTSecret: "unit-test-secret-not-a-real-one-0123456789", JWTIssuer: "x", RequireExp: true}
	if c.Airsend.InternalURL != "" {
		t.Fatalf("standalone must not use AIRSEND_INTERNAL_URL: %q", c.Airsend.InternalURL)
	}
	fatal, warnings := c.Validate()
	ignored := false
	for _, w := range warnings {
		ignored = ignored || strings.Contains(w, "AIRSEND_INTERNAL_URL is ignored")
	}
	if len(fatal) != 0 || !ignored {
		t.Fatalf("fatal=%v warnings=%v", fatal, warnings)
	}

	// another driver's name passes here (cmd/server refuses one no driver has); a malformed one not
	c.Mode = "acme-mail"
	if fatal, _ := c.Validate(); len(fatal) != 0 {
		t.Fatalf("a driver name must be accepted: %v", fatal)
	}
	c.Mode = "acme mail!"
	if fatal, _ := c.Validate(); len(fatal) == 0 {
		t.Fatal("a malformed mode must be fatal")
	}
}

func TestMCPAuthorizationServersDefault(t *testing.T) {
	t.Setenv("CALDEV_MODE", "")
	t.Setenv("MCP_AUTHORIZATION_SERVERS", "x")
	os.Unsetenv("MCP_AUTHORIZATION_SERVERS")
	if got := Load().MCP.AuthorizationServers; len(got) != 1 || got[0] != DefaultMCPAuthorizationServer {
		t.Fatalf("airsend default = %v", got)
	}
	// standalone: CalDev is its own authorization server
	t.Setenv("CALDEV_MODE", ModeStandalone)
	t.Setenv("CALDEV_PUBLIC_URL", "https://cal.example.org/")
	if got := Load().MCP.AuthorizationServers; len(got) != 1 || got[0] != "https://cal.example.org" {
		t.Fatalf("standalone default = %v, want its own URL", got)
	}
	t.Setenv("MCP_AUTHORIZATION_SERVERS", "")
	if got := Load().MCP.AuthorizationServers; len(got) != 0 {
		t.Fatalf("standalone, empty setting: %v", got)
	}
	os.Unsetenv("MCP_AUTHORIZATION_SERVERS")
	t.Setenv("CALDEV_MODE", ModeAirsend)
	t.Setenv("MCP_AUTHORIZATION_SERVERS", "")
	if got := Load().MCP.AuthorizationServers; len(got) != 0 {
		t.Fatalf("an empty setting must advertise none: %v", got)
	}
	t.Setenv("MCP_AUTHORIZATION_SERVERS", "https://auth.example/, https://b.example")
	if got := Load().MCP.AuthorizationServers; len(got) != 2 || got[0] != "https://auth.example" {
		t.Fatalf("custom = %v", got)
	}
}

func TestDefaultContact(t *testing.T) {
	keys := []string{"DEFAULT_CONTACT_NAME", "DEFAULT_CONTACT_EMAIL", "DEFAULT_CONTACT_ORG", "DEFAULT_CONTACT_URL",
		"DEFAULT_CONTACT_PHONE", "DEFAULT_CONTACT_TITLE", "DEFAULT_CONTACT_NOTE"}
	for _, k := range keys {
		t.Setenv(k, "x")
		os.Unsetenv(k)
	}
	want := DefaultContactConfig{Name: "Mulayam Singh", Email: "mullayam06@outlook.com", Organization: "Enjoys", URL: "https://enjoys.in",
		Phone: "+91 93063 73743", Title: "Software Engineer", Note: "enjoys.in"}
	if c := Load(); c.DefaultContact != want {
		t.Fatalf("default contact = %+v", c.DefaultContact)
	}
	t.Setenv("DEFAULT_CONTACT_NAME", " Support ")
	t.Setenv("DEFAULT_CONTACT_EMAIL", "help@acme.example")
	if c := Load(); c.DefaultContact.Name != "Support" || c.DefaultContact.Email != "help@acme.example" || c.DefaultContact.URL != "https://enjoys.in" {
		t.Fatalf("override = %+v", c.DefaultContact)
	}
	for _, k := range keys { // set but empty: no starter contact
		t.Setenv(k, "")
	}
	if c := Load(); c.DefaultContact != (DefaultContactConfig{}) {
		t.Fatalf("off = %+v", c.DefaultContact)
	}
}

func TestValidateJWTSecretStrength(t *testing.T) {
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "")
	for _, s := range []string{
		"short-but-random-1234", "change_me_to_the_shared_airsend_jwt_secret", "default_jwt_secret",
		"please-change-me-before-deploying-this-thing",
	} {
		fatal, _ := cfg(s).Validate()
		if len(fatal) == 0 {
			t.Errorf("secret %q should be fatal", s)
			continue
		}
		joined := strings.Join(fatal, "; ")
		if !strings.Contains(joined, "AUTH_JWT_SECRET") || strings.Contains(joined, s) {
			t.Errorf("message must name the variable, not the value: %s", joined)
		}
	}
	// Empty is fatal even with ALLOW_INSECURE_DEFAULTS: there is no fallback secret any more.
	t.Setenv("ALLOW_INSECURE_DEFAULTS", "true")
	if fatal, _ := cfg("").Validate(); len(fatal) == 0 {
		t.Fatal("empty AUTH_JWT_SECRET must stay fatal")
	}
}

func TestNoHardcodedJWTSecret(t *testing.T) {
	t.Setenv("AUTH_JWT_SECRET", "")
	t.Setenv("AUTH_JWT_SECRET_PREVIOUS", " old-one ,, old-two ")
	c := Load()
	if c.Auth.JWTSecret != "" {
		t.Fatal("AUTH_JWT_SECRET must not have a built-in default")
	}
	c.Auth.JWTSecret = "unit-test-secret-not-a-real-one-0123456789"
	c.Auth.JWTSecretPrevious = append(c.Auth.JWTSecretPrevious, c.Auth.JWTSecret, "old-one")
	if got := strings.Join(c.Auth.JWTSecrets(), "|"); got != c.Auth.JWTSecret+"|old-one|old-two" {
		t.Fatalf("JWTSecrets = %q", got)
	}
}
