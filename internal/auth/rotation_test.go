package auth

import (
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

const (
	rotPrimary  = "rotation-primary-secret-0123456789abcdef"
	rotPrevious = "rotation-previous-secret-0123456789abcdef"
	rotUnknown  = "rotation-unknown-secret-0123456789abcdef"
)

func signWith(t *testing.T, secret string, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestValidateTokenRotation(t *testing.T) {
	s := &Service{config: &config.AuthConfig{
		JWTSecret: rotPrimary, JWTSecretPrevious: []string{" ", rotPrevious, rotPrimary},
		JWTIssuer: "ENJOYS", RequireExp: true,
	}}
	good := func() jwt.MapClaims {
		return jwt.MapClaims{"email": "a@x.com", "iss": "ENJOYS", "exp": time.Now().Add(time.Hour).Unix()}
	}
	for name, secret := range map[string]string{"primary": rotPrimary, "previous": rotPrevious} {
		if c, err := s.ValidateToken(signWith(t, secret, good())); err != nil || c.Email != "a@x.com" {
			t.Fatalf("%s-signed login rejected: %v", name, err)
		}
	}
	if _, err := s.ValidateToken(signWith(t, rotUnknown, good())); err == nil {
		t.Fatal("unknown secret accepted")
	}
	expired := good()
	expired["exp"] = time.Now().Add(-time.Hour).Unix()
	if _, err := s.ValidateToken(signWith(t, rotPrevious, expired)); err == nil {
		t.Fatal("expired token accepted under the previous secret")
	}
	wrongIss := good()
	wrongIss["iss"] = "SOMEONE-ELSE"
	if _, err := s.ValidateToken(signWith(t, rotPrevious, wrongIss)); err == nil {
		t.Fatal("wrong issuer accepted under the previous secret")
	}
	noPrev := &Service{config: &config.AuthConfig{JWTSecret: rotPrimary, JWTIssuer: "ENJOYS", RequireExp: true}}
	if _, err := noPrev.ValidateToken(signWith(t, rotPrevious, good())); err == nil {
		t.Fatal("previous secret accepted without AUTH_JWT_SECRET_PREVIOUS")
	}

	// Signing always uses the primary.
	s.config.TokenExpiry = time.Hour
	tok, err := s.GenerateToken(1, 1, "a@x.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noPrev.ValidateToken(tok); err != nil {
		t.Fatalf("GenerateToken must sign with AUTH_JWT_SECRET: %v", err)
	}
}
