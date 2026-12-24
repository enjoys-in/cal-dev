package main

import (
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/config"
)

func TestSignVerifiesWithTheServer(t *testing.T) {
	const secret = "unit-test-secret-not-a-real-one-0123456789"
	tok, err := sign(secret, "test-issuer", " Alice@Example.com ", time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService(nil, &config.AuthConfig{JWTSecret: secret, JWTIssuer: "test-issuer", RequireExp: true})
	claims, err := svc.ValidateToken(tok)
	if err != nil {
		t.Fatalf("server rejected the token: %v", err)
	}
	if claims.Email != "alice@example.com" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestSignRefusesBadInput(t *testing.T) {
	now := time.Now()
	for name, f := range map[string]func() error{
		"no secret":  func() error { _, err := sign("", "", "a@example.com", time.Hour, now); return err },
		"bad email":  func() error { _, err := sign("s", "", "Alice <a@example.com>", time.Hour, now); return err },
		"no email":   func() error { _, err := sign("s", "", "", time.Hour, now); return err },
		"ttl zero":   func() error { _, err := sign("s", "", "a@example.com", 0, now); return err },
		"ttl 31days": func() error { _, err := sign("s", "", "a@example.com", 744*time.Hour, now); return err },
	} {
		if f() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
