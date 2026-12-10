//go:build integration

package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/email"
	"github.com/dstathis/openswiss/internal/handlers"
	"github.com/dstathis/openswiss/internal/testsupport"
	"github.com/go-chi/chi/v5"
)

// testRouter builds the real router against the test database. Rate limits are
// set high so a test that walks many routes does not trip the limiter.
func testRouter(t *testing.T, database *sql.DB) http.Handler {
	t.Helper()
	tmpl, err := loadTemplates(templateFS)
	if err != nil {
		t.Fatalf("loadTemplates: %v", err)
	}
	var renderer handlers.TemplateRenderer = &namedTemplate{root: tmpl}
	router, err := buildRouter(database, renderer, &email.Sender{}, serverConfig{
		secureCookies: false,
		baseURL:       "http://openswiss.test",
		rateLimit:     10_000,
		authRateLimit: 10_000,
	})
	if err != nil {
		t.Fatalf("buildRouter: %v", err)
	}
	return router
}

// The route table is the one part of the app with no other test: a route that
// is never registered, or one accidentally moved out of its auth group, is
// invisible until someone hits it in production.
//
// This asserts the full inventory. Adding or removing a route is expected to
// fail this test — update the list in the same commit, which makes the change
// visible in review.
func TestBuildRouter_RouteInventory(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	chiRouter, ok := router.(chi.Routes)
	if !ok {
		t.Fatalf("router is %T, which cannot be walked", router)
	}

	var got []string
	err := chi.Walk(chiRouter, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// r.Handle registers the static file server for every HTTP method,
		// which would add nine near-identical lines here. It is asserted
		// separately in TestBuildRouter_ServesEmbeddedStatic.
		if route == "/static/*" {
			return nil
		}
		got = append(got, method+" "+route)
		return nil
	})
	if err != nil {
		t.Fatalf("walk routes: %v", err)
	}
	sort.Strings(got)

	want := []string{
		"DELETE /api/v1/tournaments/{id}",
		"DELETE /api/v1/tournaments/{id}/players/me",
		"DELETE /api/v1/tournaments/{id}/round-timer",
		"DELETE /api/v1/tournaments/{id}/staff/{userID}",
		"DELETE /api/v1/users/me/api-keys/{id}",
		"GET /",
		"GET /account",
		"GET /admin/users",
		"GET /api/v1/admin/users",
		"GET /api/v1/players/{name}/head-to-head",
		"GET /api/v1/players/{name}/matches",
		"GET /api/v1/players/{name}/stats",
		"GET /api/v1/tournaments",
		"GET /api/v1/tournaments/{id}",
		"GET /api/v1/tournaments/{id}/players",
		"GET /api/v1/tournaments/{id}/players/me/decklist",
		"GET /api/v1/tournaments/{id}/players/{pid}/decklist",
		"GET /api/v1/tournaments/{id}/playoff",
		"GET /api/v1/tournaments/{id}/playoff/rounds/current",
		"GET /api/v1/tournaments/{id}/registrations/{regID}/decklist",
		"GET /api/v1/tournaments/{id}/round-timer",
		"GET /api/v1/tournaments/{id}/rounds",
		"GET /api/v1/tournaments/{id}/rounds/current",
		"GET /api/v1/tournaments/{id}/rounds/{round}",
		"GET /api/v1/tournaments/{id}/staff",
		"GET /api/v1/tournaments/{id}/staff/search",
		"GET /api/v1/tournaments/{id}/standings",
		"GET /api/v1/users/me",
		"GET /api/v1/users/me/api-keys",
		"GET /api/v1/users/me/stats",
		"GET /dashboard",
		"GET /forgot-password",
		"GET /healthz",
		"GET /login",
		"GET /metrics",
		"GET /players/{name}",
		"GET /readyz",
		"GET /register",
		"GET /reset-password",
		"GET /stats",
		"GET /tournaments",
		"GET /tournaments/new",
		"GET /tournaments/{id}",
		"GET /tournaments/{id}/decklist",
		"GET /tournaments/{id}/manage",
		"GET /tournaments/{id}/registrations/{regID}/decklist",
		"GET /tournaments/{id}/rounds/{round}/edit",
		"GET /tournaments/{id}/staff",
		"GET /verify-email",
		"PATCH /api/v1/admin/users/{id}",
		"PATCH /api/v1/tournaments/{id}",
		"PATCH /api/v1/tournaments/{id}/staff/{userID}",
		"PATCH /api/v1/users/me",
		"POST /account/api-keys",
		"POST /account/api-keys/{id}/delete",
		"POST /account/display-name",
		"POST /account/email",
		"POST /account/password",
		"POST /admin/users/{id}/role",
		"POST /api/v1/tournaments",
		"POST /api/v1/tournaments/{id}/finish",
		"POST /api/v1/tournaments/{id}/open-registration",
		"POST /api/v1/tournaments/{id}/players",
		"POST /api/v1/tournaments/{id}/players/add",
		"POST /api/v1/tournaments/{id}/players/{pid}/drop",
		"POST /api/v1/tournaments/{id}/playoff/rounds/current/results",
		"POST /api/v1/tournaments/{id}/playoff/rounds/next",
		"POST /api/v1/tournaments/{id}/playoff/rounds/{round}/results",
		"POST /api/v1/tournaments/{id}/playoff/start",
		"POST /api/v1/tournaments/{id}/round-timer",
		"POST /api/v1/tournaments/{id}/rounds/current/results",
		"POST /api/v1/tournaments/{id}/rounds/next",
		"POST /api/v1/tournaments/{id}/rounds/{round}/results",
		"POST /api/v1/tournaments/{id}/staff",
		"POST /api/v1/tournaments/{id}/start",
		"POST /api/v1/users/me/api-keys",
		"POST /forgot-password",
		"POST /login",
		"POST /logout",
		"POST /register",
		"POST /resend-verification",
		"POST /reset-password",
		"POST /tournaments/new",
		"POST /tournaments/preview-description",
		"POST /tournaments/{id}/add-player",
		"POST /tournaments/{id}/decklist",
		"POST /tournaments/{id}/delete",
		"POST /tournaments/{id}/drop",
		"POST /tournaments/{id}/drop-player",
		"POST /tournaments/{id}/edit",
		"POST /tournaments/{id}/finish",
		"POST /tournaments/{id}/next-playoff-round",
		"POST /tournaments/{id}/next-round",
		"POST /tournaments/{id}/open-registration",
		"POST /tournaments/{id}/playoff-results",
		"POST /tournaments/{id}/re-pair",
		"POST /tournaments/{id}/register",
		"POST /tournaments/{id}/registrations/{regID}/decklist",
		"POST /tournaments/{id}/results",
		"POST /tournaments/{id}/round-timer/clear",
		"POST /tournaments/{id}/round-timer/pause",
		"POST /tournaments/{id}/round-timer/resume",
		"POST /tournaments/{id}/round-timer/start",
		"POST /tournaments/{id}/rounds/{round}/edit",
		"POST /tournaments/{id}/staff",
		"POST /tournaments/{id}/staff/{userID}/remove",
		"POST /tournaments/{id}/staff/{userID}/tier",
		"POST /tournaments/{id}/start",
		"POST /tournaments/{id}/start-playoff",
		"POST /tournaments/{id}/unregister",
		"PUT /api/v1/tournaments/{id}/players/me/decklist",
		"PUT /api/v1/tournaments/{id}/playoff/rounds/{round}",
		"PUT /api/v1/tournaments/{id}/registrations/{regID}/decklist",
		"PUT /api/v1/tournaments/{id}/rounds/{round}",
	}

	// Compare as sets so the failure message names exactly what moved.
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet[w] = true
	}
	gotSet := map[string]bool{}
	for _, g := range got {
		gotSet[g] = true
	}
	for _, g := range got {
		if !wantSet[g] {
			t.Errorf("unexpected route registered: %s", g)
		}
	}
	for _, w := range want {
		if !gotSet[w] {
			t.Errorf("route is no longer registered: %s", w)
		}
	}
}

// Liveness says the process is up; readiness additionally says the database is
// reachable. An orchestrator restarts on the first and withholds traffic on
// the second, so they must not be the same check.
func TestBuildRouter_HealthAndReadiness(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	for _, path := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", path, rec.Code)
		}
		if body := strings.TrimSpace(rec.Body.String()); body != "ok" {
			t.Errorf("%s: body = %q, want %q", path, body, "ok")
		}
	}

	// With the database gone, liveness must still pass and readiness must fail.
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	live := httptest.NewRecorder()
	router.ServeHTTP(live, httptest.NewRequest("GET", "/healthz", nil))
	if live.Code != http.StatusOK {
		t.Errorf("/healthz with the database down: status = %d, want 200 (the process is still alive)", live.Code)
	}

	ready := httptest.NewRecorder()
	router.ServeHTTP(ready, httptest.NewRequest("GET", "/readyz", nil))
	if ready.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz with the database down: status = %d, want 503", ready.Code)
	}
}

// Anonymous requests to anything behind RequireAuth must be turned away. A 200
// here would mean the route escaped its auth group.
func TestBuildRouter_ProtectedWebRoutesRejectAnonymous(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	for _, path := range []string{
		"/dashboard",
		"/stats",
		"/account",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))

		if rec.Code == http.StatusOK {
			t.Errorf("%s: served 200 to an anonymous request", path)
		}
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s: 404 — the route is not registered at all", path)
		}
	}
}

// The admin API group sits behind RequireRole("admin"); anonymous callers get
// a 401/403 rather than data.
func TestBuildRouter_AdminAPIRejectsAnonymous(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/admin/users", nil))

	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 401 or 403; body=%s", rec.Code, rec.Body.String())
	}
}

// Public pages must stay reachable without a session.
func TestBuildRouter_PublicRoutesServeAnonymous(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	for _, path := range []string{
		"/",
		"/tournaments",
		"/login",
		"/register",
		"/forgot-password",
		"/metrics",
		"/api/v1/tournaments",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

// The embedded static files are served through the router, not from disk, so a
// missing embed directive would only show up as a broken page in production.
func TestBuildRouter_ServesEmbeddedStatic(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/static/style.css", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Error("stylesheet served empty")
	}
}

// State-changing web forms sit behind CSRFProtect, so a POST with no token is
// refused before it reaches the handler.
func TestBuildRouter_CSRFProtectsWebForms(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	req := httptest.NewRequest("POST", "/login", strings.NewReader("email=a@b.c&password=whatever"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403 for a POST with no CSRF token; body=%s", rec.Code, rec.Body.String())
	}
}

// Security headers come from middleware mounted at the top of the stack, so
// every response carries them — including error responses.
func TestBuildRouter_SecurityHeadersOnEveryResponse(t *testing.T) {
	database := testsupport.DB(t)
	router := testRouter(t, database)

	for _, path := range []string{"/", "/no-such-page"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))

		if got := rec.Header().Get("Content-Security-Policy"); got == "" {
			t.Errorf("%s: no Content-Security-Policy header", path)
		}
		if got := rec.Header().Get("X-Request-Id"); got == "" {
			t.Errorf("%s: no X-Request-Id header", path)
		}
	}
}
