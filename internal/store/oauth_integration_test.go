package store

import (
	"context"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/models"
)

func TestOAuthStore(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	mustExec(t, s.db, `INSERT INTO mail_accounts (id, email, name, status) VALUES (41, 'ann@oauth.test', 'Ann', 'ACTIVE')`)

	// clients: public and confidential
	pub := &models.OAuthClient{ClientID: "pub", ClientName: "Claude", RedirectURIs: []string{"https://claude.ai/cb"}, AuthMethod: "none"}
	if err := s.CreateOAuthClient(ctx, pub, ""); err != nil || pub.CreatedAt.IsZero() {
		t.Fatal(err)
	}
	if err := s.CreateOAuthClient(ctx, &models.OAuthClient{ClientID: "conf", RedirectURIs: []string{"https://a/cb", "https://b/cb"}, AuthMethod: "client_secret_basic"}, HashAPIKey("s3cret")); err != nil {
		t.Fatal(err)
	}
	c, secret, err := s.GetOAuthClient(ctx, "conf")
	if err != nil || c == nil || secret != HashAPIKey("s3cret") || len(c.RedirectURIs) != 2 {
		t.Fatalf("get conf: %+v %q %v", c, secret, err)
	}
	if c, secret, _ := s.GetOAuthClient(ctx, "pub"); c == nil || secret != "" || c.ClientName != "Claude" {
		t.Fatalf("get pub: %+v %q", c, secret)
	}
	if c, _, err := s.GetOAuthClient(ctx, "nope"); c != nil || err != nil {
		t.Fatalf("unknown client: %+v %v", c, err)
	}

	// codes: single use; reuse is reported with the family
	code := &models.OAuthCode{ClientID: "pub", UserID: 41, RedirectURI: "https://claude.ai/cb", CodeChallenge: "ch",
		Scope: "calendar", Resource: "https://cal/mcp", ExpiresAt: time.Now().Add(time.Minute)}
	if err := s.CreateOAuthCode(ctx, HashAPIKey("code1"), code); err != nil || code.FamilyID == "" {
		t.Fatal(err)
	}
	got, reused, err := s.ConsumeOAuthCode(ctx, HashAPIKey("code1"))
	if err != nil || got == nil || reused || got.UserID != 41 || got.CodeChallenge != "ch" || got.FamilyID != code.FamilyID {
		t.Fatalf("consume: %+v %v %v", got, reused, err)
	}
	if got, reused, _ := s.ConsumeOAuthCode(ctx, HashAPIKey("code1")); got == nil || !reused || got.FamilyID != code.FamilyID {
		t.Fatalf("reuse: %+v %v", got, reused)
	}
	expired := *code
	expired.FamilyID, expired.ExpiresAt = "", time.Now().Add(-time.Minute)
	s.CreateOAuthCode(ctx, HashAPIKey("old"), &expired)
	if got, _, _ := s.ConsumeOAuthCode(ctx, HashAPIKey("old")); got != nil {
		t.Fatal("an expired code must not be consumed")
	}

	// refresh tokens: rotation, reuse, client scoping, family revocation
	rt := &models.OAuthRefreshToken{FamilyID: code.FamilyID, ClientID: "pub", UserID: 41, Scope: "calendar",
		Resource: "https://cal/mcp", ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.CreateOAuthRefreshToken(ctx, HashAPIKey("r1"), rt); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := s.GetOAuthClient(ctx, "pub"); c.LastUsedAt == nil {
		t.Fatal("issuing a token marks the client used")
	}
	if tok, _, _ := s.UseOAuthRefreshToken(ctx, HashAPIKey("r1"), "conf"); tok != nil {
		t.Fatal("another client must not use the token")
	}
	tok, reused, err := s.UseOAuthRefreshToken(ctx, HashAPIKey("r1"), "pub")
	if err != nil || tok == nil || reused || tok.UserID != 41 {
		t.Fatalf("use: %+v %v %v", tok, reused, err)
	}
	s.CreateOAuthRefreshToken(ctx, HashAPIKey("r2"), rt)
	if tok, reused, _ := s.UseOAuthRefreshToken(ctx, HashAPIKey("r1"), "pub"); tok == nil || !reused {
		t.Fatalf("reuse: %+v %v", tok, reused)
	}
	apps, err := s.ListOAuthApps(ctx, 41)
	if err != nil || len(apps) != 1 || apps[0].ClientID != "pub" || apps[0].ClientName != "Claude" {
		t.Fatalf("apps: %+v %v", apps, err)
	}
	if err := s.RevokeOAuthFamily(ctx, code.FamilyID); err != nil {
		t.Fatal(err)
	}
	if tok, _, _ := s.UseOAuthRefreshToken(ctx, HashAPIKey("r2"), "pub"); tok != nil {
		t.Fatal("revoked family")
	}
	if apps, _ := s.ListOAuthApps(ctx, 41); len(apps) != 0 {
		t.Fatalf("apps after revoke: %+v", apps)
	}
	if err := s.RevokeOAuthFamily(ctx, "not-a-uuid"); err != nil {
		t.Fatalf("a malformed family id is ignored: %v", err)
	}

	// RFC 7009 revoke and disconnecting an app
	rt.FamilyID = "6f1c1d6e-0000-4000-8000-000000000001"
	s.CreateOAuthRefreshToken(ctx, HashAPIKey("r3"), rt)
	s.RevokeOAuthRefreshToken(ctx, HashAPIKey("r3"), "conf") // other client: ignored
	if apps, _ := s.ListOAuthApps(ctx, 41); len(apps) != 1 {
		t.Fatal("another client's revoke must be ignored")
	}
	if ok, err := s.RevokeOAuthApp(ctx, 41, "pub"); err != nil || !ok {
		t.Fatalf("disconnect: %v %v", ok, err)
	}
	if ok, _ := s.RevokeOAuthApp(ctx, 41, "pub"); ok {
		t.Fatal("nothing left to disconnect")
	}

	// purge: expired code and revoked tokens (a day later), unused old client
	mustExec(t, s.db, `UPDATE oauth_refresh_tokens SET revoked_at = NOW() - INTERVAL '2 days'`)
	mustExec(t, s.db, `UPDATE oauth_codes SET expires_at = NOW() - INTERVAL '2 days'`)
	mustExec(t, s.db, `UPDATE oauth_clients SET created_at = NOW() - INTERVAL '100 days', last_used_at = NULL WHERE client_id = 'conf'`)
	n, err := s.PurgeOAuth(ctx)
	if err != nil || n == 0 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if c, _, _ := s.GetOAuthClient(ctx, "conf"); c != nil {
		t.Fatal("unused client must be purged")
	}
	if c, _, _ := s.GetOAuthClient(ctx, "pub"); c == nil {
		t.Fatal("a recently used client stays")
	}
	var left int
	s.db.QueryRow(`SELECT (SELECT count(*) FROM oauth_codes) + (SELECT count(*) FROM oauth_refresh_tokens)`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d codes/tokens left after purge", left)
	}
}
