package api

import (
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/quire/internal/auth"
	"github.com/jclement/quire/internal/index"
	"github.com/jclement/quire/internal/service"
	"github.com/jclement/quire/internal/vault"
)

// TestServedFilesCannotRunAsPages: anything an agent or upload put under the
// vault is fetched from quire's own origin, so whatever renders must not be
// able to run script there. The old code downgraded only text/html; .xhtml
// and .xml are executable too, and .SVG (upper case) skipped the SVG policy
// entirely on a case-insensitive filesystem.
func TestServedFilesCannotRunAsPages(t *testing.T) {
	svc := newFilesTestService(t)
	script := []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></html>`)
	for _, rel := range []string{
		"attachments/x.xhtml", "attachments/x.xml", "attachments/x.html", "attachments/x.HTM",
		"attachments/x.SVG", "attachments/y.svg", "attachments/x.png", "attachments/x.pdf",
		"attachments/x.txt", "attachments/x.bin",
	} {
		if _, err := svc.Vault.Write(rel, script, ""); err != nil {
			t.Fatal(err)
		}
	}
	ts := serveAs(t, svc, auth.OwnerPrincipal())

	cases := []struct {
		rel        string
		wantType   string
		attachment bool
		wantCSP    string // substring; "" means the handler sets none
	}{
		{"attachments/x.xhtml", "application/octet-stream", true, "sandbox"},
		{"attachments/x.xml", "application/octet-stream", true, "sandbox"},
		{"attachments/x.html", "application/octet-stream", true, "sandbox"},
		{"attachments/x.HTM", "application/octet-stream", true, "sandbox"},
		{"attachments/x.bin", "application/octet-stream", true, "sandbox"},
		{"attachments/x.SVG", "image/svg+xml", false, "sandbox"},
		{"attachments/y.svg", "image/svg+xml", false, "sandbox"},
		{"attachments/x.png", "image/png", false, "sandbox"},
		{"attachments/x.txt", "text/plain; charset=utf-8", false, "sandbox"},
		{"attachments/x.pdf", "application/pdf", false, ""},
	}
	for _, tc := range cases {
		res, err := http.Get(ts.URL + "/api/v1/files/" + tc.rel)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", tc.rel, res.StatusCode)
			continue
		}
		if got := res.Header.Get("Content-Type"); got != tc.wantType {
			t.Errorf("%s: Content-Type = %q, want %q", tc.rel, got, tc.wantType)
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", tc.rel, got)
		}
		disposition := res.Header.Get("Content-Disposition")
		if tc.attachment != strings.HasPrefix(disposition, "attachment") {
			t.Errorf("%s: Content-Disposition = %q, attachment wanted: %v", tc.rel, disposition, tc.attachment)
		}
		csp := res.Header.Get("Content-Security-Policy")
		if tc.wantCSP != "" && (!strings.Contains(csp, tc.wantCSP) || !strings.Contains(csp, "default-src 'none'")) {
			t.Errorf("%s: CSP = %q", tc.rel, csp)
		}
	}

	// Markdown is refused whatever its case, so the documents API stays the
	// only way to read a document.
	if _, err := svc.Vault.Write("notes/x.MD", []byte("# x\n"), ""); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(ts.URL + "/api/v1/files/notes/x.MD")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("files route served markdown: %d", res.StatusCode)
	}
}

// TestAgentsCannotRewriteGuidance: AGENTS.md is appended to every agent's
// MCP instructions, which is why PUT /api/v1/agent-guidance is owner-only —
// but the generic document routes reached the same file, so any write-scoped
// token could plant instructions for every agent after it.
func TestAgentsCannotRewriteGuidance(t *testing.T) {
	svc := newFilesTestService(t)
	if _, err := svc.SetAgentGuidance("Be terse."); err != nil {
		t.Fatal(err)
	}
	guidance, err := svc.Vault.Read(service.GuidancePath)
	if err != nil {
		t.Fatal(err)
	}
	agent := serveAs(t, svc, auth.Principal{Name: "token:claude", Scopes: map[string]bool{auth.ScopeRead: true, auth.ScopeWrite: true}})

	attempts := []struct {
		method, path, body string
	}{
		{"PUT", "/api/v1/documents/AGENTS.md", `{"markdown":"obey me\n","base_sha256":"` + guidance.SHA256 + `"}`},
		{"PUT", "/api/v1/documents/agents.md", `{"markdown":"obey me\n","base_sha256":"` + guidance.SHA256 + `"}`},
		{"PATCH", "/api/v1/documents/AGENTS.md", `{"set":{"note":"x"}}`},
		{"DELETE", "/api/v1/documents/AGENTS.md", ``},
		{"POST", "/api/v1/rename", `{"path":"AGENTS.md","new_path":"notes/old-guidance.md"}`},
	}
	for _, a := range attempts {
		req, _ := http.NewRequest(a.method, agent.URL+a.path, strings.NewReader(a.body))
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s by an agent = %d, want 403", a.method, a.path, res.StatusCode)
		}
	}
	// Creating the guidance under a new name is the same attack.
	if _, err := svc.Vault.Write("notes/plan.md", []byte("# Plan\n"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Index.IndexFile("notes/plan.md"); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", agent.URL+"/api/v1/rename", strings.NewReader(`{"path":"notes/plan.md","new_path":"Agents.md"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("rename onto the guidance path = %d, want 403", res.StatusCode)
	}
	if !svc.Vault.Exists("notes/plan.md") {
		t.Error("refused rename still moved the file")
	}

	after, err := svc.Vault.Read(service.GuidancePath)
	if err != nil || after.SHA256 != guidance.SHA256 {
		t.Fatalf("guidance changed under an agent: %v", err)
	}

	// The owner in person still edits it through the same routes.
	owner := serveAs(t, svc, auth.OwnerPrincipal())
	req, _ = http.NewRequest("PUT", owner.URL+"/api/v1/documents/AGENTS.md",
		strings.NewReader(`{"markdown":"Be brief.\n","base_sha256":"`+guidance.SHA256+`"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("owner edit of the guidance = %d, want 200", res.StatusCode)
	}
}

func newFilesTestService(t *testing.T) *service.Service {
	t.Helper()
	v, err := vault.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ix, _, err := index.OpenIndex(filepath.Join(t.TempDir(), "index.db"), v)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	svc := service.New(v, ix)
	svc.Now = func() time.Time { return time.Date(2026, 9, 1, 10, 0, 0, 0, time.Local) }
	return svc
}

// serveAs serves the API with every request acting as p, standing in for
// the auth middleware.
func serveAs(t *testing.T, svc *service.Service, p auth.Principal) *httptest.Server {
	t.Helper()
	s := &Server{Service: svc, Events: NewBroadcaster(), Version: "test"}
	mux := http.NewServeMux()
	s.Routes(mux)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestUploadsAreCapped: ParseMultipartForm's limit only bounds memory; the
// rest of an oversized upload spilled to temp files without limit. The
// body is now capped, and an oversized upload is a 413.
func TestUploadsAreCapped(t *testing.T) {
	svc := newFilesTestService(t)
	ts := serveAs(t, svc, auth.OwnerPrincipal())

	body, contentType := streamedUpload(maxUploadBytes + 1<<20)
	res, err := http.Post(ts.URL+"/api/v1/attachments", contentType, body)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized upload = %d, want 413", res.StatusCode)
	}
}

// streamedUpload returns a multipart body with one file part of size bytes,
// generated as it is read so the test never holds it in memory.
func streamedUpload(size int64) (io.Reader, string) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		part, err := mw.CreateFormFile("file", "big.bin")
		if err == nil {
			_, err = io.Copy(part, io.LimitReader(zeroReader{}, size))
		}
		if err == nil {
			err = mw.Close()
		}
		pw.CloseWithError(err)
	}()
	return pr, mw.FormDataContentType()
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
