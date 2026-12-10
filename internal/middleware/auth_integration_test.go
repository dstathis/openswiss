//go:build integration

package middleware

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dstathis/openswiss/internal/auth"
	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/openswiss/internal/testsupport"
)

// testDB is a shim over testsupport.DB; the setup is shared across suites.
// Note the previous local copy did not clean round_timers or tournament_staff;
// the shared helper does.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	return testsupport.DB(t)
}

func TestSessionAuth_NoCookie(t *testing.T) {
	database := testDB(t)
	called := false
	handler := SessionAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !called {
		t.Error("handler should be called")
	}
}

func TestSessionAuth_ValidSession(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	user, _ := db.CreateUser(ctx, database, "u@example.com", "U", "hash")
	token, _ := auth.GenerateSessionToken()
	if err := db.CreateSession(ctx, database, token, user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create session: %v", err)
	}

	var got int64
	handler := SessionAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			got = u.ID
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: token})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got != user.ID {
		t.Errorf("expected user.ID %d in context, got %d", user.ID, got)
	}
}

func TestSessionAuth_BadToken(t *testing.T) {
	database := testDB(t)
	handler := SessionAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user for bad token, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "nonexistent-token"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestSessionAuth_ExpiredSession(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	user, _ := db.CreateUser(ctx, database, "u@example.com", "U", "hash")
	token, _ := auth.GenerateSessionToken()
	if err := db.CreateSession(ctx, database, token, user.ID, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("create expired session: %v", err)
	}

	handler := SessionAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user for expired session, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: token})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestAPIKeyAuth_NoHeader(t *testing.T) {
	database := testDB(t)
	called := false
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if !called {
		t.Error("handler should be called")
	}
}

func TestAPIKeyAuth_NotBearer(t *testing.T) {
	database := testDB(t)
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Basic abc123")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestAPIKeyAuth_TokenTooShort(t *testing.T) {
	database := testDB(t)
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer short")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestAPIKeyAuth_UnknownPrefix(t *testing.T) {
	database := testDB(t)
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer os_aaaaaaaaaa_doesnotexist1234567890123456789012345678901234567890")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestAPIKeyAuth_ValidKey(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	user, _ := db.CreateUser(ctx, database, "u@example.com", "U", "hash")
	full, prefix, _ := auth.GenerateAPIKey()
	hash, _ := auth.HashAPIKey(full)
	if _, err := db.CreateAPIKey(ctx, database, user.ID, hash, prefix, "Test", nil); err != nil {
		t.Fatalf("create key: %v", err)
	}

	var got int64
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			got = u.ID
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+full)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got != user.ID {
		t.Errorf("expected user.ID %d, got %d", user.ID, got)
	}
}

func TestAPIKeyAuth_BadKeyMatchingPrefix(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	user, _ := db.CreateUser(ctx, database, "u@example.com", "U", "hash")
	full, prefix, _ := auth.GenerateAPIKey()
	hash, _ := auth.HashAPIKey(full)
	if _, err := db.CreateAPIKey(ctx, database, user.ID, hash, prefix, "Test", nil); err != nil {
		t.Fatalf("create key: %v", err)
	}

	// Same prefix but wrong full key
	wrong := prefix + "_doesnotmatch1234567890123456789012345678901234567890123456"
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			t.Errorf("expected no user for invalid key, got %+v", u)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+wrong)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
}

func TestAPIKeyAuth_SkipsIfUserAlreadySet(t *testing.T) {
	database := testDB(t)
	// SessionAuth populated the user; APIKeyAuth should pass through unchanged.
	preUser := &models.User{ID: 7, Email: "pre@example.com"}
	var got int64
	handler := APIKeyAuth(database)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := GetUser(r.Context()); u != nil {
			got = u.ID
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer os_anything_at_all_should_be_ignored_here_when_user_already_set_x")
	ctx := context.WithValue(req.Context(), UserContextKey, preUser)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if got != 7 {
		t.Errorf("expected pre-set user id 7, got %d", got)
	}
}

// AuthorizeTournament is the gate in front of every per-tournament mutation,
// so each tier boundary is worth pinning down. Judge < CoOrganizer < Admin.
func TestAuthorizeTournament_TierBoundaries(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	owner, err := db.CreateUser(ctx, database, "at-owner@example.com", "ATOwner", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	tourn := &models.Tournament{
		Name: "Authz " + t.Name(), MaxPlayers: 16,
		PointsWin: 3, PointsDraw: 1, PointsLoss: 0,
		Status: models.TournamentStatusRegistrationOpen, OrganizerID: owner.ID,
	}
	if err := db.CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}

	staffUser := func(name string, tier models.TournamentTier) *models.User {
		u, err := db.CreateUser(ctx, database, name+"@example.com", name, "hash")
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if tier != "" {
			s := &models.TournamentStaff{TournamentID: tourn.ID, UserID: u.ID, Tier: tier}
			if err := db.AddTournamentStaff(ctx, database, s); err != nil {
				t.Fatalf("add staff %s: %v", name, err)
			}
		}
		return u
	}

	judge := staffUser("at-judge", models.TierJudge)
	coOrg := staffUser("at-coorg", models.TierCoOrganizer)
	admin := staffUser("at-admin", models.TierAdmin)
	nobody := staffUser("at-nobody", "")
	globalAdmin, err := db.CreateUser(ctx, database, "at-global@example.com", "ATGlobal", "hash")
	if err != nil {
		t.Fatalf("create global admin: %v", err)
	}
	if err := db.UpdateUserRoles(ctx, database, globalAdmin.ID, []string{models.RoleAdmin}); err != nil {
		t.Fatalf("promote global admin: %v", err)
	}
	globalAdmin.Roles = []string{models.RoleAdmin}

	cases := []struct {
		user  *models.User
		who   string
		min   models.TournamentTier
		allow bool
	}{
		{judge, "judge", models.TierJudge, true},
		{judge, "judge", models.TierCoOrganizer, false},
		{judge, "judge", models.TierAdmin, false},
		{coOrg, "co-organizer", models.TierJudge, true},
		{coOrg, "co-organizer", models.TierCoOrganizer, true},
		{coOrg, "co-organizer", models.TierAdmin, false},
		{admin, "tournament admin", models.TierJudge, true},
		{admin, "tournament admin", models.TierAdmin, true},
		{nobody, "non-staff", models.TierJudge, false},
		{nil, "anonymous", models.TierJudge, false},
		// A global admin outranks the staff table it never appears in.
		{globalAdmin, "global admin", models.TierAdmin, true},
	}

	for _, tc := range cases {
		req := httptest.NewRequest("POST", "/tournaments/1/next-round", nil)
		if tc.user != nil {
			req = req.WithContext(context.WithValue(req.Context(), UserContextKey, tc.user))
		}
		rec := httptest.NewRecorder()

		got := AuthorizeTournament(rec, req, database, tourn.ID, tc.min)

		if got != tc.allow {
			t.Errorf("%s with min=%s: allowed=%v, want %v", tc.who, tc.min, got, tc.allow)
		}
		if !tc.allow && rec.Code != http.StatusForbidden {
			t.Errorf("%s with min=%s: status = %d, want 403", tc.who, tc.min, rec.Code)
		}
	}
}

// A denial has to speak the caller's dialect: JSON under /api/, plain text for
// the web UI. Handing a browser a JSON blob (or an API client an HTML error)
// is how clients end up unable to report the real reason.
func TestAuthorizeTournament_DenialResponseShape(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	owner, err := db.CreateUser(ctx, database, "shape-owner@example.com", "ShapeOwner", "hash")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	tourn := &models.Tournament{
		Name: "Shape " + t.Name(), MaxPlayers: 16,
		PointsWin: 3, PointsDraw: 1, PointsLoss: 0,
		Status: models.TournamentStatusRegistrationOpen, OrganizerID: owner.ID,
	}
	if err := db.CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}
	outsider, err := db.CreateUser(ctx, database, "shape-out@example.com", "ShapeOut", "hash")
	if err != nil {
		t.Fatalf("create outsider: %v", err)
	}

	for _, tc := range []struct {
		path        string
		wantJSON    bool
		wantInBody  string
		contentType string
	}{
		{"/api/tournaments/1/rounds", true, `{"error":"forbidden"}`, "application/json"},
		{"/tournaments/1/manage", false, "Forbidden", ""},
	} {
		req := httptest.NewRequest("POST", tc.path, nil)
		req = req.WithContext(context.WithValue(req.Context(), UserContextKey, outsider))
		rec := httptest.NewRecorder()

		if AuthorizeTournament(rec, req, database, tourn.ID, models.TierJudge) {
			t.Fatalf("%s: outsider should be denied", tc.path)
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403", tc.path, rec.Code)
		}
		if body := rec.Body.String(); !strings.Contains(body, tc.wantInBody) {
			t.Errorf("%s: body = %q, want it to contain %q", tc.path, body, tc.wantInBody)
		}
		if tc.wantJSON {
			if ct := rec.Header().Get("Content-Type"); ct != tc.contentType {
				t.Errorf("%s: Content-Type = %q, want %q", tc.path, ct, tc.contentType)
			}
		}
	}
}

// A database failure must deny rather than fall through. If a broken query
// returned "authorized" the tier check would be bypassed entirely.
func TestAuthorizeTournament_DatabaseErrorDenies(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	user, err := db.CreateUser(ctx, database, "dberr@example.com", "DBErr", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	// Closing the pool is the cheapest honest way to make the tier lookup fail.
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	req := httptest.NewRequest("POST", "/tournaments/1/manage", nil)
	req = req.WithContext(context.WithValue(req.Context(), UserContextKey, user))
	rec := httptest.NewRecorder()

	if AuthorizeTournament(rec, req, database, 1, models.TierJudge) {
		t.Error("a failed tier lookup must not authorize the request")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}
