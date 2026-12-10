//go:build integration

package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dstathis/openswiss/internal/auth"
	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/email"
)

// deadSMTP is configured but unreachable: smtpEnabled() is true, so the
// delivery paths run, and the send fails fast on a closed port. Every caller
// treats delivery as best-effort, which is exactly what this pins down.
func deadSMTP() *email.Sender {
	return &email.Sender{Config: email.Config{Host: "127.0.0.1", Port: "1", From: "noreply@test"}}
}

func formPost(target, body string) *http.Request {
	req := httptest.NewRequest("POST", target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func renderCall(t *testing.T, tmpl *mockTemplate, wantTemplate string) map[string]interface{} {
	t.Helper()
	if len(tmpl.calls) != 1 {
		t.Fatalf("expected 1 template call, got %d", len(tmpl.calls))
	}
	if tmpl.calls[0].Name != wantTemplate {
		t.Fatalf("rendered %q, want %q", tmpl.calls[0].Name, wantTemplate)
	}
	data, ok := tmpl.calls[0].Data.(map[string]interface{})
	if !ok {
		t.Fatalf("template data is %T, want map", tmpl.calls[0].Data)
	}
	return data
}

func countRows(t *testing.T, database *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := database.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// Password reset request

// Whether or not the address exists, the response must be identical, or the
// form leaks which emails have accounts.
func TestAuthHandler_ForgotPassword_SameAnswerForUnknownAddress(t *testing.T) {
	database := testDB(t)
	accountUser(t, database, "forgot-known@example.com", "ForgotKnown")

	var messages []string
	for _, addr := range []string{"forgot-known@example.com", "forgot-nobody@example.com"} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl, Email: deadSMTP(), BaseURL: "https://openswiss.test"}
		rec := httptest.NewRecorder()

		h.ForgotPassword(rec, formPost("/forgot-password", "email="+url.QueryEscape(addr)))

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want the page re-rendered", addr, rec.Code)
		}
		data := renderCall(t, tmpl, "forgot_password.html")
		msg, _ := data["Success"].(string)
		if msg == "" {
			t.Fatalf("%s: expected a Success message", addr)
		}
		messages = append(messages, msg)

		// The post-submit render must not offer the form again, nor claim
		// reset is unavailable: ShowForm is deliberately absent.
		if _, present := data["ShowForm"]; present {
			t.Errorf("%s: ShowForm must stay unset after a submit", addr)
		}
	}
	if messages[0] != messages[1] {
		t.Errorf("known address says %q, unknown says %q; these must match", messages[0], messages[1])
	}
}

// A real address gets a reset row, even though the notification itself fails.
func TestAuthHandler_ForgotPassword_CreatesResetForKnownAddress(t *testing.T) {
	database := testDB(t)
	u := accountUser(t, database, "forgot-row@example.com", "ForgotRow")
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, Email: deadSMTP(), BaseURL: "https://openswiss.test"}

	rec := httptest.NewRecorder()
	h.ForgotPassword(rec, formPost("/forgot-password", "email=forgot-row@example.com"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if n := countRows(t, database, `SELECT count(*) FROM password_resets WHERE user_id = $1`, u.ID); n != 1 {
		t.Errorf("password_resets rows = %d, want 1", n)
	}
}

func TestAuthHandler_ForgotPassword_UnknownAddressCreatesNothing(t *testing.T) {
	database := testDB(t)
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, Email: deadSMTP(), BaseURL: "https://openswiss.test"}

	rec := httptest.NewRecorder()
	h.ForgotPassword(rec, formPost("/forgot-password", "email=ghost@example.com"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if n := countRows(t, database, `SELECT count(*) FROM password_resets`); n != 0 {
		t.Errorf("password_resets rows = %d, want 0", n)
	}
}

// Reset link

func TestAuthHandler_ResetPasswordPage_TokenStates(t *testing.T) {
	database := testDB(t)
	u := accountUser(t, database, "resetpage@example.com", "ResetPage")
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	if err := db.CreatePasswordReset(context.Background(), database, u.ID, hash, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreatePasswordReset: %v", err)
	}

	// No token at all: bounce back to the request form.
	noToken := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: noToken}
	rec := httptest.NewRecorder()
	h.ResetPasswordPage(rec, httptest.NewRequest("GET", "/reset-password", nil))
	if rec.Code != http.StatusSeeOther {
		t.Errorf("missing token: status = %d, want 303", rec.Code)
	}

	// Unknown token: render the error, and do not hand back a usable token.
	badTmpl := &mockTemplate{}
	h = &AuthHandler{DB: database, Tmpl: badTmpl}
	h.ResetPasswordPage(httptest.NewRecorder(),
		httptest.NewRequest("GET", "/reset-password?token=not-a-real-token", nil))
	data := renderCall(t, badTmpl, "reset_password.html")
	if !strings.Contains(data["Error"].(string), "Invalid or expired") {
		t.Errorf("Error = %v, want the invalid-link message", data["Error"])
	}
	if data["Token"] != nil {
		t.Errorf("Token = %v, want none for a rejected link", data["Token"])
	}

	// Valid token: pass it through to the form.
	okTmpl := &mockTemplate{}
	h = &AuthHandler{DB: database, Tmpl: okTmpl}
	h.ResetPasswordPage(httptest.NewRecorder(),
		httptest.NewRequest("GET", "/reset-password?token="+raw, nil))
	data = renderCall(t, okTmpl, "reset_password.html")
	if data["Token"] != raw {
		t.Errorf("Token = %v, want the raw token echoed into the form", data["Token"])
	}
	if data["Error"] != nil {
		t.Errorf("unexpected Error = %v", data["Error"])
	}
}

// The whole point of the flow: the password actually changes, and the token is
// single-use.
func TestAuthHandler_ResetPassword_ChangesPasswordAndConsumesToken(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "reset-ok@example.com", "ResetOK")
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	if err := db.CreatePasswordReset(ctx, database, u.ID, hash, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreatePasswordReset: %v", err)
	}

	const newPassword = "a-brand-new-password"
	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl}
	rec := httptest.NewRecorder()
	h.ResetPassword(rec, formPost("/reset-password",
		"token="+raw+"&password="+newPassword+"&confirm_password="+newPassword))

	data := renderCall(t, tmpl, "login.html")
	if data["Success"] == nil {
		t.Fatalf("expected a success message, got %+v", data)
	}

	after, err := db.GetUserByEmail(ctx, database, "reset-ok@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if !auth.CheckPassword(after.PasswordHash, newPassword) {
		t.Error("the new password does not authenticate")
	}
	if auth.CheckPassword(after.PasswordHash, testPassword) {
		t.Error("the old password still authenticates")
	}

	// Single use: the same link must not work twice.
	secondTmpl := &mockTemplate{}
	h.Tmpl = secondTmpl
	h.ResetPassword(httptest.NewRecorder(), formPost("/reset-password",
		"token="+raw+"&password=another-password&confirm_password=another-password"))
	second := renderCall(t, secondTmpl, "reset_password.html")
	if second["Error"] == nil || !strings.Contains(second["Error"].(string), "Invalid or expired") {
		t.Errorf("reusing a consumed token should be refused, got %+v", second)
	}
}

func TestAuthHandler_ResetPassword_Validation(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "reset-val@example.com", "ResetVal")
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	if err := db.CreatePasswordReset(ctx, database, u.ID, hash, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreatePasswordReset: %v", err)
	}
	expiredRaw, expiredHash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	other := accountUser(t, database, "reset-exp@example.com", "ResetExp")
	if err := db.CreatePasswordReset(ctx, database, other.ID, expiredHash, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("CreatePasswordReset expired: %v", err)
	}

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"no token", "password=longenough1&confirm_password=longenough1", "All fields are required."},
		{"no password", "token=" + raw, "All fields are required."},
		{"too short", "token=" + raw + "&password=short&confirm_password=short", "Password must be at least 8 characters."},
		{"mismatch", "token=" + raw + "&password=longenough1&confirm_password=longenough2", "Passwords do not match."},
		{"expired token", "token=" + expiredRaw + "&password=longenough1&confirm_password=longenough1", "Invalid or expired reset link. Please request a new one."},
	} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl}
		h.ResetPassword(httptest.NewRecorder(), formPost("/reset-password", tc.body))

		data := renderCall(t, tmpl, "reset_password.html")
		if data["Error"] != tc.want {
			t.Errorf("%s: Error = %v, want %q", tc.name, data["Error"], tc.want)
		}
	}

	// None of the rejected attempts may have changed the password.
	after, err := db.GetUserByEmail(ctx, database, "reset-val@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if !auth.CheckPassword(after.PasswordHash, testPassword) {
		t.Error("a rejected reset changed the password anyway")
	}
}

// Verification resend

func TestAuthHandler_ResendVerification_RequiresSMTP(t *testing.T) {
	database := testDB(t)
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, Email: nil}

	rec := httptest.NewRecorder()
	h.ResendVerification(rec, formPost("/resend-verification", "email=whoever@example.com"))

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 when SMTP is not configured", rec.Code)
	}
}

// An unverified account gets a fresh token; the reply is the same either way
// so the form cannot be used to probe which addresses are registered.
func TestAuthHandler_ResendVerification_IssuesTokenForUnverified(t *testing.T) {
	database := testDB(t)
	u := accountUser(t, database, "resend-unverified@example.com", "ResendUnverified")
	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl, Email: deadSMTP(), BaseURL: "https://openswiss.test"}

	rec := httptest.NewRecorder()
	h.ResendVerification(rec, formPost("/resend-verification", "email=resend-unverified@example.com"))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if data := renderCall(t, tmpl, "verify_email.html"); data["Success"] == nil {
		t.Errorf("expected a Success message, got %+v", data)
	}
	if n := countRows(t, database, `SELECT count(*) FROM email_verifications WHERE user_id = $1`, u.ID); n != 1 {
		t.Errorf("email_verifications rows = %d, want 1", n)
	}
}

// An already-verified address and an unknown one both get the same answer and
// neither mints a token.
func TestAuthHandler_ResendVerification_NoTokenForVerifiedOrUnknown(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	verified := accountUser(t, database, "resend-verified@example.com", "ResendVerified")
	if err := db.MarkUserEmailVerified(ctx, database, verified.ID); err != nil {
		t.Fatalf("MarkUserEmailVerified: %v", err)
	}

	var messages []string
	for _, addr := range []string{"resend-verified@example.com", "resend-ghost@example.com"} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl, Email: deadSMTP(), BaseURL: "https://openswiss.test"}
		rec := httptest.NewRecorder()

		h.ResendVerification(rec, formPost("/resend-verification", "email="+url.QueryEscape(addr)))

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", addr, rec.Code)
		}
		data := renderCall(t, tmpl, "verify_email.html")
		msg, _ := data["Success"].(string)
		if msg == "" {
			t.Fatalf("%s: expected a Success message", addr)
		}
		messages = append(messages, msg)
	}
	if messages[0] != messages[1] {
		t.Errorf("verified address says %q, unknown says %q; these must match", messages[0], messages[1])
	}
	if n := countRows(t, database, `SELECT count(*) FROM email_verifications`); n != 0 {
		t.Errorf("email_verifications rows = %d, want 0", n)
	}
}

// Registration

// With SMTP on, registration stops at "check your email": no session is
// handed out until the link is clicked, and a verification token is minted.
func TestAuthHandler_Register_WithSMTPWaitsForVerification(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl, Email: deadSMTP(), BaseURL: "https://openswiss.test"}

	rec := httptest.NewRecorder()
	h.Register(rec, formPost("/register",
		"email=reg-smtp@example.com&display_name=RegSMTP&password=longenough1&confirm_password=longenough1"))

	data := renderCall(t, tmpl, "check_email.html")
	if data["Email"] != "reg-smtp@example.com" {
		t.Errorf("Email = %v, want the address echoed back", data["Email"])
	}
	if sessionCookie(rec) != nil {
		t.Error("no session may be issued before the email is verified")
	}

	u, err := db.GetUserByEmail(ctx, database, "reg-smtp@example.com")
	if err != nil {
		t.Fatalf("user was not created: %v", err)
	}
	if u.EmailVerified() {
		t.Error("the account must start unverified when SMTP is configured")
	}
	if n := countRows(t, database, `SELECT count(*) FROM email_verifications WHERE user_id = $1`, u.ID); n != 1 {
		t.Errorf("email_verifications rows = %d, want 1", n)
	}
}

// Without SMTP there is no way to deliver a link, so registration auto-verifies
// and logs the user straight in. Removing that would make the app unusable on
// an install with no mail server.
func TestAuthHandler_Register_WithoutSMTPAutoVerifiesAndLogsIn(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	h := &AuthHandler{DB: database, Tmpl: &mockTemplate{}, Email: nil}

	rec := httptest.NewRecorder()
	h.Register(rec, formPost("/register",
		"email=reg-nosmtp@example.com&display_name=RegNoSMTP&password=longenough1&confirm_password=longenough1"))

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/dashboard" {
		t.Errorf("redirect = %q, want /dashboard", loc)
	}
	if sessionCookie(rec) == nil {
		t.Error("expected an auto-login session cookie")
	}

	u, err := db.GetUserByEmail(ctx, database, "reg-nosmtp@example.com")
	if err != nil {
		t.Fatalf("user was not created: %v", err)
	}
	if !u.EmailVerified() {
		t.Error("the account should be auto-verified when SMTP is unavailable")
	}
}

func TestAuthHandler_Register_RejectsBadInputAndDuplicates(t *testing.T) {
	database := testDB(t)
	accountUser(t, database, "taken@example.com", "TakenName")

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"all blank", "", "All fields are required."},
		{"no password", "email=a@example.com&display_name=Aaa", "All fields are required."},
		{"duplicate email", "email=taken@example.com&display_name=Fresh&password=longenough1&confirm_password=longenough1", "Email or display name already taken."},
		{"duplicate display name", "email=fresh@example.com&display_name=TakenName&password=longenough1&confirm_password=longenough1", "Email or display name already taken."},
	} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl}
		h.Register(httptest.NewRecorder(), formPost("/register", tc.body))

		data := renderCall(t, tmpl, "register.html")
		if data["Error"] != tc.want {
			t.Errorf("%s: Error = %v, want %q", tc.name, data["Error"], tc.want)
		}
	}

	// Malformed input is rejected with *some* message; the exact wording comes
	// from internal/validate, which has its own tests.
	for _, tc := range []struct{ name, body string }{
		{"bad email", "email=not-an-email&display_name=Fine&password=longenough1&confirm_password=longenough1"},
		{"short password", "email=ok@example.com&display_name=Fine&password=short&confirm_password=short"},
		{"password mismatch", "email=ok@example.com&display_name=Fine&password=longenough1&confirm_password=longenough2"},
	} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl}
		h.Register(httptest.NewRecorder(), formPost("/register", tc.body))

		data := renderCall(t, tmpl, "register.html")
		if data["Error"] == nil || data["Error"] == "" {
			t.Errorf("%s: expected a validation error", tc.name)
		}
	}

	if n := countRows(t, database, `SELECT count(*) FROM users`); n != 1 {
		t.Errorf("users = %d, want only the pre-existing fixture", n)
	}
}

// Email verification

func TestAuthHandler_VerifyEmail_ConfirmsSignup(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "verify-signup@example.com", "VerifySignup")
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	if err := db.CreateEmailVerification(ctx, database, u.ID, hash, time.Now().Add(time.Hour), nil); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}

	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl}
	h.VerifyEmail(httptest.NewRecorder(), httptest.NewRequest("GET", "/verify-email?token="+raw, nil))

	data := renderCall(t, tmpl, "verify_email.html")
	if data["Success"] == nil {
		t.Fatalf("expected a success message, got %+v", data)
	}

	after, err := db.GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if !after.EmailVerified() {
		t.Error("the account should be verified after consuming the token")
	}
	// Single use.
	if n := countRows(t, database, `SELECT count(*) FROM email_verifications WHERE user_id = $1`, u.ID); n != 0 {
		t.Errorf("email_verifications rows = %d, want the token consumed", n)
	}
}

// A verification carrying new_email is an address change: consuming it is what
// moves the account to the new address.
func TestAuthHandler_VerifyEmail_AppliesPendingAddressChange(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "change-old@example.com", "ChangeOld")
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	newAddr := "change-new@example.com"
	if err := db.CreateEmailVerification(ctx, database, u.ID, hash, time.Now().Add(time.Hour), &newAddr); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}

	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl}
	h.VerifyEmail(httptest.NewRecorder(), httptest.NewRequest("GET", "/verify-email?token="+raw, nil))

	if data := renderCall(t, tmpl, "verify_email.html"); data["Success"] == nil {
		t.Fatalf("expected a success message, got %+v", data)
	}
	after, err := db.GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if after.Email != newAddr {
		t.Errorf("email = %q, want %q", after.Email, newAddr)
	}
}

// If somebody else claims the address while the link is in flight, the change
// has to fail loudly rather than collide.
func TestAuthHandler_VerifyEmail_AddressTakenInFlight(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "race-old@example.com", "RaceOld")
	contested := "race-contested@example.com"
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	if err := db.CreateEmailVerification(ctx, database, u.ID, hash, time.Now().Add(time.Hour), &contested); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}
	// Someone else registers the address first.
	accountUser(t, database, contested, "RaceWinner")

	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl}
	h.VerifyEmail(httptest.NewRecorder(), httptest.NewRequest("GET", "/verify-email?token="+raw, nil))

	data := renderCall(t, tmpl, "verify_email.html")
	if data["Error"] == nil || !strings.Contains(data["Error"].(string), "now in use") {
		t.Errorf("Error = %v, want the address-taken message", data["Error"])
	}
	after, err := db.GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if after.Email != "race-old@example.com" {
		t.Errorf("email = %q, want the original address kept", after.Email)
	}
}

func TestAuthHandler_VerifyEmail_BadTokens(t *testing.T) {
	database := testDB(t)

	for _, tc := range []struct {
		name       string
		target     string
		wantText   string
		wantResend bool
	}{
		{"missing token", "/verify-email", "Missing verification token.", false},
		{"unknown token", "/verify-email?token=nope", "Invalid or expired verification link", true},
	} {
		tmpl := &mockTemplate{}
		h := &AuthHandler{DB: database, Tmpl: tmpl}
		h.VerifyEmail(httptest.NewRecorder(), httptest.NewRequest("GET", tc.target, nil))

		data := renderCall(t, tmpl, "verify_email.html")
		msg, _ := data["Error"].(string)
		if !strings.Contains(msg, tc.wantText) {
			t.Errorf("%s: Error = %q, want it to mention %q", tc.name, msg, tc.wantText)
		}
		// Only a genuinely expired/unknown link offers the resend form.
		if got := data["ShowResend"] == true; got != tc.wantResend {
			t.Errorf("%s: ShowResend = %v, want %v", tc.name, data["ShowResend"], tc.wantResend)
		}
	}
}

// An expired verification link is refused and leaves the account unverified.
func TestAuthHandler_VerifyEmail_ExpiredToken(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	u := accountUser(t, database, "verify-expired@example.com", "VerifyExpired")
	raw, hash, err := auth.GenerateResetToken()
	if err != nil {
		t.Fatalf("GenerateResetToken: %v", err)
	}
	if err := db.CreateEmailVerification(ctx, database, u.ID, hash, time.Now().Add(-time.Minute), nil); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}

	tmpl := &mockTemplate{}
	h := &AuthHandler{DB: database, Tmpl: tmpl}
	h.VerifyEmail(httptest.NewRecorder(), httptest.NewRequest("GET", "/verify-email?token="+raw, nil))

	data := renderCall(t, tmpl, "verify_email.html")
	if data["Error"] == nil {
		t.Fatalf("an expired link must be refused, got %+v", data)
	}
	after, err := db.GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if after.EmailVerified() {
		t.Error("an expired link must not verify the account")
	}
}
