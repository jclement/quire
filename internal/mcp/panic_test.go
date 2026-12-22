package mcp

import (
	"context"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestPanicInAToolIsAnError: uncaught, it would end the test process, as it
// would the server.
func TestPanicInAToolIsAnError(t *testing.T) {
	session, svc := connectWithService(t)
	ix := svc.Index
	svc.Index = nil
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name: "search", Arguments: map[string]any{"query": "acme"},
	})
	if err == nil && !res.IsError {
		t.Error("the call reported success")
	}
	svc.Index = ix
	call(t, session, "search", map[string]any{"query": "acme"})
}
