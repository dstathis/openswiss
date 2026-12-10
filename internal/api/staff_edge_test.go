//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/email"
	"github.com/dstathis/openswiss/internal/models"
)

// The happy paths and the main refusals are covered in staff_test.go. These
// are the error branches around them: malformed routes, malformed bodies, and
// the two ways a target user can be named.

func TestStaffAPI_NonNumericRouteParamsAre404(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "badparam")
	api := &StaffAPI{DB: database}
	idStr := strconv.FormatInt(tourn.ID, 10)

	for _, tc := range []struct {
		name    string
		call    func(http.ResponseWriter, *http.Request)
		params  map[string]string
		method  string
		hasBody bool
	}{
		{"List", api.List, map[string]string{"id": "abc"}, "GET", false},
		{"Search", api.Search, map[string]string{"id": "abc"}, "GET", false},
		{"Grant", api.Grant, map[string]string{"id": "abc"}, "POST", true},
		{"UpdateTier bad tournament", api.UpdateTier, map[string]string{"id": "abc", "userID": "1"}, "PATCH", true},
		{"UpdateTier bad user", api.UpdateTier, map[string]string{"id": idStr, "userID": "xyz"}, "PATCH", true},
		{"Remove bad tournament", api.Remove, map[string]string{"id": "abc", "userID": "1"}, "DELETE", false},
		{"Remove bad user", api.Remove, map[string]string{"id": idStr, "userID": "xyz"}, "DELETE", false},
	} {
		body := ""
		if tc.hasBody {
			body = `{"tier":"judge"}`
		}
		rec := httptest.NewRecorder()
		tc.call(rec, requestWithUser(tc.method, "/", body, owner, tc.params))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}

// An empty query is a normal state for a typeahead (the field was just
// focused), so it answers with an empty list rather than an error. The list
// must be `[]` and not `null`, or the frontend cannot iterate it.
func TestStaffAPI_Search_EmptyQueryReturnsEmptyArray(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "emptyq")
	api := &StaffAPI{DB: database}

	for _, q := range []string{"", "   "} {
		rec := httptest.NewRecorder()
		api.Search(rec, requestWithUser("GET", "/?q="+url.QueryEscape(q), "", owner,
			map[string]string{"id": strconv.FormatInt(tourn.ID, 10)}))

		if rec.Code != http.StatusOK {
			t.Fatalf("q=%q: status = %d, body=%s", q, rec.Code, rec.Body.String())
		}
		if body := rec.Body.String(); body != "[]\n" && body != "[]" {
			t.Errorf("q=%q: body = %q, want an empty JSON array", q, body)
		}
	}
}

// A query that matches nobody must also serialize as [] rather than null.
func TestStaffAPI_Search_NoMatchesReturnsEmptyArray(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "nomatch")
	api := &StaffAPI{DB: database}

	rec := httptest.NewRecorder()
	api.Search(rec, requestWithUser("GET", "/?q=zzzznobodyzzzz", "", owner,
		map[string]string{"id": strconv.FormatInt(tourn.ID, 10)}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got []db.UserSearchResult
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got == nil {
		t.Error("decoded to nil; the handler should normalize to an empty slice")
	}
	if len(got) != 0 {
		t.Errorf("got %d results, want 0", len(got))
	}
}

// A tournament with no staff rows at all still answers with [].
func TestStaffAPI_List_EmptyIsArrayNotNull(t *testing.T) {
	database := testDB(t)
	api := &StaffAPI{DB: database}

	// A tournament id that does not exist has no staff rows.
	rec := httptest.NewRecorder()
	api.List(rec, requestWithUser("GET", "/", "", nil, map[string]string{"id": "999999"}))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got []db.StaffMember
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got == nil {
		t.Error("decoded to nil; the handler should normalize to an empty slice")
	}
}

func TestStaffAPI_Grant_MalformedBodyIsBadRequest(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "badbody")
	api := &StaffAPI{DB: database}
	idStr := strconv.FormatInt(tourn.ID, 10)

	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"not json", `{nope`, http.StatusBadRequest},
		{"wrong type for user_id", `{"user_id":"one","tier":"judge"}`, http.StatusBadRequest},
		{"neither identifier", `{"tier":"judge"}`, http.StatusBadRequest},
		{"blank display name", `{"display_name":"   ","tier":"judge"}`, http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		api.Grant(rec, requestWithUser("POST", "/", tc.body, owner, map[string]string{"id": idStr}))
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

// user_id is the typeahead's path (it has the id already) and takes priority
// over display_name when a client sends both.
func TestStaffAPI_Grant_ByUserIDWinsOverDisplayName(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	owner, tourn := mkStaffTourn(t, database, "byid")
	wanted := mustCreateUser(t, database, "wanted-byid@example.com", "WantedByID")
	decoy := mustCreateUser(t, database, "decoy-byid@example.com", "DecoyByID")
	api := &StaffAPI{DB: database}

	body := fmt.Sprintf(`{"user_id":%d,"display_name":%q,"tier":"judge"}`, wanted.ID, decoy.DisplayName)
	rec := httptest.NewRecorder()
	api.Grant(rec, requestWithUser("POST", "/", body, owner,
		map[string]string{"id": strconv.FormatInt(tourn.ID, 10)}))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if tier, _ := db.GetTournamentTier(ctx, database, tourn.ID, wanted.ID); tier != models.TierJudge {
		t.Errorf("user named by user_id has tier %q, want judge", tier)
	}
	if tier, _ := db.GetTournamentTier(ctx, database, tourn.ID, decoy.ID); tier != "" {
		t.Errorf("user named by display_name was granted %q; user_id should win", tier)
	}
}

func TestStaffAPI_Grant_UnknownTargetIs404(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "unknowntarget")
	api := &StaffAPI{DB: database}
	idStr := strconv.FormatInt(tourn.ID, 10)

	for _, tc := range []struct{ name, body string }{
		{"unknown user_id", `{"user_id":987654,"tier":"judge"}`},
		{"unknown display_name", `{"display_name":"NoSuchPerson","tier":"judge"}`},
	} {
		rec := httptest.NewRecorder()
		api.Grant(rec, requestWithUser("POST", "/", tc.body, owner, map[string]string{"id": idStr}))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404 (body=%s)", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestStaffAPI_Grant_InvalidTierIsBadRequest(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "badtier")
	target := mustCreateUser(t, database, "target-badtier@example.com", "TargetBadTier")
	api := &StaffAPI{DB: database}
	idStr := strconv.FormatInt(tourn.ID, 10)

	for _, tier := range []string{"overlord", "", "ADMIN", "co-organizer"} {
		body := fmt.Sprintf(`{"display_name":%q,"tier":%q}`, target.DisplayName, tier)
		rec := httptest.NewRecorder()
		api.Grant(rec, requestWithUser("POST", "/", body, owner, map[string]string{"id": idStr}))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("tier=%q: status = %d, want 400 (body=%s)", tier, rec.Code, rec.Body.String())
		}
	}
}

// A dead SMTP host must not turn a committed grant into an error response.
func TestStaffAPI_Grant_SurvivesEmailFailure(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	owner, tourn := mkStaffTourn(t, database, "mailfail")
	target := mustCreateUser(t, database, "target-mailfail@example.com", "TargetMailFail")
	api := &StaffAPI{
		DB:      database,
		Email:   &email.Sender{Config: email.Config{Host: "127.0.0.1", Port: "1", From: "noreply@test"}},
		BaseURL: "https://openswiss.test",
	}

	body := fmt.Sprintf(`{"display_name":%q,"tier":"judge"}`, target.DisplayName)
	rec := httptest.NewRecorder()
	api.Grant(rec, requestWithUser("POST", "/", body, owner,
		map[string]string{"id": strconv.FormatInt(tourn.ID, 10)}))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 despite the email failing; body=%s", rec.Code, rec.Body.String())
	}
	if tier, _ := db.GetTournamentTier(ctx, database, tourn.ID, target.ID); tier != models.TierJudge {
		t.Errorf("tier = %q, want judge: the grant must stand even if the email does not", tier)
	}
}

func TestStaffAPI_UpdateTier_MalformedBodyAndUnknownStaff(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "updateedge")
	outsider := mustCreateUser(t, database, "outsider-updateedge@example.com", "OutsiderUpdateEdge")
	api := &StaffAPI{DB: database}
	idStr := strconv.FormatInt(tourn.ID, 10)
	outsiderID := strconv.FormatInt(outsider.ID, 10)

	for _, tc := range []struct {
		name   string
		body   string
		userID string
		want   int
	}{
		{"not json", `{nope`, outsiderID, http.StatusBadRequest},
		{"invalid tier", `{"tier":"overlord"}`, outsiderID, http.StatusBadRequest},
		{"missing tier", `{}`, outsiderID, http.StatusBadRequest},
		{"not on staff", `{"tier":"judge"}`, outsiderID, http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		api.UpdateTier(rec, requestWithUser("PATCH", "/", tc.body, owner,
			map[string]string{"id": idStr, "userID": tc.userID}))
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
}

func TestStaffAPI_Remove_AnonymousIsUnauthorized(t *testing.T) {
	database := testDB(t)
	_, tourn := mkStaffTourn(t, database, "anonremove")
	api := &StaffAPI{DB: database}

	rec := httptest.NewRecorder()
	api.Remove(rec, requestWithUser("DELETE", "/", "", nil, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "userID": "1",
	}))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestStaffAPI_Remove_UnknownStaffIs404(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "removeunknown")
	outsider := mustCreateUser(t, database, "outsider-removeunknown@example.com", "OutsiderRemoveUnknown")
	api := &StaffAPI{DB: database}

	rec := httptest.NewRecorder()
	api.Remove(rec, requestWithUser("DELETE", "/", "", owner, map[string]string{
		"id":     strconv.FormatInt(tourn.ID, 10),
		"userID": strconv.FormatInt(outsider.ID, 10),
	}))

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
}

// Every one of these endpoints must deny rather than fall through when the
// database is unavailable.
func TestStaffAPI_DatabaseFailuresDoNotSucceed(t *testing.T) {
	database := testDB(t)
	owner, tourn := mkStaffTourn(t, database, "dbdown")
	idStr := strconv.FormatInt(tourn.ID, 10)
	ownerID := strconv.FormatInt(owner.ID, 10)
	api := &StaffAPI{DB: database}
	if err := database.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	for _, tc := range []struct {
		name    string
		call    func(http.ResponseWriter, *http.Request)
		method  string
		params  map[string]string
		body    string
		wantMin int
	}{
		{"List", api.List, "GET", map[string]string{"id": idStr}, "", 500},
		{"Search", api.Search, "GET", map[string]string{"id": idStr}, "", 500},
		{"Grant", api.Grant, "POST", map[string]string{"id": idStr}, `{"display_name":"X","tier":"judge"}`, 400},
		{"UpdateTier", api.UpdateTier, "PATCH", map[string]string{"id": idStr, "userID": ownerID}, `{"tier":"judge"}`, 400},
		{"Remove", api.Remove, "DELETE", map[string]string{"id": idStr, "userID": "424242"}, "", 400},
	} {
		target := "/"
		if tc.name == "Search" {
			target = "/?q=someone"
		}
		rec := httptest.NewRecorder()
		tc.call(rec, requestWithUser(tc.method, target, tc.body, owner, tc.params))
		if rec.Code < tc.wantMin {
			t.Errorf("%s: status = %d, want an error (>= %d); a broken database must not look like success",
				tc.name, rec.Code, tc.wantMin)
		}
	}
}
