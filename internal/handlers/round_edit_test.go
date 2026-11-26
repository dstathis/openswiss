//go:build integration

package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/engine"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/swisstools"
)

// advancedTournament takes startedTournament (round 1 paired, results entered,
// not advanced) and advances it, so round 1 is a completed round whose results
// are already folded into the standings -- the case this feature exists for.
func advancedTournament(t *testing.T, database *sql.DB) (*models.User, *models.Tournament) {
	t.Helper()
	owner, tourn := startedTournament(t, database)
	ctx := context.Background()
	err := engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.NextRound(); err != nil {
				return "", err
			}
			return "", eng.Pair(false)
		})
	if err != nil {
		t.Fatalf("advance round: %v", err)
	}
	tourn, err = db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	return owner, tourn
}

func roundPairingsFor(t *testing.T, tourn *models.Tournament, round int) []swisstools.RoundPairing {
	t.Helper()
	eng, err := swisstools.LoadTournament(tourn.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	rows, err := eng.GetRoundPairings(round)
	if err != nil {
		t.Fatalf("GetRoundPairings(%d): %v", round, err)
	}
	return rows
}

func pointsFor(t *testing.T, tourn *models.Tournament, playerID int) int {
	t.Helper()
	eng, err := swisstools.LoadTournament(tourn.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	p, ok := eng.GetPlayerById(playerID)
	if !ok {
		t.Fatalf("player %d not found", playerID)
	}
	return p.Points
}

// submission renders what the page would post for a round: both slots of every
// row, plus the results of the rows that render inputs. edit may rearrange the
// rows first, which is how a re-partition is expressed.
func submission(t *testing.T, tourn *models.Tournament, round int, edit func(rows []swisstools.RoundPairing)) string {
	t.Helper()
	rows := roundPairingsFor(t, tourn, round)
	if edit != nil {
		edit(rows)
	}
	form := url.Values{}
	for i, p := range rows {
		idx := strconv.Itoa(i)
		form.Set("pair_a_"+idx, strconv.Itoa(p.PlayerA))
		if p.PlayerB == swisstools.BYE_OPPONENT_ID {
			continue // a bye has no opponent slot and no result inputs
		}
		form.Set("pair_b_"+idx, strconv.Itoa(p.PlayerB))
		if p.PlayerAWins != swisstools.UNINITIALIZED_RESULT {
			form.Set("wins_a_"+idx, strconv.Itoa(p.PlayerAWins))
			form.Set("wins_b_"+idx, strconv.Itoa(p.PlayerBWins))
			form.Set("draws_"+idx, strconv.Itoa(p.Draws))
		}
	}
	return form.Encode()
}

func TestEditRoundPage_PassesRoundToTemplate(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	tmpl := &mockTemplate{}
	h := &TournamentHandler{DB: database, Tmpl: tmpl}

	req := requestWithUser("GET", "/", "", owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.EditRoundPage(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(tmpl.calls) != 1 || tmpl.calls[0].Name != "round_edit.html" {
		t.Fatalf("expected one round_edit.html render, got %+v", tmpl.calls)
	}
	data := tmpl.calls[0].Data.(map[string]interface{})
	round := data["Round"].(editableRound)

	if round.Number != 1 || round.Playoff || round.Label != "Round 1" {
		t.Errorf("round = %d %q (playoff=%v), want Swiss round 1", round.Number, round.Label, round.Playoff)
	}

	stored := roundPairingsFor(t, tourn, 1)
	if len(round.Rows) != len(stored) {
		t.Fatalf("row count = %d, want %d", len(round.Rows), len(stored))
	}
	for i, row := range round.Rows {
		if row.Index != i {
			t.Errorf("row %d has Index %d", i, row.Index)
		}
		if row.PlayerAWins != stored[i].PlayerAWins || row.PlayerBWins != stored[i].PlayerBWins {
			t.Errorf("row %d prefill = %d-%d, want %d-%d",
				i, row.PlayerAWins, row.PlayerBWins, stored[i].PlayerAWins, stored[i].PlayerBWins)
		}
		if !row.Editable {
			t.Errorf("row %d of a completed round should be editable", i)
		}
	}

	// Every player in the round is selectable in every slot: that is what makes
	// a re-partition expressible.
	if len(round.Participants) != len(stored)*2 {
		t.Errorf("participants = %d, want %d", len(round.Participants), len(stored)*2)
	}
	for _, p := range round.Participants {
		if p.Name == "" {
			t.Errorf("participant %d has no name to show in the dropdown", p.ID)
		}
	}

	if data["RoundAdvanced"] != true {
		t.Error("expected RoundAdvanced to be true for a completed round")
	}
	if data["TournamentFinished"] != false {
		t.Error("expected TournamentFinished to be false while in progress")
	}
}

// A match whose result was never entered keeps its slots selectable but offers
// no result inputs, which is what lets the live round be re-paired before it is
// played.
func TestEditRoundPage_UnplayedRoundIsRepairableButNotScorable(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	tmpl := &mockTemplate{}
	h := &TournamentHandler{DB: database, Tmpl: tmpl}

	// Round 2 is paired but has no results yet.
	req := requestWithUser("GET", "/", "", owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "2",
	})
	rec := httptest.NewRecorder()
	h.EditRoundPage(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	round := tmpl.calls[0].Data.(map[string]interface{})["Round"].(editableRound)
	for i, row := range round.Rows {
		if row.IsBye {
			continue
		}
		if row.Editable {
			t.Errorf("row %d has no result yet and must not be scorable here", i)
		}
		if row.Note != "Not entered yet" {
			t.Errorf("row %d note = %q, want \"Not entered yet\"", i, row.Note)
		}
		if row.PlayerAID == 0 || row.PlayerBID == 0 {
			t.Errorf("row %d must still name its players so they can be re-paired", i)
		}
	}
}

// Correcting a completed round is Co-organizer tier: on a finished tournament
// it rewrites the public career statistics of everyone who attended.
func TestAmendRound_JudgeForbidden(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	judge := mustStaff(t, database, tourn.ID, models.TierJudge, "amendjudge")
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	req := requestWithUser("POST", "/", submission(t, tourn, 1, nil), judge, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", rec.Code, rec.Body.String())
	}
}

// A result-only submission still takes the narrower correction path.
func TestAmendRound_ResultOnlyCorrection(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	coOrg := mustStaff(t, database, tourn.ID, models.TierCoOrganizer, "amendco")
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	round1 := roundPairingsFor(t, tourn, 1)
	round2Before := roundPairingsFor(t, tourn, 2)
	winnerID, loserID := round1[0].PlayerA, round1[0].PlayerB
	winnerBefore := pointsFor(t, tourn, winnerID)
	loserBefore := pointsFor(t, tourn, loserID)

	body := submission(t, tourn, 1, func(rows []swisstools.RoundPairing) {
		rows[0].PlayerAWins, rows[0].PlayerBWins = 0, 2 // flip the result only
	})
	req := requestWithUser("POST", "/", body, coOrg, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}

	updated, _ := db.GetTournament(context.Background(), database, tourn.ID)
	if got, want := pointsFor(t, updated, winnerID), winnerBefore-3; got != want {
		t.Errorf("former winner points = %d, want %d", got, want)
	}
	if got, want := pointsFor(t, updated, loserID), loserBefore+3; got != want {
		t.Errorf("former loser points = %d, want %d", got, want)
	}
	// Pairings untouched, in this round and the next.
	after := roundPairingsFor(t, updated, 1)
	if after[0].PlayerA != round1[0].PlayerA || after[0].PlayerB != round1[0].PlayerB {
		t.Error("a result-only correction must not change who played whom")
	}
	for i, b := range round2Before {
		if roundPairingsFor(t, updated, 2)[i] != b {
			t.Errorf("round 2 pairing %d changed", i)
		}
	}
}

// The feature: transpose two players between matches and re-enter the results.
func TestAmendRound_RepartitionsTheRound(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	coOrg := mustStaff(t, database, tourn.ID, models.TierCoOrganizer, "repairco")
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	round1 := roundPairingsFor(t, tourn, 1)
	if len(round1) < 2 {
		t.Skip("need two matches to transpose")
	}
	round2Before := roundPairingsFor(t, tourn, 2)
	wantA, wantB := round1[0].PlayerB, round1[1].PlayerB

	body := submission(t, tourn, 1, func(rows []swisstools.RoundPairing) {
		rows[0].PlayerB, rows[1].PlayerB = wantB, wantA
	})
	req := requestWithUser("POST", "/", body, coOrg, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}

	updated, _ := db.GetTournament(context.Background(), database, tourn.ID)
	after := roundPairingsFor(t, updated, 1)
	if after[0].PlayerB != wantB || after[1].PlayerB != wantA {
		t.Errorf("round 1 opponents = %d/%d, want %d/%d",
			after[0].PlayerB, after[1].PlayerB, wantB, wantA)
	}
	// Later rounds stand: those matches were played as paired.
	for i, b := range round2Before {
		if roundPairingsFor(t, updated, 2)[i] != b {
			t.Errorf("round 2 pairing %d changed by a round 1 re-partition", i)
		}
	}
}

// The engine owns the re-partition rules, and its refusal has to reach the
// organiser rather than being swallowed or half-applied.
func TestAmendRound_EngineRejectionReachesTheResponse(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	coOrg := mustStaff(t, database, tourn.ID, models.TierCoOrganizer, "rejectco")
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	before := roundPairingsFor(t, tourn, 1)
	if len(before) < 2 {
		t.Skip("need two matches")
	}

	// Name the same player in two rows: a participant goes missing and another
	// appears twice.
	body := submission(t, tourn, 1, func(rows []swisstools.RoundPairing) {
		rows[1].PlayerA = rows[0].PlayerA
	})
	req := requestWithUser("POST", "/", body, coOrg, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "more than once") {
		t.Errorf("expected the engine's message to reach the user, got %q", rec.Body.String())
	}
	updated, _ := db.GetTournament(context.Background(), database, tourn.ID)
	after := roundPairingsFor(t, updated, 1)
	for i := range before {
		if after[i] != before[i] {
			t.Errorf("round was modified despite the rejection: %+v -> %+v", before[i], after[i])
		}
	}
}

// A re-paired row with no result must be refused by name, because the engine
// would otherwise accept the blank as "not played" and fail later in the
// recompute with a message that does not say which table.
func TestAmendRound_RepairedRowNeedsItsResult(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	coOrg := mustStaff(t, database, tourn.ID, models.TierCoOrganizer, "blankco")
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	round1 := roundPairingsFor(t, tourn, 1)
	if len(round1) < 2 {
		t.Skip("need two matches to transpose")
	}
	body := submission(t, tourn, 1, func(rows []swisstools.RoundPairing) {
		rows[0].PlayerB, rows[1].PlayerB = rows[1].PlayerB, rows[0].PlayerB
	})
	// Drop row 0's result, as the browser does when its pairing changes.
	form, err := url.ParseQuery(body)
	if err != nil {
		t.Fatalf("parse form: %v", err)
	}
	form.Del("wins_a_0")
	req := requestWithUser("POST", "/", form.Encode(), coOrg, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "table 1") {
		t.Errorf("expected the error to name the table, got %q", rec.Body.String())
	}
}

// Submitting the form untouched must change nothing at all.
func TestAmendRound_UnchangedSubmissionIsNoOp(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	round1 := roundPairingsFor(t, tourn, 1)
	pointsBefore := map[int]int{}
	for _, p := range round1 {
		pointsBefore[p.PlayerA] = pointsFor(t, tourn, p.PlayerA)
	}

	req := requestWithUser("POST", "/", submission(t, tourn, 1, nil), owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}

	updated, _ := db.GetTournament(context.Background(), database, tourn.ID)
	for id, want := range pointsBefore {
		if got := pointsFor(t, updated, id); got != want {
			t.Errorf("player %d points changed on an unchanged submission: %d -> %d", id, want, got)
		}
	}
	after := roundPairingsFor(t, updated, 1)
	for i := range round1 {
		if after[i] != round1[i] {
			t.Errorf("row %d changed on an unchanged submission", i)
		}
	}
}

func TestEditRoundPage_UnknownRound(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	req := requestWithUser("GET", "/", "", owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "99",
	})
	rec := httptest.NewRecorder()
	h.EditRoundPage(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}
