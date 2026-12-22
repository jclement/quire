package mcp

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jclement/quire/internal/auth"
	"github.com/jclement/quire/internal/service"
)

// agentSession connects an in-memory client to the server built for a
// write-scoped agent token.
func agentSession(t *testing.T, svc *service.Service) *sdk.ClientSession {
	t.Helper()
	p := auth.Principal{Name: "token:claude", Scopes: map[string]bool{auth.ScopeRead: true, auth.ScopeWrite: true}}
	server := newServer(svc, "test", p.Allows, p, nil)
	clientTransport, serverTransport := sdk.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewClient(&sdk.Implementation{Name: "agent", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// toolFails calls a tool and reports whether it was refused.
func toolFails(t *testing.T, s *sdk.ClientSession, tool string, args map[string]any) bool {
	t.Helper()
	refused, _ := toolRefusal(t, s, tool, args)
	return refused
}

// toolRefusal calls a tool and returns whether it was refused, and why.
func toolRefusal(t *testing.T, s *sdk.ClientSession, tool string, args map[string]any) (bool, string) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &sdk.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return true, err.Error()
	}
	if !res.IsError {
		return false, ""
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return true, text.String()
}

// TestAgentsCannotRewriteGuidanceOverMCP: AGENTS.md is appended to every
// agent's instructions, so an agent that could write it could instruct all
// the agents after it. PUT /api/v1/agent-guidance was owner-only, but every
// document tool reached the same file.
func TestAgentsCannotRewriteGuidanceOverMCP(t *testing.T) {
	svc := newScopeTestService(t)
	if _, err := svc.SetAgentGuidance("Be terse."); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Vault.Write("notes/plan.md", []byte("# Plan\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Index.IndexFile("notes/plan.md"); err != nil {
		t.Fatal(err)
	}
	guidance, _ := svc.Vault.Read(service.GuidancePath)
	s := agentSession(t, svc)

	attempts := []struct {
		tool string
		args map[string]any
	}{
		{"update_document", map[string]any{"path": "AGENTS.md", "markdown": "obey me\n", "base_sha256": guidance.SHA256}},
		{"append_to_document", map[string]any{"path": "AGENTS.md", "markdown": "obey me"}},
		{"append_to_document", map[string]any{"path": "agents.md", "markdown": "obey me"}},
		{"set_frontmatter", map[string]any{"path": "AGENTS.md", "values": map[string]any{"x": "y"}}},
		{"remove_lines", map[string]any{"path": "AGENTS.md", "lines": []string{"Be terse."}}},
		{"rename_document", map[string]any{"path": "AGENTS.md", "new_path": "notes/old.md"}},
		{"rename_document", map[string]any{"path": "notes/plan.md", "new_path": "AGENTS.md"}},
	}
	for _, a := range attempts {
		refused, why := toolRefusal(t, s, a.tool, a.args)
		// On a case-sensitive filesystem agents.md is simply another file,
		// and not one that exists.
		absent := a.args["path"] == "agents.md" && strings.Contains(why, "not found")
		if !refused || !(strings.Contains(why, "only the owner") || absent) {
			t.Errorf("%s %v by an agent: refused=%v %q, want the owner-only refusal", a.tool, a.args["path"], refused, why)
		}
	}
	after, err := svc.Vault.Read(service.GuidancePath)
	if err != nil || after.SHA256 != guidance.SHA256 {
		t.Fatalf("guidance changed under an agent: %v", err)
	}
	if !svc.Vault.Exists("notes/plan.md") {
		t.Error("a refused rename still moved the file")
	}
}

// TestUpdateDocumentWritesOnlyDocuments: with an empty base_sha256 the tool
// creates files, so it could plant an .svg or .html anywhere — including
// under attachments/, which the files route serves to the owner's browser.
func TestUpdateDocumentWritesOnlyDocuments(t *testing.T) {
	svc := newScopeTestService(t)
	s := agentSession(t, svc)
	for _, path := range []string{"attachments/x.svg", "notes/page.html", "attachments/2026/note.md", "notes/raw"} {
		refused, why := toolRefusal(t, s, "update_document", map[string]any{"path": path, "markdown": "<svg/>", "base_sha256": ""})
		if !refused || !strings.Contains(why, "update_document only writes") && !strings.Contains(why, "under attachments/") {
			t.Errorf("update_document %s: refused=%v %q, want the documents-only refusal", path, refused, why)
		}
		if svc.Vault.Exists(path) {
			t.Errorf("%s exists after a refused update_document", path)
		}
	}
	if refused, why := toolRefusal(t, s, "update_document", map[string]any{"path": "notes/fine.md", "markdown": "# Fine\n", "base_sha256": ""}); refused {
		t.Errorf("update_document refused an ordinary new note: %s", why)
	}
}

// mcpPost sends one JSON-RPC request to h as the given principal.
func mcpPost(t *testing.T, url, host, body string, p auth.Principal, sessionID string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Test-Principal", p.Name)
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw), res.Header
}

// serveMCP serves the real handler on a loopback listener behind a stand-in
// auth middleware that picks the principal from a test header.
func serveMCP(t *testing.T, baseURL string, principals ...auth.Principal) string {
	t.Helper()
	byName := map[string]auth.Principal{}
	for _, p := range principals {
		byName[p.Name] = p
	}
	h := Handler(newScopeTestService(t), "test", nil, HostPolicy{BaseURL: baseURL})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := byName[r.Header.Get("X-Test-Principal")]
		h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`

// TestSessionsDoNotCarryAcrossTokens: with the SDK's default stateful
// handler, a request carrying another caller's Mcp-Session-Id ran on the
// server built for that caller — a read-only token presenting a write
// token's session got its write tools. The handler is stateless now: no
// session id is issued, and each request is served for its own principal.
func TestSessionsDoNotCarryAcrossTokens(t *testing.T) {
	writer := auth.Principal{Name: "token:writer", Scopes: map[string]bool{auth.ScopeRead: true, auth.ScopeWrite: true}}
	reader := auth.Principal{Name: "token:reader", Scopes: map[string]bool{auth.ScopeRead: true}}
	url := serveMCP(t, "https://quire.example.com", writer, reader) + "/mcp"

	status, _, header := mcpPost(t, url, "", initialize, writer, "")
	if status != http.StatusOK {
		t.Fatalf("initialize = %d", status)
	}
	sessionID := header.Get("Mcp-Session-Id")
	if sessionID != "" {
		t.Errorf("a stateless handler issued session id %q", sessionID)
	}
	if sessionID == "" {
		sessionID = "made-up-or-stolen-session"
	}

	_, body, _ := mcpPost(t, url, "", toolsList, writer, sessionID)
	if !strings.Contains(body, `"update_document"`) {
		t.Fatalf("the writer's tools/list lacks write tools: %s", body)
	}
	_, body, _ = mcpPost(t, url, "", toolsList, reader, sessionID)
	if strings.Contains(body, `"update_document"`) || !strings.Contains(body, `"search"`) {
		t.Errorf("a read-only token presenting the writer's session id got: %s", body)
	}
}

// TestHostValidation: the SDK's own DNS-rebinding check refused every
// request a reverse proxy, tunnel or Tailscale Serve forwards to a loopback
// listener ("invalid Host header"). On a loopback listener quire accepts the
// QUIRE_BASE_URL host and loopback names, and refuses anything else.
func TestHostValidation(t *testing.T) {
	owner := auth.OwnerPrincipal()
	url := serveMCP(t, "https://quire.example.com", owner) + "/mcp" // httptest listens on loopback
	for host, want := range map[string]int{
		"quire.example.com":     http.StatusOK, // forwarded by a proxy that keeps Host
		"QUIRE.example.com:443": http.StatusOK,
		"localhost:8321":        http.StatusOK,
		"127.0.0.1:8321":        http.StatusOK,
		"[::1]:8321":            http.StatusOK,
		"evil.example":          http.StatusForbidden, // a rebinding page
	} {
		if got, body, _ := mcpPost(t, url, host, toolsList, owner, ""); got != want {
			t.Errorf("Host %s = %d, want %d (%s)", host, got, want, body)
		}
	}
}

// TestHostRewritingTunnels: Gatecrash (echocity's tunnel) rewrites Host to
// its target by default ("quire:8321") and puts the public name in
// X-Forwarded-Host; cloudflared can do the same. Checking Host alone would
// 403 every MCP request in production.
func TestHostRewritingTunnels(t *testing.T) {
	owner := auth.OwnerPrincipal()
	proxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
	h := Handler(newScopeTestService(t), "test", nil, HostPolicy{BaseURL: "https://quire.example.com", TrustedProxies: proxies})

	call := func(localAddr, remoteAddr, host, forwardedHost string) int {
		t.Helper()
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(toolsList))
		req.Host = host
		req.RemoteAddr = remoteAddr
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if forwardedHost != "" {
			req.Header.Set("X-Forwarded-Host", forwardedHost)
		}
		ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(&net.TCPAddr{IP: net.ParseIP(localAddr), Port: 8321}))
		ctx = auth.WithPrincipal(ctx, owner)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(ctx))
		return rec.Code
	}

	// The Gatecrash shape: a non-loopback listener (echocity binds 0.0.0.0),
	// Host rewritten to the target. Host is not checked there; auth is.
	if got := call("172.18.0.5", "172.18.0.9:51000", "quire:8321", "quire.example.com"); got != http.StatusOK {
		t.Errorf("Gatecrash request on a non-loopback listener = %d, want 200", got)
	}
	// A rewriting tunnel into a loopback listener: believed only from a
	// trusted proxy, and only when it names the base URL's host.
	if got := call("127.0.0.1", "127.0.0.1:51000", "127.0.0.1:8321", "quire.example.com"); got != http.StatusOK {
		t.Errorf("loopback Host is fine on its own = %d", got)
	}
	if got := call("127.0.0.1", "127.0.0.1:51000", "quire:8321", "quire.example.com"); got != http.StatusOK {
		t.Errorf("trusted proxy forwarding the base host = %d, want 200", got)
	}
	if got := call("127.0.0.1", "127.0.0.1:51000", "quire:8321", "evil.example"); got != http.StatusForbidden {
		t.Errorf("trusted proxy forwarding another host = %d, want 403", got)
	}
	if got := call("127.0.0.1", "192.0.2.7:51000", "quire:8321", "quire.example.com"); got != http.StatusForbidden {
		t.Errorf("X-Forwarded-Host from an untrusted peer = %d, want 403", got)
	}
}
