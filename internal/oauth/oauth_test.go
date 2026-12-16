package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jclement/quire/internal/auth"
	"github.com/jclement/quire/internal/config"
)

// newTestServer wires the OAuth server the way main does: consent is proved
// by a passkey session cookie.
func newTestServer(t *testing.T) (*Server, *http.ServeMux, *auth.Store) {
	t.Helper()
	store, err := auth.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })

	isOwner := func(r *http.Request) bool {
		cookie, err := r.Cookie(auth.SessionCookie)
		if err != nil {
			return false
		}
		_, err = store.SessionPrincipal(cookie.Value)
		return err == nil
	}
	s := New(store, "https://quire.example.ts.net", isOwner)
	mux := http.NewServeMux()
	s.Routes(mux)
	return s, mux, store
}

// sessionFor mints a real login session — the only owner signal the consent
// page accepts.
func sessionFor(t *testing.T, store *auth.Store) string {
	t.Helper()
	token, err := store.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// postForm posts as the owner when session is non-empty.
func postForm(mux *http.ServeMux, path string, form url.Values, session string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if session != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestFullConnectorFlow walks the exact dance a claude.ai connector does:
// metadata discovery → DCR → authorize + consent → code exchange with PKCE →
// authenticated request → refresh rotation → reuse detection.
func TestFullConnectorFlow(t *testing.T) {
	s, mux, store := newTestServer(t)

	// 1. Discovery.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil))
	var meta map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil || meta["issuer"] != "https://quire.example.ts.net" {
		t.Fatalf("metadata = %d %s", rec.Code, rec.Body.String())
	}

	// 2. Dynamic client registration.
	regBody := `{"client_name":"Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback"]}`
	req := httptest.NewRequest("POST", "/oauth/register", strings.NewReader(regBody))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("register = %d %s", rec.Code, rec.Body.String())
	}
	var client struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &client); err != nil || client.ClientID == "" {
		t.Fatal("no client_id")
	}

	// 3. Authorize: PKCE pair, consent page, approval.
	verifier := "test-verifier-string-that-is-long-enough-for-pkce"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authorizeURL := "/oauth/authorize?response_type=code&client_id=" + client.ClientID +
		"&redirect_uri=" + url.QueryEscape("https://claude.ai/api/mcp/auth_callback") +
		"&state=xyz&code_challenge=" + challenge + "&code_challenge_method=S256&scope=read+write+tasks"

	// Anyone who is not signed in is told to sign in, not shown a consent
	// form they could approve.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", authorizeURL, nil))
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "Sign in") {
		t.Fatalf("unauthenticated authorize = %d %s", rec.Code, rec.Body.String())
	}

	session := sessionFor(t, store)

	// Signed in → consent form with a nonce.
	req = httptest.NewRequest("GET", authorizeURL, nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Claude") {
		t.Fatalf("consent form = %d", rec.Code)
	}
	nonce := regexp.MustCompile(`name="nonce" value="([0-9a-f]+)"`).FindStringSubmatch(rec.Body.String())
	if nonce == nil {
		t.Fatal("no nonce in consent form")
	}

	// Approve.
	rec = postForm(mux, "/oauth/authorize", url.Values{
		"nonce": {nonce[1]}, "client_id": {client.ClientID},
		"redirect_uri": {"https://claude.ai/api/mcp/auth_callback"},
		"state":        {"xyz"}, "code_challenge": {challenge},
		"scope": {"read write tasks"}, "decision": {"approve"},
	}, session)
	if rec.Code != 302 {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body.String())
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Query().Get("state") != "xyz" || loc.Query().Get("code") == "" {
		t.Fatalf("redirect = %q", rec.Header().Get("Location"))
	}
	code := loc.Query().Get("code")

	// 4. Token exchange with the PKCE verifier.
	rec = postForm(mux, "/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"client_id":     {client.ClientID},
		"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
		"code_verifier": {verifier},
	}, "")
	if rec.Code != 200 {
		t.Fatalf("token = %d %s", rec.Code, rec.Body.String())
	}
	var tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tokens); err != nil ||
		!strings.HasPrefix(tokens.AccessToken, "oaq_") || tokens.TokenType != "Bearer" {
		t.Fatalf("token body = %s", rec.Body.String())
	}

	// Codes are single-use.
	rec = postForm(mux, "/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"client_id":     {client.ClientID},
		"redirect_uri":  {"https://claude.ai/api/mcp/auth_callback"},
		"code_verifier": {verifier},
	}, "")
	if rec.Code != 400 {
		t.Errorf("code reuse = %d", rec.Code)
	}

	// 5. The access token authenticates through the real API middleware,
	// carrying the scopes it was granted — read on a GET, write on a POST.
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mw := store.Middleware(config.AuthTokenOnly, s.WWWAuthenticate(), ok)
	call := func(method, path, token string) int {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := call("GET", "/api/v1/documents", tokens.AccessToken); got != 200 {
		t.Errorf("oauth token on read = %d", got)
	}
	if got := call("POST", "/api/v1/documents", tokens.AccessToken); got != 200 {
		t.Errorf("oauth token on write = %d", got)
	}
	// A 401 on /mcp must advertise where the authorization server lives —
	// that header is the whole discovery mechanism for connectors.
	mcpReq := httptest.NewRequest("POST", "/mcp", nil)
	rec = httptest.NewRecorder()
	mw.ServeHTTP(rec, mcpReq)
	if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"), "oauth-protected-resource") {
		t.Errorf("mcp challenge = %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}

	// 6. Refresh rotation: new pair; old refresh works only briefly (grace),
	// and the rotated-out access token is replaced.
	rec = postForm(mux, "/oauth/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {tokens.RefreshToken},
	}, "")
	if rec.Code != 200 {
		t.Fatalf("refresh = %d %s", rec.Code, rec.Body.String())
	}
	var rotated struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &rotated)
	if rotated.RefreshToken == tokens.RefreshToken || rotated.AccessToken == tokens.AccessToken {
		t.Errorf("rotation reused credentials")
	}

	// 7. Revocation kills the grant.
	rec = postForm(mux, "/oauth/revoke", url.Values{"token": {rotated.AccessToken}}, "")
	if rec.Code != 200 {
		t.Fatalf("revoke = %d", rec.Code)
	}
	if got := call("GET", "/api/v1/documents", rotated.AccessToken); got != 401 {
		t.Errorf("revoked access token = %d, want 401", got)
	}
}

func TestAuthorizeRejectsBadRequests(t *testing.T) {
	_, mux, store := newTestServer(t)
	client, err := store.RegisterOAuthClient("Test", []string{"https://ok.example/cb"})
	if err != nil {
		t.Fatal(err)
	}

	get := func(query string) int {
		req := httptest.NewRequest("GET", "/oauth/authorize?"+query, nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: sessionFor(t, store)})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	base := "response_type=code&client_id=" + client.ID + "&code_challenge=abc&code_challenge_method=S256"
	// Unregistered redirect must never be redirected to.
	if got := get(base + "&redirect_uri=" + url.QueryEscape("https://evil.example/cb")); got != 400 {
		t.Errorf("unregistered redirect = %d", got)
	}
	// PKCE is mandatory.
	if got := get("response_type=code&client_id=" + client.ID + "&redirect_uri=" + url.QueryEscape("https://ok.example/cb")); got != 400 {
		t.Errorf("missing PKCE = %d", got)
	}
	// A dangerous redirect registered before validation tightened is still
	// never redirected to.
	if _, err := store.DB.Exec("UPDATE oauth_clients SET redirect_uris = ? WHERE id = ?",
		`["https://ok.example/cb","javascript:alert(1)"]`, client.ID); err != nil {
		t.Fatal(err)
	}
	if got := get(base + "&redirect_uri=" + url.QueryEscape("javascript:alert(1)")); got != 400 {
		t.Errorf("legacy javascript: redirect = %d", got)
	}
	// Unknown scope rejected.
	if got := get(base + "&redirect_uri=" + url.QueryEscape("https://ok.example/cb") + "&scope=admin"); got != 400 {
		t.Errorf("bad scope = %d", got)
	}
}

func TestRegisterValidatesRedirects(t *testing.T) {
	_, mux, _ := newTestServer(t)
	for body, want := range map[string]int{
		`{"client_name":"x","redirect_uris":["https://ok.example/cb"]}`:  201,
		`{"client_name":"x","redirect_uris":["http://localhost:33418"]}`: 201, // native loopback
		`{"client_name":"x","redirect_uris":["http://evil.example/cb"]}`: 400, // plain http, non-loopback
		`{"client_name":"x","redirect_uris":[]}`:                         400,
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/oauth/register", strings.NewReader(body)))
		if rec.Code != want {
			t.Errorf("register %s = %d, want %d", body, rec.Code, want)
		}
	}
}

// pkcePair returns a verifier and its S256 challenge.
func pkcePair() (verifier, challenge string) {
	verifier = "test-verifier-string-that-is-long-enough-for-pkce"
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// consentNonce opens the consent form as the owner and returns its nonce.
func consentNonce(t *testing.T, mux *http.ServeMux, authorizeURL, session string) string {
	t.Helper()
	req := httptest.NewRequest("GET", authorizeURL, nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: session})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("consent form = %d %s", rec.Code, rec.Body.String())
	}
	m := regexp.MustCompile(`name="nonce" value="([0-9a-f]+)"`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatal("no nonce in consent form")
	}
	return m[1]
}

// grantTokens runs authorize → consent → code exchange and returns the
// token response.
func grantTokens(t *testing.T, mux *http.ServeMux, store *auth.Store, clientID, redirectURI string) (access, refresh string) {
	t.Helper()
	verifier, challenge := pkcePair()
	session := sessionFor(t, store)
	nonce := consentNonce(t, mux, "/oauth/authorize?response_type=code&client_id="+clientID+
		"&redirect_uri="+url.QueryEscape(redirectURI)+"&code_challenge="+challenge+
		"&code_challenge_method=S256&scope=read", session)
	rec := postForm(mux, "/oauth/authorize", url.Values{"nonce": {nonce}, "decision": {"approve"}}, session)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	rec = postForm(mux, "/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"client_id": {clientID}, "redirect_uri": {redirectURI}, "code_verifier": {verifier},
	}, "")
	if rec.Code != 200 {
		t.Fatalf("token = %d %s", rec.Code, rec.Body.String())
	}
	var tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokens)
	return tokens.AccessToken, tokens.RefreshToken
}

// TestTokenResponsesAreNotCached: a token response is a credential, and
// RFC 6749 §5.1 requires no-store so no proxy or browser keeps one.
func TestTokenResponsesAreNotCached(t *testing.T) {
	_, mux, _ := newTestServer(t)
	rec := postForm(mux, "/oauth/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"orq_bogus"}}, "")
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("token Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

// TestRefreshGraceReplayDoesNotExtendWindow: replaying the rotated-out
// refresh token inside the grace window used to restart the window, so a
// stolen token could mint a fresh pair every minute forever.
func TestRefreshGraceReplayDoesNotExtendWindow(t *testing.T) {
	_, mux, store := newTestServer(t)
	client, err := store.RegisterOAuthClient("Claude", []string{"https://claude.ai/api/mcp/auth_callback"})
	if err != nil {
		t.Fatal(err)
	}
	_, r1 := grantTokens(t, mux, store, client.ID, "https://claude.ai/api/mcp/auth_callback")

	refresh := func(token, clientID string) int {
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}}
		if clientID != "" {
			form.Set("client_id", clientID)
		}
		return postForm(mux, "/oauth/token", form, "").Code
	}
	if got := refresh(r1, client.ID); got != 200 {
		t.Fatalf("first refresh = %d", got)
	}
	var rotatedAt string
	if err := store.DB.QueryRow("SELECT rotated_at FROM oauth_tokens").Scan(&rotatedAt); err != nil {
		t.Fatal(err)
	}
	// Inside the grace window a lost-response retry still works...
	if got := refresh(r1, client.ID); got != 200 {
		t.Fatalf("grace replay = %d", got)
	}
	// ...but does not move the window.
	var after string
	_ = store.DB.QueryRow("SELECT rotated_at FROM oauth_tokens").Scan(&after)
	if after != rotatedAt {
		t.Errorf("grace replay moved rotated_at from %s to %s", rotatedAt, after)
	}
	// Once the window has passed, the same replay is theft: the grant dies.
	if _, err := store.DB.Exec("UPDATE oauth_tokens SET rotated_at = ?", "2000-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if got := refresh(r1, client.ID); got != 400 {
		t.Errorf("replay after the window = %d, want 400", got)
	}
	var revoked string
	_ = store.DB.QueryRow("SELECT revoked_at FROM oauth_tokens").Scan(&revoked)
	if revoked == "" {
		t.Error("replay after the window did not revoke the grant")
	}
}

// TestRefreshChecksClientID: a refresh token presented under another
// client's id is refused rather than honoured for whoever holds it.
func TestRefreshChecksClientID(t *testing.T) {
	_, mux, store := newTestServer(t)
	client, err := store.RegisterOAuthClient("Claude", []string{"https://claude.ai/api/mcp/auth_callback"})
	if err != nil {
		t.Fatal(err)
	}
	_, refresh := grantTokens(t, mux, store, client.ID, "https://claude.ai/api/mcp/auth_callback")
	rec := postForm(mux, "/oauth/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {"someone-else"},
	}, "")
	if rec.Code != 400 {
		t.Errorf("refresh under another client_id = %d, want 400", rec.Code)
	}
}

// TestConsentActsOnWhatWasShown: the consent POST used to read scope and
// code_challenge from hidden inputs without re-validating them, so a form
// edited between page and click could mint a code for other scopes or none
// of PKCE. It now acts only on the request the GET validated.
func TestConsentActsOnWhatWasShown(t *testing.T) {
	_, mux, store := newTestServer(t)
	client, err := store.RegisterOAuthClient("Claude", []string{"https://claude.ai/api/mcp/auth_callback"})
	if err != nil {
		t.Fatal(err)
	}
	_, challenge := pkcePair()
	session := sessionFor(t, store)
	nonce := consentNonce(t, mux, "/oauth/authorize?response_type=code&client_id="+client.ID+
		"&redirect_uri="+url.QueryEscape("https://claude.ai/api/mcp/auth_callback")+
		"&code_challenge="+challenge+"&code_challenge_method=S256&scope=read&state=s1", session)

	rec := postForm(mux, "/oauth/authorize", url.Values{
		"nonce": {nonce}, "decision": {"approve"},
		"scope": {"read write tasks admin"}, "code_challenge": {""},
		"redirect_uri": {"https://evil.example/cb"}, "state": {"forged"},
	}, session)
	if rec.Code != 302 {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body.String())
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if loc.Host != "claude.ai" || loc.Query().Get("state") != "s1" {
		t.Fatalf("redirect = %s", loc)
	}
	var scopes, storedChallenge string
	if err := store.DB.QueryRow("SELECT scopes, challenge FROM oauth_codes").Scan(&scopes, &storedChallenge); err != nil {
		t.Fatal(err)
	}
	if scopes != "read" || storedChallenge != challenge {
		t.Errorf("code minted with scopes %q challenge %q, want what the form showed", scopes, storedChallenge)
	}
	// And the form is single use.
	rec = postForm(mux, "/oauth/authorize", url.Values{"nonce": {nonce}, "decision": {"approve"}}, session)
	if rec.Code != 400 {
		t.Errorf("second POST of one consent form = %d, want 400", rec.Code)
	}
}

// TestRedirectURIRules covers the redirect URIs registration must refuse
// and the native-app ones it must accept.
func TestRedirectURIRules(t *testing.T) {
	for uri, want := range map[string]bool{
		"https://claude.ai/api/mcp/auth_callback":  true,
		"http://127.0.0.1:33418/callback":          true,
		"http://[::1]:8000/cb":                     true,
		"com.example.app:/callback":                true,
		"javascript:alert(1)":                      false,
		"JavaScript:alert(1)":                      false,
		"data:text/html,<script>alert(1)</script>": false,
		"file:///etc/passwd":                       false,
		"vbscript:msgbox":                          false,
		"https://ok.example/cb#frag":               false,
		"http://evil.example/cb":                   false,
	} {
		if got := validRedirectURI(uri); got != want {
			t.Errorf("validRedirectURI(%q) = %v, want %v", uri, got, want)
		}
	}
}

// TestLoopbackRedirectAnyPort: native apps bind whatever port is free when
// the user logs in (RFC 8252 §7.3), so a loopback redirect matches in every
// part but the port — and only there.
func TestLoopbackRedirectAnyPort(t *testing.T) {
	c := auth.OAuthClient{RedirectURIs: []string{"http://127.0.0.1:33418/callback", "https://ok.example:8443/cb"}}
	for uri, want := range map[string]bool{
		"http://127.0.0.1:33418/callback": true,
		"http://127.0.0.1:51000/callback": true,
		"http://127.0.0.1/callback":       true,
		"http://127.0.0.1:51000/other":    false,
		"http://localhost:51000/callback": false, // a different host is a different redirect
		"https://ok.example:9443/cb":      false, // not loopback: exact match only
		"https://ok.example:8443/cb":      true,
	} {
		if got := c.AllowsRedirect(uri); got != want {
			t.Errorf("AllowsRedirect(%q) = %v, want %v", uri, got, want)
		}
	}
}

// TestStaleRegistrationsArePruned: unconsented registrations used to count
// against the cap forever, so twenty anonymous POSTs bricked OAuth.
func TestStaleRegistrationsArePruned(t *testing.T) {
	_, _, store := newTestServer(t)
	for i := range 20 {
		if _, err := store.RegisterOAuthClient("spam", []string{"https://spam.example/cb"}); err != nil {
			t.Fatalf("registration %d: %v", i, err)
		}
	}
	if _, err := store.RegisterOAuthClient("Claude", []string{"https://claude.ai/cb"}); err == nil {
		t.Fatal("cap not enforced")
	}
	if _, err := store.DB.Exec("UPDATE oauth_clients SET created_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RegisterOAuthClient("Claude", []string{"https://claude.ai/cb"}); err != nil {
		t.Errorf("registration after the spam aged out: %v", err)
	}
}

// TestRegisterIsRateLimited: DCR is unauthenticated, so it is metered.
func TestRegisterIsRateLimited(t *testing.T) {
	_, mux, _ := newTestServer(t)
	last := 0
	for range registerRateBudget + 1 {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/oauth/register",
			strings.NewReader(`{"client_name":"x","redirect_uris":["https://ok.example/cb"]}`)))
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("registration past the budget = %d, want 429", last)
	}
}
