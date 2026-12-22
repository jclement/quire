package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jclement/quire/internal/auth"
)

// TestListenDoesNotHold: a subscriptions/listen request must be answered and
// finished, not parked until the client leaves. quire has nothing to notify,
// and a parked request pins its whole server for as long as a proxy keeps the
// connection open.
func TestListenDoesNotHold(t *testing.T) {
	h := Handler(newScopeTestService(t), "test", nil, HostPolicy{BaseURL: "https://quire.example.com"})
	body := `{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{
		"notifications":{"toolsListChanged":true,"promptsListChanged":true,"resourcesListChanged":true},
		"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",
			"io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},
			"io.modelcontextprotocol/clientCapabilities":{}}}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	req = req.WithContext(auth.WithPrincipal(req.Context(), auth.OwnerPrincipal()))

	res := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); h.ServeHTTP(res, req) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("subscriptions/listen is still open after 5s")
	}
	// Proves the request reached the method rather than failing before it.
	if got := res.Body.String(); res.Code != http.StatusOK || !strings.Contains(got, "subscriptions/acknowledged") {
		t.Fatalf("status %d, body %s", res.Code, got)
	}
}
