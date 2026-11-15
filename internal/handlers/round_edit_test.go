//go:build integration

package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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

func roundPairings(t *testing.T, tourn *models.Tournament, round int) []swisstools.Pairing {
	t.Helper()
	eng, err := swisstools.LoadTournament(tourn.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	pairings, err := eng.GetRoundByNumber(round)
	if err != nil {
		t.Fatalf("round %d: %v", round, err)
	}
	return append([]swisstools.Pairing(nil), pairings...)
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

// formFor builds a submission that mirrors what the page renders: every
// editable row posted, with one match's result replaced.
func formFor(pairings []swisstools.Pairing, flipID, wins, losses, draws int) string {
	form := url.Values{}
	for _, p := range pairings {
		if p.PlayerB() == swisstools.BYE_OPPONENT_ID || p.PlayerA() == swisstools.BYE_OPPONENT_ID {
			continue
		}
		id := strconv.Itoa(p.PlayerA())
		if p.PlayerA() == flipID {
			form.Set("wins_a_"+id, strconv.Itoa(wins))
			form.Set("wins_b_"+id, strconv.Itoa(losses))
			form.Set("draws_"+id, strconv.Itoa(draws))
			continue
		}
		form.Set("wins_a_"+id, strconv.Itoa(p.PlayerAWins()))
		form.Set("wins_b_"+id, strconv.Itoa(p.PlayerBWins()))
		form.Set("draws_"+id, strconv.Itoa(p.Draws()))
	}
	return form.Encode()
}

func TestEditRoundPage_PassesRecordedResultsToTemplate(t *testing.T) {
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
	if round.Number != 1 || round.Playoff {
		t.Errorf("round = %d (playoff=%v), want Swiss round 1", round.Number, round.Playoff)
	}
	if round.Label != "Round 1" {
		t.Errorf("label = %q, want \"Round 1\"", round.Label)
	}

	// The form is prefilled from the stored results, and a completed round's
	// matches are editable.
	stored := roundPairings(t, tourn, 1)
	if len(round.Pairings) != len(stored) {
		t.Fatalf("pairing count = %d, want %d", len(round.Pairings), len(stored))
	}
	for i, p := range round.Pairings {
		if p.PlayerAWins != stored[i].PlayerAWins() || p.PlayerBWins != stored[i].PlayerBWins() {
			t.Errorf("pairing %d prefill = %d-%d, want %d-%d",
				i, p.PlayerAWins, p.PlayerBWins, stored[i].PlayerAWins(), stored[i].PlayerBWins())
		}
		if !p.Recorded {
			t.Errorf("pairing %d should be marked recorded", i)
		}
		if !p.Editable {
			t.Errorf("pairing %d should be editable", i)
		}
	}

	// Round 1 has been advanced past, so the page warns accordingly.
	if data["RoundAdvanced"] != true {
		t.Error("expected RoundAdvanced to be true for a completed round")
	}
	if data["TournamentFinished"] != false {
		t.Error("expected TournamentFinished to be false while in progress")
	}
}

// A match whose result was never entered is shown but not editable: this page
// corrects recorded results, and the live-round form is where one is entered.
func TestEditRoundPage_UnplayedMatchIsNotEditable(t *testing.T) {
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
	for i, p := range round.Pairings {
		if p.IsBye {
			continue
		}
		if p.Recorded {
			t.Errorf("pairing %d should not be marked recorded", i)
		}
		if p.Editable {
			t.Errorf("pairing %d should not be editable", i)
		}
		if p.Note != "Not entered yet" {
			t.Errorf("pairing %d note = %q, want \"Not entered yet\"", i, p.Note)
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

	match := roundPairings(t, tourn, 1)[0]
	body := formFor(roundPairings(t, tourn, 1), match.PlayerA(), 0, 2, 0)
	req := requestWithUser("POST", "/", body, judge, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", rec.Code, rec.Body.String())
	}
}

func TestAmendRound_CoOrganizerCorrectsCompletedRound(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	coOrg := mustStaff(t, database, tourn.ID, models.TierCoOrganizer, "amendco")
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	round1 := roundPairings(t, tourn, 1)
	round2Before := roundPairings(t, tourn, 2)
	match := round1[0]
	winnerID, loserID := match.PlayerA(), match.PlayerB()
	winnerPointsBefore := pointsFor(t, tourn, winnerID)
	loserPointsBefore := pointsFor(t, tourn, loserID)

	body := formFor(round1, winnerID, 0, 2, 0)
	req := requestWithUser("POST", "/", body, coOrg, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}

	updated, err := db.GetTournament(context.Background(), database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got, want := pointsFor(t, updated, winnerID), winnerPointsBefore-3; got != want {
		t.Errorf("former winner points = %d, want %d", got, want)
	}
	if got, want := pointsFor(t, updated, loserID), loserPointsBefore+3; got != want {
		t.Errorf("former loser points = %d, want %d", got, want)
	}

	// Round 2 was played as paired, so it must be untouched.
	round2After := roundPairings(t, updated, 2)
	if len(round2After) != len(round2Before) {
		t.Fatalf("round 2 pairing count changed: %d -> %d", len(round2Before), len(round2After))
	}
	for i := range round2Before {
		if round2After[i] != round2Before[i] {
			t.Errorf("round 2 pairing %d changed: %+v -> %+v", i, round2Before[i], round2After[i])
		}
	}
}

// Submitting the form unchanged must leave the tournament exactly as it was.
func TestAmendRound_UnchangedSubmissionIsNoOp(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	h := &TournamentHandler{DB: database, Tmpl: &mockTemplate{}}

	round1 := roundPairings(t, tourn, 1)
	pointsBefore := map[int]int{}
	for _, p := range round1 {
		pointsBefore[p.PlayerA()] = pointsFor(t, tourn, p.PlayerA())
	}

	// flipID of -1 matches no player, so every row posts its stored values.
	body := formFor(round1, -1, 0, 0, 0)
	req := requestWithUser("POST", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	h.AmendRound(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}
	updated, err := db.GetTournament(context.Background(), database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	for id, want := range pointsBefore {
		if got := pointsFor(t, updated, id); got != want {
			t.Errorf("player %d points changed on an unchanged submission: %d -> %d", id, want, got)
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
