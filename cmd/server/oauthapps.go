package main

import (
	"context"
	"log"
	"time"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/response"
	"github.com/gofiber/fiber/v2"
)

// oauthAppStore is the part of the store the connected-apps routes use.
type oauthAppStore interface {
	ListOAuthApps(ctx context.Context, userID int) ([]models.OAuthApp, error)
	RevokeOAuthApp(ctx context.Context, userID int, clientID string) (bool, error)
}

// registerOAuthAppRoutes mounts the apps a user allowed through CalDev's OAuth server
// (standalone): GET / lists them, DELETE /:client_id disconnects one (its refresh tokens are
// revoked; an access token it holds stops within the hour).
func registerOAuthAppRoutes(r fiber.Router, db oauthAppStore) {
	r.Get("/", func(c *fiber.Ctx) error {
		userID := mcpKeyUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		apps, err := db.ListOAuthApps(c.UserContext(), userID)
		if err != nil {
			log.Printf("oauth-apps: list for %d: %v", userID, err)
			return response.Error(c, 500, "list failed")
		}
		return response.Success(c, "Connected apps", fiber.Map{"apps": apps})
	})
	r.Delete("/:client_id", func(c *fiber.Ctx) error {
		userID := mcpKeyUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		ok, err := db.RevokeOAuthApp(c.UserContext(), userID, c.Params("client_id"))
		if err != nil {
			log.Printf("oauth-apps: revoke for %d: %v", userID, err)
			return response.Error(c, 500, "revoke failed")
		}
		if !ok {
			return response.Error(c, 404, "app not connected")
		}
		return response.Success(c, "App disconnected", nil)
	})
}

// purgeOAuthLoop deletes expired OAuth codes and tokens and unused clients every hour.
func purgeOAuthLoop(ctx context.Context, purge func(context.Context) (int64, error)) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := purge(ctx); err != nil {
				log.Printf("oauth: purge: %v", err)
			} else if n > 0 {
				log.Printf("oauth: purged %d expired codes, tokens and clients", n)
			}
		}
	}
}
