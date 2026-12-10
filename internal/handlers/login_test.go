//go:build integration

package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/email"
)

// loginRequest posts credentials the way the login form does.
func loginRequest(addr, password string) *http.Request {
	form := url.Values{}
	form.Set("email", addr)
	form.Set("password", password)
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

// smtpSender is a configured (but never dialed) sender, so smtpEnabled() is
// true and the email-verification gate applies.
func smtpSender() *email.Sender {
	return &email.Sender{Config: email.Config{Host: "smtp.test", Port: "587", From: "noreply@test"}}
}

func loginError(t *testing.T, tmpl *mockTemplate) map[string]interface{} {
	t.Helper()
	if len(tmpl.calls) != 1 {
		t.Fatalf("expected 1 template call, got %d", len(tmpl.calls))
	}
	if tmpl.calls[0].Name != "login.html" {
		t.Fatalf("rendered %q, want login.html", tmpl.calls[0].Name)
	}
	data, ok := tmpl.calls[0].Data.(map[string]interface{})
	if !ok {
		t.Fatalf("template data is %T, want map", tmpl.calls[0].Data)
	}
	return data
}

func sessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == "session" && c.Value != "" {
			return c
		}
	}
	return nil
}

// The happy path: a session cookie that actually resolves to a session row,
// and a redirect to the dashboard.
func TestAuthHandler_Login_Success(t *testing.T) {
	database := testDB(t)
	tmpl := &mockTemplate{}
	u := accountUser(t, database, "login-ok@example.com", "LoginOK")
	h := &AuthHandler{DB: database, Tmpl: tmpl, SecureCookies: true}

	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-ok@example.com", testPassword))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/dashboard" {
		t.Errorf("redirect = %q, want /dashboard", loc)
	}
	c := sessionCookie(rec)
	if c == nil {
		t.Fatal("no session cookie was set")
	}
	if !c.HttpOnly {
		t.Error("session cookie must be HttpOnly so script cannot read it")
	}
	if !c.Secure {
		t.Error("session cookie should be Secure when SecureCookies is set")
	}

	sess, err := db.GetSession(context.Background(), database, c.Value)
	if err != nil {
		t.Fatalf("cookie value does not resolve to a session: %v", err)
	}
	if sess.UserID != u.ID {
		t.Errorf("session belongs to user %d, want %d", sess.UserID, u.ID)
	}
}

// SecureCookies is false in local development (plain HTTP), and the flag has
// to follow it or the cookie is silently dropped by the browser.
func TestAuthHandler_Login_InsecureCookieWhenConfigured(t *testing.T) {
	database := testDB(t)
	accountUser(t, database, "login-insecure@example.com", "LoginInsecure")
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, SecureCookies: false}

	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-insecure@example.com", testPassword))

	c := sessionCookie(rec)
	if c == nil {
		t.Fatal("no session cookie was set")
	}
	if c.Secure {
		t.Error("cookie should not be Secure when SecureCookies is false")
	}
}

// An unknown address and a wrong password must be indistinguishable, or the
// form becomes an account-enumeration oracle.
func TestAuthHandler_Login_FailuresAreIndistinguishable(t *testing.T) {
	database := testDB(t)
	accountUser(t, database, "login-enum@example.com", "LoginEnum")

	var messages []string
	for _, tc := range []struct{ addr, password string }{
		{"login-enum@example.com", "wrong-password"},
		{"no-such-user@example.com", testPassword},
	} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl}
		rec := httptest.NewRecorder()

		h.Login(rec, loginRequest(tc.addr, tc.password))

		if c := sessionCookie(rec); c != nil {
			t.Fatalf("%s: a failed login must not set a session", tc.addr)
		}
		data := loginError(t, tmpl)
		msg, _ := data["Error"].(string)
		if msg == "" {
			t.Fatalf("%s: expected an error message", tc.addr)
		}
		messages = append(messages, msg)
	}
	if messages[0] != messages[1] {
		t.Errorf("wrong password says %q but unknown user says %q; these must match",
			messages[0], messages[1])
	}
}

// Each rejected password advances the lockout counter, and the threshold
// attempt locks the account. This is the flow whose RETURNING clause used to
// error on every attempt below the threshold.
func TestAuthHandler_Login_WrongPasswordDrivesLockout(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "login-lock@example.com", "LoginLock")
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}}

	for i := 1; i <= db.AuthLockoutThreshold; i++ {
		h.Tmpl = &mockTemplate{}
		rec := httptest.NewRecorder()
		h.Login(rec, loginRequest("login-lock@example.com", "wrong-password"))
		if rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: status = %d, want the form re-rendered", i, rec.Code)
		}

		got, err := db.GetUserByID(ctx, database, u.ID)
		if err != nil {
			t.Fatalf("GetUserByID: %v", err)
		}
		if got.FailedLoginAttempts != i {
			t.Errorf("after attempt %d, failed_login_attempts = %d", i, got.FailedLoginAttempts)
		}
		wantLocked := i >= db.AuthLockoutThreshold
		if locked := got.LockedUntil != nil; locked != wantLocked {
			t.Errorf("after attempt %d, locked = %v, want %v", i, locked, wantLocked)
		}
	}
}

// The security property that matters: once locked, even the correct password
// does not get you in, and the refusal looks like any other failure.
func TestAuthHandler_Login_LockedAccountRefusesCorrectPassword(t *testing.T) {
	database := testDB(t)
	accountUser(t, database, "login-locked@example.com", "LoginLocked")
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}}

	for i := 0; i < db.AuthLockoutThreshold; i++ {
		h.Tmpl = &mockTemplate{}
		h.Login(httptest.NewRecorder(), loginRequest("login-locked@example.com", "wrong-password"))
	}

	tmpl := &mockTemplate{}
	h.Tmpl = tmpl
	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-locked@example.com", testPassword))

	if c := sessionCookie(rec); c != nil {
		t.Fatal("a locked account must not be opened by the correct password")
	}
	data := loginError(t, tmpl)
	if data["Error"] != "Invalid email or password." {
		t.Errorf("Error = %v; a lock must not be disclosed", data["Error"])
	}
}

// A successful login clears the counter, so yesterday's typos cannot combine
// with today's to lock someone out.
func TestAuthHandler_Login_SuccessClearsFailureCounter(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "login-clear@example.com", "LoginClear")
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}}

	for i := 0; i < db.AuthLockoutThreshold-1; i++ {
		h.Tmpl = &mockTemplate{}
		h.Login(httptest.NewRecorder(), loginRequest("login-clear@example.com", "wrong-password"))
	}
	before, err := db.GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if before.FailedLoginAttempts == 0 {
		t.Fatal("expected some recorded failures before the successful login")
	}

	h.Tmpl = &mockTemplate{}
	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-clear@example.com", testPassword))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}

	after, err := db.GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if after.FailedLoginAttempts != 0 {
		t.Errorf("failed_login_attempts = %d after a successful login, want 0", after.FailedLoginAttempts)
	}
}

// With SMTP configured, an unverified account is refused — but with a specific
// message and the address echoed back, so the page can offer a resend link.
func TestAuthHandler_Login_UnverifiedBlockedWhenSMTPEnabled(t *testing.T) {
	database := testDB(t)
	accountUser(t, database, "login-unverified@example.com", "LoginUnverified")
	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl, Email: smtpSender()}

	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-unverified@example.com", testPassword))

	if c := sessionCookie(rec); c != nil {
		t.Fatal("an unverified account must not get a session while SMTP is on")
	}
	data := loginError(t, tmpl)
	if !strings.Contains(data["Error"].(string), "verify your email") {
		t.Errorf("Error = %v, want the verification message", data["Error"])
	}
	if data["UnverifiedEmail"] != "login-unverified@example.com" {
		t.Errorf("UnverifiedEmail = %v; the resend form needs the address", data["UnverifiedEmail"])
	}
}

// With no SMTP configured there is no way to deliver a verification link, so
// gating on verification would lock every user out permanently.
func TestAuthHandler_Login_UnverifiedAllowedWhenSMTPDisabled(t *testing.T) {
	database := testDB(t)
	u := accountUser(t, database, "login-nosmtp@example.com", "LoginNoSMTP")
	if u.EmailVerified() {
		t.Fatal("precondition: user should be unverified")
	}
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, Email: nil}

	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-nosmtp@example.com", testPassword))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303: without SMTP, verification cannot be required", rec.Code)
	}
	if sessionCookie(rec) == nil {
		t.Error("expected a session cookie")
	}
}

// A verified account logs in normally even with SMTP on.
func TestAuthHandler_Login_VerifiedPassesSMTPGate(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "login-verified@example.com", "LoginVerified")
	if err := db.MarkUserEmailVerified(ctx, database, u.ID); err != nil {
		t.Fatalf("MarkUserEmailVerified: %v", err)
	}
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, Email: smtpSender()}

	rec := httptest.NewRecorder()
	h.Login(rec, loginRequest("login-verified@example.com", testPassword))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if sessionCookie(rec) == nil {
		t.Error("expected a session cookie")
	}
}
