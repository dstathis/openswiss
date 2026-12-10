//go:build integration

package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/email"
	"github.com/dstathis/openswiss/internal/models"
)

func TestStaffHandler_StaffPage_AdminOK(t *testing.T) {
	database := testDB(t)
	tmpl := &mockTemplate{}
	h := &StaffHandler{DB: database, Tmpl: tmpl}
	owner := mustCreateUser(t, database, "owner-staff-page@example.com", "OwnerStaffPage")
	tourn := mustCreateTournament(t, database, owner.ID, models.TournamentStatusScheduled)

	req := requestWithUser("GET", "/", "", owner, map[string]string{"id": strconv.FormatInt(tourn.ID, 10)})
	rec := httptest.NewRecorder()
	h.StaffPage(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if len(tmpl.calls) != 1 || tmpl.calls[0].Name != "tournament_staff.html" {
		t.Errorf("expected one render of tournament_staff.html, got %+v", tmpl.calls)
	}
}

func TestStaffHandler_StaffPage_NonAdminForbidden(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	tmpl := &mockTemplate{}
	h := &StaffHandler{DB: database, Tmpl: tmpl}
	owner := mustCreateUser(t, database, "owner-staff-403@example.com", "OwnerStaff403")
	tourn := mustCreateTournament(t, database, owner.ID, models.TournamentStatusScheduled)

	// Give 'other' Co-organizer tier — still not Admin, so /staff is 403.
	other := mustCreateUser(t, database, "other-staff-403@example.com", "OtherStaff403")
	if err := db.AddTournamentStaff(ctx, database, &models.TournamentStaff{
		TournamentID: tourn.ID, UserID: other.ID, Tier: models.TierCoOrganizer,
	}); err != nil {
		t.Fatalf("seed co-organizer: %v", err)
	}

	req := requestWithUser("GET", "/", "", other, map[string]string{"id": strconv.FormatInt(tourn.ID, 10)})
	rec := httptest.NewRecorder()
	h.StaffPage(rec, req)
	if rec.Code != 403 {
		t.Errorf("expected 403, got %d", rec.Code)
	}
}

// staffFixture returns a tournament whose organizer is already TierAdmin
// (CreateTournament seeds that row) plus a second, unaffiliated user.
func staffFixture(t *testing.T, tag string) (*sql.DB, *models.User, *models.User, *models.Tournament) {
	t.Helper()
	database := testDB(t)
	owner := mustCreateUser(t, database, "owner-"+tag+"@example.com", "Owner"+tag)
	outsider := mustCreateUser(t, database, "outsider-"+tag+"@example.com", "Outsider"+tag)
	tourn := mustCreateTournament(t, database, owner.ID, models.TournamentStatusScheduled)
	return database, owner, outsider, tourn
}

func tierOf(t *testing.T, database *sql.DB, tournamentID, userID int64) models.TournamentTier {
	t.Helper()
	tier, err := db.GetTournamentTier(context.Background(), database, tournamentID, userID)
	if err != nil {
		t.Fatalf("GetTournamentTier: %v", err)
	}
	return tier
}

func TestStaffHandler_GrantStaff_AddsRowAndRecordsGranter(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "grant")
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}
	idStr := strconv.FormatInt(tourn.ID, 10)

	req := requestWithUser("POST", "/", "display_name="+outsider.DisplayName+"&tier=judge",
		owner, map[string]string{"id": idStr})
	rec := httptest.NewRecorder()
	h.GrantStaff(rec, req)

	if rec.Code != 303 {
		t.Fatalf("status = %d, want 303; body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/tournaments/"+idStr+"/manage" {
		t.Errorf("redirect = %q, want the manage page", loc)
	}
	if got := tierOf(t, database, tourn.ID, outsider.ID); got != models.TierJudge {
		t.Errorf("tier = %q, want judge", got)
	}

	staff, err := db.ListTournamentStaff(context.Background(), database, tourn.ID)
	if err != nil {
		t.Fatalf("ListTournamentStaff: %v", err)
	}
	var found bool
	for _, s := range staff {
		if s.UserID != outsider.ID {
			continue
		}
		found = true
		if s.GrantedBy == nil || *s.GrantedBy != owner.ID {
			t.Errorf("granted_by = %v, want %d — the audit trail needs the granter", s.GrantedBy, owner.ID)
		}
	}
	if !found {
		t.Error("new staff member missing from the staff list")
	}
}

// Granting twice is a conflict, not a silent no-op: the UI should tell the
// organizer to change the tier instead.
func TestStaffHandler_GrantStaff_DuplicateIsConflict(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "dup")
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}
	idStr := strconv.FormatInt(tourn.ID, 10)
	body := "display_name=" + outsider.DisplayName + "&tier=judge"

	first := httptest.NewRecorder()
	h.GrantStaff(first, requestWithUser("POST", "/", body, owner, map[string]string{"id": idStr}))
	if first.Code != 303 {
		t.Fatalf("first grant failed: %d %s", first.Code, first.Body.String())
	}

	second := httptest.NewRecorder()
	h.GrantStaff(second, requestWithUser("POST", "/", body, owner, map[string]string{"id": idStr}))
	if second.Code != http.StatusConflict {
		t.Errorf("duplicate grant status = %d, want 409", second.Code)
	}
}

func TestStaffHandler_GrantStaff_RejectsBadInput(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "badinput")
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}
	idStr := strconv.FormatInt(tourn.ID, 10)

	for _, tc := range []struct {
		name string
		body string
		id   string
		want int
	}{
		{"empty display name", "display_name=&tier=judge", idStr, http.StatusBadRequest},
		{"missing tier", "display_name=" + outsider.DisplayName, idStr, http.StatusBadRequest},
		{"unknown tier", "display_name=" + outsider.DisplayName + "&tier=overlord", idStr, http.StatusBadRequest},
		{"blank tier", "display_name=" + outsider.DisplayName + "&tier=", idStr, http.StatusBadRequest},
		{"unknown display name", "display_name=NoSuchPerson&tier=judge", idStr, http.StatusNotFound},
		{"non-numeric tournament", "display_name=" + outsider.DisplayName + "&tier=judge", "abc", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.GrantStaff(rec, requestWithUser("POST", "/", tc.body, owner, map[string]string{"id": tc.id}))
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

// Granting staff is Admin-only; a co-organizer must not be able to appoint
// anyone, which would be a privilege-escalation path.
func TestStaffHandler_GrantStaff_RequiresAdminTier(t *testing.T) {
	database, _, outsider, tourn := staffFixture(t, "escalate")
	ctx := context.Background()
	coOrg := mustCreateUser(t, database, "coorg-escalate@example.com", "CoOrgEscalate")
	if err := db.AddTournamentStaff(ctx, database, &models.TournamentStaff{
		TournamentID: tourn.ID, UserID: coOrg.ID, Tier: models.TierCoOrganizer,
	}); err != nil {
		t.Fatalf("seed co-organizer: %v", err)
	}
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}

	rec := httptest.NewRecorder()
	h.GrantStaff(rec, requestWithUser("POST", "/", "display_name="+outsider.DisplayName+"&tier=admin",
		coOrg, map[string]string{"id": strconv.FormatInt(tourn.ID, 10)}))

	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if got := tierOf(t, database, tourn.ID, outsider.ID); got != "" {
		t.Errorf("tier = %q, want no access granted", got)
	}
}

// The notification is best-effort: a dead SMTP host must not roll back a
// grant that already committed.
func TestStaffHandler_GrantStaff_SurvivesEmailFailure(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "mailfail")
	h := &StaffHandler{
		DB:   database,
		Tmpl: &mockTemplate{},
		// Port 1 is never listening, so the send fails fast.
		Email:   &email.Sender{Config: email.Config{Host: "127.0.0.1", Port: "1", From: "noreply@test"}},
		BaseURL: "https://openswiss.test",
	}

	rec := httptest.NewRecorder()
	h.GrantStaff(rec, requestWithUser("POST", "/", "display_name="+outsider.DisplayName+"&tier=judge",
		owner, map[string]string{"id": strconv.FormatInt(tourn.ID, 10)}))

	if rec.Code != 303 {
		t.Fatalf("status = %d, want 303 despite the email failing", rec.Code)
	}
	if got := tierOf(t, database, tourn.ID, outsider.ID); got != models.TierJudge {
		t.Errorf("tier = %q, want judge: the grant must stand even if the email does not", got)
	}
}

func TestStaffHandler_UpdateStaffTier_ChangesTier(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "update")
	ctx := context.Background()
	if err := db.AddTournamentStaff(ctx, database, &models.TournamentStaff{
		TournamentID: tourn.ID, UserID: outsider.ID, Tier: models.TierJudge,
	}); err != nil {
		t.Fatalf("seed judge: %v", err)
	}
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}

	rec := httptest.NewRecorder()
	h.UpdateStaffTier(rec, requestWithUser("POST", "/", "tier=co_organizer", owner, map[string]string{
		"id":     strconv.FormatInt(tourn.ID, 10),
		"userID": strconv.FormatInt(outsider.ID, 10),
	}))

	if rec.Code != 303 {
		t.Fatalf("status = %d, want 303; body=%s", rec.Code, rec.Body.String())
	}
	if got := tierOf(t, database, tourn.ID, outsider.ID); got != models.TierCoOrganizer {
		t.Errorf("tier = %q, want co_organizer", got)
	}
}

func TestStaffHandler_UpdateStaffTier_ErrorPaths(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "updateerr")
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}
	idStr := strconv.FormatInt(tourn.ID, 10)

	for _, tc := range []struct {
		name   string
		body   string
		id     string
		userID string
		want   int
	}{
		{"invalid tier", "tier=overlord", idStr, strconv.FormatInt(outsider.ID, 10), http.StatusBadRequest},
		{"not on staff", "tier=judge", idStr, strconv.FormatInt(outsider.ID, 10), http.StatusNotFound},
		{"bad tournament id", "tier=judge", "abc", strconv.FormatInt(outsider.ID, 10), http.StatusNotFound},
		{"bad user id", "tier=judge", idStr, "xyz", http.StatusNotFound},
		// Demoting the only admin would leave the tournament unmanageable.
		{"last admin", "tier=judge", idStr, strconv.FormatInt(owner.ID, 10), http.StatusConflict},
	} {
		rec := httptest.NewRecorder()
		h.UpdateStaffTier(rec, requestWithUser("POST", "/", tc.body, owner, map[string]string{
			"id": tc.id, "userID": tc.userID,
		}))
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

// Anyone on staff may walk away without an admin's permission, and they get
// sent to the dashboard because /manage is no longer theirs to see.
func TestStaffHandler_RemoveStaff_SelfRemovalAllowed(t *testing.T) {
	database, _, judge, tourn := staffFixture(t, "selfremove")
	ctx := context.Background()
	if err := db.AddTournamentStaff(ctx, database, &models.TournamentStaff{
		TournamentID: tourn.ID, UserID: judge.ID, Tier: models.TierJudge,
	}); err != nil {
		t.Fatalf("seed judge: %v", err)
	}
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}

	rec := httptest.NewRecorder()
	h.RemoveStaff(rec, requestWithUser("POST", "/", "", judge, map[string]string{
		"id":     strconv.FormatInt(tourn.ID, 10),
		"userID": strconv.FormatInt(judge.ID, 10),
	}))

	if rec.Code != 303 {
		t.Fatalf("status = %d, want 303; body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/dashboard" {
		t.Errorf("redirect = %q, want /dashboard after self-removal", loc)
	}
	if got := tierOf(t, database, tourn.ID, judge.ID); got != "" {
		t.Errorf("tier = %q, want the row gone", got)
	}
}

// Removing somebody else is Admin-only.
func TestStaffHandler_RemoveStaff_RemovingOthersRequiresAdmin(t *testing.T) {
	database, owner, judge, tourn := staffFixture(t, "removeother")
	ctx := context.Background()
	for _, u := range []*models.User{judge} {
		if err := db.AddTournamentStaff(ctx, database, &models.TournamentStaff{
			TournamentID: tourn.ID, UserID: u.ID, Tier: models.TierJudge,
		}); err != nil {
			t.Fatalf("seed judge: %v", err)
		}
	}
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}
	idStr := strconv.FormatInt(tourn.ID, 10)

	// A judge may not remove the owner.
	denied := httptest.NewRecorder()
	h.RemoveStaff(denied, requestWithUser("POST", "/", "", judge, map[string]string{
		"id": idStr, "userID": strconv.FormatInt(owner.ID, 10),
	}))
	if denied.Code != http.StatusForbidden {
		t.Errorf("judge removing owner: status = %d, want 403", denied.Code)
	}
	if got := tierOf(t, database, tourn.ID, owner.ID); got != models.TierAdmin {
		t.Errorf("owner tier = %q, want admin (unchanged)", got)
	}

	// The owner may remove the judge.
	allowed := httptest.NewRecorder()
	h.RemoveStaff(allowed, requestWithUser("POST", "/", "", owner, map[string]string{
		"id": idStr, "userID": strconv.FormatInt(judge.ID, 10),
	}))
	if allowed.Code != 303 {
		t.Fatalf("owner removing judge: status = %d, want 303; body=%s", allowed.Code, allowed.Body.String())
	}
	if loc := allowed.Header().Get("Location"); loc != "/tournaments/"+idStr+"/manage" {
		t.Errorf("redirect = %q, want the manage page", loc)
	}
}

func TestStaffHandler_RemoveStaff_ErrorPaths(t *testing.T) {
	database, owner, outsider, tourn := staffFixture(t, "removeerr")
	h := &StaffHandler{DB: database, Tmpl: &mockTemplate{}}
	idStr := strconv.FormatInt(tourn.ID, 10)

	// Anonymous: no requester in context at all.
	anon := httptest.NewRecorder()
	h.RemoveStaff(anon, requestWithUser("POST", "/", "", nil, map[string]string{
		"id": idStr, "userID": idStr,
	}))
	if anon.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: status = %d, want 401", anon.Code)
	}

	for _, tc := range []struct {
		name   string
		id     string
		userID string
		want   int
	}{
		{"not on staff", idStr, strconv.FormatInt(outsider.ID, 10), http.StatusNotFound},
		{"bad tournament id", "abc", strconv.FormatInt(outsider.ID, 10), http.StatusNotFound},
		{"bad user id", idStr, "xyz", http.StatusNotFound},
		// The owner is the only admin, so even self-removal is refused.
		{"last admin", idStr, strconv.FormatInt(owner.ID, 10), http.StatusConflict},
	} {
		rec := httptest.NewRecorder()
		h.RemoveStaff(rec, requestWithUser("POST", "/", "", owner, map[string]string{
			"id": tc.id, "userID": tc.userID,
		}))
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}
