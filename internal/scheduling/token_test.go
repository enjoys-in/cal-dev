package scheduling

import (
	"testing"
	"time"
)

func TestRSVPTokenRoundTrip(t *testing.T) {
	secret := "test-hmac-secret-xyz"
	token := GenerateRSVPToken(10, "event-uid-99", "attendee@example.com", secret, 1*time.Hour)

	payload, err := ParseRSVPToken(token, secret)
	if err != nil {
		t.Fatalf("ParseRSVPToken failed: %v", err)
	}

	if payload.TenantID != 10 {
		t.Errorf("Expected TenantID 10, got %d", payload.TenantID)
	}
	if payload.EventUID != "event-uid-99" {
		t.Errorf("Expected EventUID 'event-uid-99', got %s", payload.EventUID)
	}
	if payload.AttendeeEmail != "attendee@example.com" {
		t.Errorf("Expected AttendeeEmail 'attendee@example.com', got %s", payload.AttendeeEmail)
	}
}

func TestRSVPTokenExpired(t *testing.T) {
	secret := "test-hmac-secret-xyz"
	token := GenerateRSVPToken(10, "event-uid-99", "attendee@example.com", secret, -1*time.Minute)

	_, err := ParseRSVPToken(token, secret)
	if err == nil {
		t.Fatal("Expected error for expired token, but got nil")
	}
}

func TestRSVPTokenTampered(t *testing.T) {
	secret := "test-hmac-secret-xyz"
	token := GenerateRSVPToken(10, "event-uid-99", "attendee@example.com", secret, 1*time.Hour)

	_, err := ParseRSVPToken(token+"tampered", secret)
	if err == nil {
		t.Fatal("Expected error for tampered token, but got nil")
	}
}

func TestRSVPTokenSeparatorInFields(t *testing.T) {
	secret := "test-hmac-secret-xyz"
	token := GenerateRSVPToken(7, "uid|with|pipes.and.dots", "a|b@example.com", secret, time.Hour)

	payload, err := ParseRSVPToken(token, secret)
	if err != nil {
		t.Fatalf("ParseRSVPToken failed: %v", err)
	}
	if payload.EventUID != "uid|with|pipes.and.dots" || payload.AttendeeEmail != "a|b@example.com" || payload.TenantID != 7 {
		t.Errorf("unexpected payload: %+v", payload)
	}

	if _, err := ParseRSVPToken(token, "other-secret"); err == nil {
		t.Fatal("Expected error for wrong secret, but got nil")
	}
}

func TestRSVPTokenSecretRotation(t *testing.T) {
	token := GenerateRSVPToken(10, "event-uid-99", "attendee@example.com", "old-secret", time.Hour)
	if _, err := ParseRSVPToken(token, "new-secret", "", "old-secret"); err != nil {
		t.Fatalf("link signed with the previous secret rejected: %v", err)
	}
	if _, err := ParseRSVPToken(token, "new-secret"); err == nil {
		t.Fatal("link accepted without its secret")
	}
	if _, err := ParseRSVPToken(token); err == nil {
		t.Fatal("link accepted with no secret at all")
	}
	svc := &Service{jwtSecret: "new-secret"}
	svc.SetPreviousSecrets([]string{"old-secret"})
	if _, err := ParseRSVPToken(token, svc.rsvpSecrets()...); err != nil {
		t.Fatalf("service does not carry previous secrets: %v", err)
	}
}
