package auth

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnrollCodeGatesBootstrap: an unclaimed instance reachable from off-box
// must not hand the vault to whoever arrives first. Before this gate existed,
// POST /api/v1/auth/register/begin returned a valid WebAuthn challenge to any
// anonymous caller, and finishing it minted an owner session.
func TestEnrollCodeGatesBootstrap(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })

	passkeys, err := NewPasskeys(store, "quire", "quire.example.com", []string{"https://quire.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	const code = "ABCDEFGHIJKLMNOP"
	h := &HTTPConfig{Passkeys: passkeys, EnrollCode: code}
	mux := http.NewServeMux()
	h.Routes(mux)

	begin := func(supplied string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/auth/register/begin", nil)
		if supplied != "" {
			req.Header.Set(EnrollCodeHeader, supplied)
		}
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	// No code, wrong code, and a prefix or extension of the real one: all out.
	for _, supplied := range []string{"", "WRONG", code[:len(code)-1], code + "X"} {
		if got := begin(supplied); got != http.StatusUnauthorized {
			t.Errorf("bootstrap with %q = %d, want 401", supplied, got)
		}
	}
	// The real code works, and is accepted case-insensitively because people
	// retype it off a terminal.
	if got := begin(code); got != http.StatusOK {
		t.Errorf("bootstrap with the real code = %d, want 200", got)
	}
	if got := begin(strings.ToLower(code)); got != http.StatusOK {
		t.Errorf("bootstrap with the lowercased code = %d, want 200", got)
	}

	// The query string is no longer read: a code there would end up in
	// every proxy's access log, so it must not work and tempt anyone.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/auth/register/begin?enroll_code="+code, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("bootstrap with the code in the query = %d, want 401", rec.Code)
	}

	// Finishing is gated too — checking only the begin leg would let a caller
	// skip straight to the credential-bearing half.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/auth/register/finish?name=x", strings.NewReader("{}")))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("register/finish without a code = %d, want 401", rec.Code)
	}
}

// TestEnrollCodeIsUnguessable: the code is the only thing standing between a
// public URL and vault ownership, so it must carry real entropy and differ
// every time.
func TestEnrollCodeIsUnguessable(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		code, err := NewEnrollCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) < 16 {
			t.Fatalf("enrollment code %q is too short to resist guessing", code)
		}
		if seen[code] {
			t.Fatalf("enrollment code %q was issued twice", code)
		}
		seen[code] = true
	}
}

// TestEnrollGuessingIsRateLimited: the code has 80 bits, but nothing should
// get to try it at full speed — and spending that budget must not lock the
// same client out of signing in.
func TestEnrollGuessingIsRateLimited(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })
	passkeys, err := NewPasskeys(store, "quire", "quire.example.com", []string{"https://quire.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPConfig{Passkeys: passkeys, EnrollCode: "ABCDEFGHIJKLMNOP"}
	mux := http.NewServeMux()
	h.Routes(mux)

	last := 0
	for range rateAttempts + 1 {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/auth/register/begin", nil)
		req.Header.Set(EnrollCodeHeader, "WRONGWRONGWRONG1")
		mux.ServeHTTP(rec, req)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("guess %d = %d, want 429", rateAttempts+1, last)
	}
	if !h.limiter.allow("192.0.2.1") {
		t.Error("register/begin guesses spent the login budget")
	}
}

// TestNoEnrollCodeDisablesGate documents what an empty EnrollCode means.
// serve always sets one while no passkey exists, so only tests build this.
func TestNoEnrollCodeDisablesGate(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })
	passkeys, err := NewPasskeys(store, "quire", "localhost", []string{"http://localhost:8321"})
	if err != nil {
		t.Fatal(err)
	}
	h := &HTTPConfig{Passkeys: passkeys} // no EnrollCode
	mux := http.NewServeMux()
	h.Routes(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/auth/register/begin", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("ungated bootstrap = %d, want 200", rec.Code)
	}
}
