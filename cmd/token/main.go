// Command token signs a login JWT for one email with the server's AUTH_JWT_SECRET and
// AUTH_JWT_ISSUER, for setups where no other service issues tokens (and for local testing).
// The token is printed on stdout.
//
//	AUTH_JWT_SECRET=... AUTH_JWT_ISSUER=... go run ./cmd/token -email alice@example.com
//
// In the Docker image: docker compose exec caldev /app/caldev-token -email alice@example.com
//
// Anyone holding AUTH_JWT_SECRET can sign in as any account, so run this only where that secret
// already lives.
package main

import (
	"flag"
	"fmt"
	"net/mail"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func main() {
	email := flag.String("email", "", "the account's email (required)")
	ttl := flag.Duration("ttl", 24*time.Hour, "how long the token is valid (at most 720h)")
	flag.Parse()

	tok, err := sign(os.Getenv("AUTH_JWT_SECRET"), os.Getenv("AUTH_JWT_ISSUER"), *email, *ttl, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "token:", err)
		os.Exit(2)
	}
	fmt.Println(tok)
}

func sign(secret, issuer, email string, ttl time.Duration, now time.Time) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", fmt.Errorf("AUTH_JWT_SECRET is not set")
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return "", fmt.Errorf("-email must be a plain address such as alice@example.com")
	}
	if ttl <= 0 || ttl > 720*time.Hour {
		return "", fmt.Errorf("-ttl must be between 1s and 720h")
	}
	claims := jwt.MapClaims{
		"sub":   email,
		"email": email,
		"iat":   now.Unix(),
		"exp":   now.Add(ttl).Unix(),
	}
	if issuer != "" {
		claims["iss"] = issuer
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}
