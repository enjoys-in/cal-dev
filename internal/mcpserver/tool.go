package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolSpec describes a tool to MCP clients. The hints let clients decide what needs the user's
// confirmation; they are advisory, never a security boundary.
type ToolSpec struct {
	Name        string // snake_case, unique
	Title       string // human-readable
	Description string // what it does and when to use it, written for the model

	ReadOnly    bool // changes nothing
	Destructive bool // may delete or overwrite data (ignored when ReadOnly)
	Idempotent  bool // repeating the same call has no further effect (ignored when ReadOnly)
	OpenWorld   bool // reaches people or systems outside the account, e.g. sends email
}

// ToolFunc is the body of a tool: it runs as id, gets the decoded and schema-validated input,
// and returns the structured output. A returned error becomes a tool error result (isError)
// whose text the model reads, so it should say what to correct.
type ToolFunc[In, Out any] func(ctx context.Context, id Identity, in In) (Out, error)

// addTool registers fn as tool spec on s. The input and output JSON schemas are derived from
// In and Out (json tags for names, `jsonschema:"..."` tags for descriptions; fields without
// omitempty are required). Every call is refused unless the request carries an identity.
func addTool[In, Out any](s *mcp.Server, spec ToolSpec, fn ToolFunc[In, Out]) {
	readOnly, destructive, idempotent, openWorld := spec.ReadOnly, spec.Destructive, spec.Idempotent, spec.OpenWorld
	annotations := &mcp.ToolAnnotations{
		Title:         spec.Title,
		ReadOnlyHint:  readOnly,
		OpenWorldHint: &openWorld,
	}
	if !readOnly {
		annotations.DestructiveHint = &destructive
		annotations.IdempotentHint = idempotent
	}
	tool := &mcp.Tool{
		Name:        spec.Name,
		Title:       spec.Title,
		Description: spec.Description,
		Annotations: annotations,
	}
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var zero Out
		id, ok := identityFrom(req)
		if !ok {
			return nil, zero, errors.New("not authenticated")
		}
		out, err := fn(ctx, id, in)
		return nil, out, err
	})
}

// call runs a JMAP method as id and decodes its response object into T.
func call[T any](ctx context.Context, j JMAP, id Identity, method string, args any) (T, error) {
	var out T
	raw, err := j.Invoke(ctx, id.TenantID, id.UserID, id.Email, method, args)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("%s: unexpected response: %w", method, err)
	}
	return out, nil
}
