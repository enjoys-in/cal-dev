package main

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/response"
	"github.com/enjoys-in/cal-dev/internal/store"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

// App password management: /api/app-passwords (JWT). A person lists, creates, renames, changes
// and revokes the passwords their CalDAV clients sign in with. A password is shown only in the
// response that sets it, and only when the server generated it; it is stored as a bcrypt hash.

const (
	appPasswordLabelMax     = 256 // app_passwords.label is VARCHAR(256)
	appPasswordDefaultLabel = "App password"
)

// appPasswordStore is the part of the store these handlers use.
type appPasswordStore interface {
	GetAppPasswordsByUser(ctx context.Context, userID int) ([]*models.AppPassword, error)
	CreateAppPasswordFromInput(ctx context.Context, ap *store.AppPasswordInput) error
	UpdateAppPasswordForUser(ctx context.Context, userID int, id string, label, passwordHash *string) (*models.AppPassword, error)
	DeleteAppPasswordForUser(ctx context.Context, userID int, id string) (bool, error)
}

// appPasswordLogins ends cached CalDAV logins made with an app password.
type appPasswordLogins interface {
	ForgetAppPassword(id string)
}

// appPasswordView is what the API shows of an app password: never its hash.
type appPasswordView struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	// Password is set only in the response that generated it.
	Password string `json:"password,omitempty"`
}

func viewAppPassword(ap *models.AppPassword) appPasswordView {
	scopes := ap.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return appPasswordView{ID: ap.ID, Label: ap.Label, Scopes: scopes, CreatedAt: ap.CreatedAt, LastUsedAt: ap.LastUsedAt}
}

func registerAppPasswordRoutes(group fiber.Router, db appPasswordStore, logins appPasswordLogins) {
	group.Get("/", listAppPasswordsHandler(db))
	group.Post("/", createAppPasswordHandler(db))
	group.Patch("/:id", updateAppPasswordHandler(db, logins))
	group.Delete("/:id", deleteAppPasswordHandler(db, logins))
}

func appPasswordUser(c *fiber.Ctx) int {
	userID, _ := c.Locals("user_id").(int)
	return userID
}

// appPasswordLabel trims a label and checks its length. ok is false when it is too long.
func appPasswordLabel(label string) (string, bool) {
	label = strings.TrimSpace(label)
	return label, utf8.RuneCountInString(label) <= appPasswordLabelMax
}

// newAppPassword returns the password to store: the one given, after checking it, or a generated
// one. generated tells whether the response may show it.
func newAppPassword(given string) (password string, generated bool, err error) {
	if given == "" {
		password, err = auth.GenerateAppPassword()
		return password, true, err
	}
	return given, false, auth.CheckAppPasswordChoice(given)
}

// listAppPasswordsHandler: GET /api/app-passwords/ — the user's app passwords, newest first.
func listAppPasswordsHandler(db appPasswordStore) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := appPasswordUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		list, err := db.GetAppPasswordsByUser(c.UserContext(), userID)
		if err != nil {
			return response.Error(c, 500, "list failed")
		}
		views := make([]appPasswordView, 0, len(list))
		for _, ap := range list {
			views = append(views, viewAppPassword(ap))
		}
		return response.Success(c, "App passwords", views)
	}
}

// createAppPasswordHandler: POST /api/app-passwords/ {label, password?}. Without a password the
// server generates one and returns it once; a chosen one must be 8 to 72 characters.
func createAppPasswordHandler(db appPasswordStore) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := appPasswordUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		var req struct {
			Label    string `json:"label"`
			Password string `json:"password"`
		}
		if err := c.BodyParser(&req); err != nil {
			return response.Error(c, 400, "invalid request")
		}
		label, ok := appPasswordLabel(req.Label)
		if !ok {
			return response.Error(c, 400, "label is too long")
		}
		if label == "" {
			label = appPasswordDefaultLabel
		}
		password, generated, err := newAppPassword(req.Password)
		if errors.Is(err, auth.ErrAppPasswordLength) {
			return response.Error(c, 400, err.Error())
		} else if err != nil {
			return response.Error(c, 500, "password generation failed")
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			return response.Error(c, 500, "password hash failed")
		}

		ap := &store.AppPasswordInput{UserID: userID, Label: label, PasswordHash: hash}
		if err := db.CreateAppPasswordFromInput(c.UserContext(), ap); err != nil {
			return response.Error(c, 500, "create failed")
		}
		view := appPasswordView{ID: ap.ID, Label: ap.Label, Scopes: []string{}, CreatedAt: ap.CreatedAt}
		if generated {
			view.Password = password
		}
		return response.Created(c, "App password created. Use your email and this password to sign in to CalDAV.", view)
	}
}

// updateAppPasswordHandler: PATCH /api/app-passwords/:id {label?, password?, generate?}.
// label renames it; password sets a chosen new password; generate: true sets a generated one and
// returns it once. Changing the password signs out every client using the old one.
func updateAppPasswordHandler(db appPasswordStore, logins appPasswordLogins) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := appPasswordUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		id := c.Params("id")
		if _, err := uuid.Parse(id); err != nil {
			return response.Error(c, 404, "app password not found")
		}
		var req struct {
			Label    *string `json:"label"`
			Password *string `json:"password"`
			Generate bool    `json:"generate"`
		}
		if err := c.BodyParser(&req); err != nil {
			return response.Error(c, 400, "invalid request")
		}
		if req.Password != nil && req.Generate {
			return response.Error(c, 400, "send either password or generate, not both")
		}
		if req.Label == nil && req.Password == nil && !req.Generate {
			return response.Error(c, 400, "nothing to update: send label, password or generate")
		}

		var label *string
		if req.Label != nil {
			l, ok := appPasswordLabel(*req.Label)
			if !ok {
				return response.Error(c, 400, "label is too long")
			}
			if l == "" {
				return response.Error(c, 400, "label must not be empty")
			}
			label = &l
		}

		var hash *string
		password, generated := "", false
		if req.Password != nil || req.Generate {
			given := ""
			if req.Password != nil {
				given = *req.Password
				if given == "" {
					return response.Error(c, 400, auth.ErrAppPasswordLength.Error())
				}
			}
			var err error
			password, generated, err = newAppPassword(given)
			if errors.Is(err, auth.ErrAppPasswordLength) {
				return response.Error(c, 400, err.Error())
			} else if err != nil {
				return response.Error(c, 500, "password generation failed")
			}
			h, err := auth.HashPassword(password)
			if err != nil {
				return response.Error(c, 500, "password hash failed")
			}
			hash = &h
		}

		ap, err := db.UpdateAppPasswordForUser(c.UserContext(), userID, id, label, hash)
		if err != nil {
			return response.Error(c, 500, "update failed")
		}
		if ap == nil {
			return response.Error(c, 404, "app password not found")
		}
		if hash != nil {
			logins.ForgetAppPassword(id)
		}
		view := viewAppPassword(ap)
		if generated {
			view.Password = password
		}
		return response.Success(c, "App password updated", view)
	}
}

// deleteAppPasswordHandler: DELETE /api/app-passwords/:id — revokes it at once.
func deleteAppPasswordHandler(db appPasswordStore, logins appPasswordLogins) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := appPasswordUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		id := c.Params("id")
		if _, err := uuid.Parse(id); err != nil {
			return response.Error(c, 404, "app password not found")
		}
		found, err := db.DeleteAppPasswordForUser(c.UserContext(), userID, id)
		if err != nil {
			return response.Error(c, 500, "delete failed")
		}
		if !found {
			return response.Error(c, 404, "app password not found")
		}
		logins.ForgetAppPassword(id)
		return c.SendStatus(204)
	}
}
