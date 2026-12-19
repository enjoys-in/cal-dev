package jmap

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

// MethodError is a JMAP method-level error (RFC 8620 §3.6.2) returned by Invoke, or a
// per-object SetError (RFC 8620 §5.3) that a caller turns into one.
type MethodError struct {
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
}

func (e *MethodError) Error() string {
	if e.Description == "" {
		return e.Type
	}
	return e.Type + ": " + e.Description
}

// invokeApp only hands out the *fiber.Ctx values that Invoke passes to the method handlers;
// it never listens.
var invokeApp = sync.OnceValue(func() *fiber.App {
	return fiber.New(fiber.Config{DisableStartupMessage: true})
})

// Invoke runs one JMAP method for an authenticated account outside an HTTP request — the same
// code path as POST /jmap/api, so locking, scheduling (invitations, cancellations) and
// reminders behave identically. args is marshalled to JSON as the method's arguments; the
// method's response object is returned as raw JSON, or a *MethodError when the method failed.
//
// email is the signed-in account's address: an event created with attendees gets it as its
// organizer.
func (h *Handler) Invoke(ctx context.Context, tenantID, userID int, email, method string, args any) (json.RawMessage, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("jmap: %s arguments: %w", method, err)
	}

	app := invokeApp()
	c := app.AcquireCtx(&fasthttp.RequestCtx{})
	defer app.ReleaseCtx(c)
	c.SetUserContext(ctx)
	c.Locals("email", email)

	out := h.dispatchMethod(c, tenantID, userID, &JMAPMethodCall{MethodName: method, Args: raw, CallID: "0"})
	resp, ok := out.([]interface{})
	if !ok || len(resp) < 2 {
		return nil, fmt.Errorf("jmap: %s: unexpected response", method)
	}
	body, err := json.Marshal(resp[1])
	if err != nil {
		return nil, fmt.Errorf("jmap: %s response: %w", method, err)
	}
	if name, _ := resp[0].(string); name == "error" {
		var me MethodError
		if err := json.Unmarshal(body, &me); err != nil || me.Type == "" {
			me = MethodError{Type: "serverFail", Description: string(body)}
		}
		return nil, &me
	}
	return body, nil
}
