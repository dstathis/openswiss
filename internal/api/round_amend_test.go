//go:build integration

package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/engine"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/swisstools"
)

// advancedTournament starts a tournament, records round 1 and advances, so
// round 1 is a completed round whose results are already in the standings.
func advancedTournament(t *testing.T, database *sql.DB) (*models.User, *models.Tournament) {
	t.Helper()
	ctx := context.Background()
	owner, tourn := startedTournament(t, database)
	err := engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			for _, p := range eng.GetRound() {
				if p.PlayerB() == swisstools.BYE_OPPONENT_ID {
					continue
				}
				if err := eng.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
					return "", err
				}
			}
			if err := eng.NextRound(); err != nil {
				return "", err
			}
			return "", eng.Pair(false)
		})
	if err != nil {
		t.Fatalf("play and advance round 1: %v", err)
	}
	tourn, err = db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	return owner, tourn
}

func amendRoundPairings(t *testing.T, tourn *models.Tournament, round int) []swisstools.Pairing {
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

func amendPoints(t *testing.T, tourn *models.Tournament, playerID int) int {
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

func mustStaff(t *testing.T, database *sql.DB, tournamentID int64, tier models.TournamentTier, label string) *models.User {
	t.Helper()
	u := mustCreateUser(t, database, fmt.Sprintf("%s-%s@example.com", label, t.Name()), label+"-"+t.Name())
	if err := db.AddTournamentStaff(context.Background(), database, &models.TournamentStaff{
		TournamentID: tournamentID,
		UserID:       u.ID,
		Tier:         tier,
	}); err != nil {
		t.Fatalf("grant %s: %v", tier, err)
	}
	return u
}

func TestRoundsAPI_AmendResults(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	api := &RoundsAPI{DB: database}

	round1 := amendRoundPairings(t, tourn, 1)
	round2Before := amendRoundPairings(t, tourn, 2)
	match := round1[0]
	winnerID, loserID := match.PlayerA(), match.PlayerB()
	winnerBefore := amendPoints(t, tourn, winnerID)
	loserBefore := amendPoints(t, tourn, loserID)

	body := fmt.Sprintf(`{"results":[{"player_id":%d,"wins":0,"losses":2,"draws":0}]}`, winnerID)
	r := requestWithUser("POST", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.AmendResults(rec, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	updated, err := db.GetTournament(context.Background(), database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got, want := amendPoints(t, updated, winnerID), winnerBefore-3; got != want {
		t.Errorf("former winner points = %d, want %d", got, want)
	}
	if got, want := amendPoints(t, updated, loserID), loserBefore+3; got != want {
		t.Errorf("former loser points = %d, want %d", got, want)
	}

	round2After := amendRoundPairings(t, updated, 2)
	for i := range round2Before {
		if round2After[i] != round2Before[i] {
			t.Errorf("round 2 pairing %d changed: %+v -> %+v", i, round2Before[i], round2After[i])
		}
	}
}

// Judge may submit live results but not correct a completed round.
func TestRoundsAPI_AmendResults_JudgeForbidden(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	judge := mustStaff(t, database, tourn.ID, models.TierJudge, "apijudge")
	api := &RoundsAPI{DB: database}

	match := amendRoundPairings(t, tourn, 1)[0]
	body := fmt.Sprintf(`{"results":[{"player_id":%d,"wins":0,"losses":2,"draws":0}]}`, match.PlayerA())
	r := requestWithUser("POST", "/", body, judge, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.AmendResults(rec, r)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", rec.Code, rec.Body.String())
	}
}

func TestRoundsAPI_AmendResults_EmptyBatch(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	api := &RoundsAPI{DB: database}

	r := requestWithUser("POST", "/", `{"results":[]}`, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.AmendResults(rec, r)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestRoundsAPI_AmendResults_UnknownRound(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	api := &RoundsAPI{DB: database}

	body := `{"results":[{"player_id":1,"wins":2,"losses":0,"draws":0}]}`
	r := requestWithUser("POST", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "99",
	})
	rec := httptest.NewRecorder()
	api.AmendResults(rec, r)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
}

// A playoff correction changes the recorded result and nothing else: the
// bracket keeps the players who actually played the later rounds.
func TestPlayoffAPI_AmendResults_LeavesBracketIntact(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	owner, tourn := advancedTournament(t, database)

	// Finish the Swiss rounds and run the whole bracket.
	err := engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			for _, p := range eng.GetRound() {
				if p.PlayerB() == swisstools.BYE_OPPONENT_ID {
					continue
				}
				if err := eng.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
					return "", err
				}
			}
			if err := eng.FinishTournament(); err != nil {
				return "", err
			}
			return models.TournamentStatusFinished, nil
		})
	if err != nil {
		t.Fatalf("finish swiss: %v", err)
	}
	err = engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.StartPlayoff(4); err != nil {
				return "", err
			}
			for {
				for _, p := range eng.GetPlayoffRound() {
					if err := eng.AddPlayoffResult(p.PlayerA(), 2, 0, 0); err != nil {
						return "", err
					}
				}
				if err := eng.NextPlayoffRound(); err != nil {
					return "", err
				}
				if eng.GetPlayoffStatus() == "finished" {
					return models.TournamentStatusFinished, nil
				}
			}
		})
	if err != nil {
		t.Fatalf("run playoff: %v", err)
	}

	tourn, err = db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	eng, err := swisstools.LoadTournament(tourn.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	plBefore := eng.GetPlayoff()
	roundCount := len(plBefore.Rounds)
	currentRound := plBefore.CurrentRound
	finalBefore := append([]swisstools.Pairing(nil), plBefore.Rounds[roundCount-1]...)
	semi := plBefore.Rounds[0][0]

	api := &PlayoffAPI{DB: database}
	body := fmt.Sprintf(`{"results":[{"player_id":%d,"wins":0,"losses":2,"draws":0}]}`, semi.PlayerA())
	r := requestWithUser("POST", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.AmendResults(rec, r)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	updated, err := db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if updated.Status != models.TournamentStatusFinished {
		t.Errorf("status = %q, want finished -- a correction never changes state", updated.Status)
	}
	engAfter, err := swisstools.LoadTournament(updated.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	plAfter := engAfter.GetPlayoff()
	if len(plAfter.Rounds) != roundCount {
		t.Errorf("bracket round count changed: %d -> %d", roundCount, len(plAfter.Rounds))
	}
	if plAfter.CurrentRound != currentRound {
		t.Errorf("CurrentRound changed: %d -> %d", currentRound, plAfter.CurrentRound)
	}
	if !plAfter.Finished {
		t.Error("playoff should still be finished")
	}
	finalAfter := plAfter.Rounds[len(plAfter.Rounds)-1]
	for i := range finalBefore {
		if finalAfter[i] != finalBefore[i] {
			t.Errorf("final pairing %d changed: %+v -> %+v", i, finalBefore[i], finalAfter[i])
		}
	}
	if got := plAfter.Rounds[0][0]; got.PlayerAWins() != 0 || got.PlayerBWins() != 2 {
		t.Errorf("corrected semifinal = %d-%d, want 0-2", got.PlayerAWins(), got.PlayerBWins())
	}
}

// A playoff match cannot be drawn, so a drawn correction is refused at entry.
func TestPlayoffAPI_AmendResults_RejectsDraw(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	owner, tourn := advancedTournament(t, database)

	err := engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			for _, p := range eng.GetRound() {
				if p.PlayerB() == swisstools.BYE_OPPONENT_ID {
					continue
				}
				if err := eng.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
					return "", err
				}
			}
			if err := eng.FinishTournament(); err != nil {
				return "", err
			}
			if err := eng.StartPlayoff(4); err != nil {
				return "", err
			}
			return models.TournamentStatusPlayoff, nil
		})
	if err != nil {
		t.Fatalf("start playoff: %v", err)
	}

	tourn, _ = db.GetTournament(ctx, database, tourn.ID)
	eng, _ := swisstools.LoadTournament(tourn.EngineState)
	semi := eng.GetPlayoff().Rounds[0][0]

	api := &PlayoffAPI{DB: database}
	body := fmt.Sprintf(`{"results":[{"player_id":%d,"wins":1,"losses":1,"draws":1}]}`, semi.PlayerA())
	r := requestWithUser("POST", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.AmendResults(rec, r)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
}

// finishedWithPlayoff runs the Swiss rounds, then a full top-4 bracket, and
// returns the tournament with both finished.
func finishedWithPlayoff(t *testing.T, database *sql.DB) (*models.User, *models.Tournament) {
	t.Helper()
	ctx := context.Background()
	owner, tourn := advancedTournament(t, database)

	err := engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			for _, p := range eng.GetRound() {
				if p.PlayerB() == swisstools.BYE_OPPONENT_ID {
					continue
				}
				if err := eng.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
					return "", err
				}
			}
			if err := eng.FinishTournament(); err != nil {
				return "", err
			}
			return models.TournamentStatusFinished, nil
		})
	if err != nil {
		t.Fatalf("finish swiss: %v", err)
	}

	err = engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.StartPlayoff(4); err != nil {
				return "", err
			}
			for {
				for _, p := range eng.GetPlayoffRound() {
					if err := eng.AddPlayoffResult(p.PlayerA(), 2, 0, 0); err != nil {
						return "", err
					}
				}
				if err := eng.NextPlayoffRound(); err != nil {
					return "", err
				}
				if eng.GetPlayoffStatus() == "finished" {
					return models.TournamentStatusFinished, nil
				}
			}
		})
	if err != nil {
		t.Fatalf("run playoff: %v", err)
	}

	tourn, err = db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	return owner, tourn
}

// A whole-round replacement changes who played whom and re-scores the round.
func TestRoundsAPI_ReplaceRound(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	api := &RoundsAPI{DB: database}

	eng, _ := swisstools.LoadTournament(tourn.EngineState)
	round1, err := eng.GetRoundPairings(1)
	if err != nil {
		t.Fatalf("GetRoundPairings: %v", err)
	}
	if len(round1) < 2 {
		t.Skip("need two matches to transpose")
	}
	round2Before := amendRoundPairings(t, tourn, 2)
	wantB0, wantB1 := round1[1].PlayerB, round1[0].PlayerB

	body := fmt.Sprintf(`{"pairings":[
		{"player_a":%d,"player_b":%d,"wins":2,"losses":0,"draws":0},
		{"player_a":%d,"player_b":%d,"wins":2,"losses":0,"draws":0}
	]}`, round1[0].PlayerA, wantB0, round1[1].PlayerA, wantB1)

	r := requestWithUser("PUT", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.ReplaceRound(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	updated, err := db.GetTournament(context.Background(), database, tourn.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	engAfter, _ := swisstools.LoadTournament(updated.EngineState)
	after, _ := engAfter.GetRoundPairings(1)
	if after[0].PlayerB != wantB0 || after[1].PlayerB != wantB1 {
		t.Errorf("opponents = %d/%d, want %d/%d", after[0].PlayerB, after[1].PlayerB, wantB0, wantB1)
	}
	// Later rounds were played as paired, so they stand.
	for i, b := range round2Before {
		if amendRoundPairings(t, updated, 2)[i] != b {
			t.Errorf("round 2 pairing %d changed", i)
		}
	}
}

// Judge may submit live results but not restructure a round.
func TestRoundsAPI_ReplaceRound_JudgeForbidden(t *testing.T) {
	database := testDB(t)
	_, tourn := advancedTournament(t, database)
	judge := mustStaff(t, database, tourn.ID, models.TierJudge, "apiputjudge")
	api := &RoundsAPI{DB: database}

	body := `{"pairings":[{"player_a":1,"player_b":2,"wins":2,"losses":0,"draws":0}]}`
	r := requestWithUser("PUT", "/", body, judge, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.ReplaceRound(rec, r)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", rec.Code, rec.Body.String())
	}
}

func TestRoundsAPI_ReplaceRound_EmptyBody(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	api := &RoundsAPI{DB: database}

	r := requestWithUser("PUT", "/", `{"pairings":[]}`, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.ReplaceRound(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// The engine's refusal must surface as a 400 naming the player, not a 500 and
// not a half-applied round.
func TestRoundsAPI_ReplaceRound_RejectsChangedParticipants(t *testing.T) {
	database := testDB(t)
	owner, tourn := advancedTournament(t, database)
	api := &RoundsAPI{DB: database}

	eng, _ := swisstools.LoadTournament(tourn.EngineState)
	round1, _ := eng.GetRoundPairings(1)
	if len(round1) < 2 {
		t.Skip("need two matches")
	}
	before := amendRoundPairings(t, tourn, 1)

	// Only one of the two matches: the other match's players go missing.
	body := fmt.Sprintf(`{"pairings":[{"player_a":%d,"player_b":%d,"wins":2,"losses":0,"draws":0}]}`,
		round1[0].PlayerA, round1[0].PlayerB)
	r := requestWithUser("PUT", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.ReplaceRound(rec, r)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "missing from the proposed pairings") {
		t.Errorf("expected the engine's message, got %q", rec.Body.String())
	}
	updated, _ := db.GetTournament(context.Background(), database, tourn.ID)
	for i, b := range before {
		if amendRoundPairings(t, updated, 1)[i] != b {
			t.Errorf("round modified despite the rejection at pairing %d", i)
		}
	}
}

// A bracket round can be re-partitioned, and the rounds after it keep the
// players who actually played them.
func TestPlayoffAPI_ReplaceRound_LeavesBracketIntact(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	owner, tourn := finishedWithPlayoff(t, database)
	api := &PlayoffAPI{DB: database}

	eng, _ := swisstools.LoadTournament(tourn.EngineState)
	plBefore := eng.GetPlayoff()
	roundCount := len(plBefore.Rounds)
	finalBefore := append([]swisstools.Pairing(nil), plBefore.Rounds[roundCount-1]...)
	semis, err := eng.GetPlayoffRoundPairings(0)
	if err != nil {
		t.Fatalf("GetPlayoffRoundPairings: %v", err)
	}

	// Cross the semifinalists over.
	body := fmt.Sprintf(`{"pairings":[
		{"player_a":%d,"player_b":%d,"wins":2,"losses":0,"draws":0},
		{"player_a":%d,"player_b":%d,"wins":2,"losses":0,"draws":0}
	]}`, semis[0].PlayerA, semis[1].PlayerA, semis[0].PlayerB, semis[1].PlayerB)

	r := requestWithUser("PUT", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.ReplaceRound(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	updated, _ := db.GetTournament(ctx, database, tourn.ID)
	if updated.Status != models.TournamentStatusFinished {
		t.Errorf("status = %q, want finished -- a correction never changes state", updated.Status)
	}
	engAfter, _ := swisstools.LoadTournament(updated.EngineState)
	plAfter := engAfter.GetPlayoff()
	if len(plAfter.Rounds) != roundCount || !plAfter.Finished {
		t.Errorf("bracket shape changed: %d rounds, finished=%v", len(plAfter.Rounds), plAfter.Finished)
	}
	for i := range finalBefore {
		if plAfter.Rounds[len(plAfter.Rounds)-1][i] != finalBefore[i] {
			t.Errorf("final pairing %d changed by a semifinal re-partition", i)
		}
	}
	newSemis, _ := engAfter.GetPlayoffRoundPairings(0)
	if newSemis[0].PlayerB != semis[1].PlayerA {
		t.Errorf("semifinal 0 opponent = %d, want %d", newSemis[0].PlayerB, semis[1].PlayerA)
	}
}

// Byes have no meaning in a bracket, so the engine refuses one.
func TestPlayoffAPI_ReplaceRound_RejectsBye(t *testing.T) {
	database := testDB(t)
	owner, tourn := finishedWithPlayoff(t, database)
	api := &PlayoffAPI{DB: database}

	eng, _ := swisstools.LoadTournament(tourn.EngineState)
	semis, _ := eng.GetPlayoffRoundPairings(0)

	body := fmt.Sprintf(`{"pairings":[
		{"player_a":%d,"player_b":-1,"wins":2,"losses":0,"draws":0},
		{"player_a":%d,"player_b":%d,"wins":2,"losses":0,"draws":0}
	]}`, semis[0].PlayerA, semis[1].PlayerA, semis[1].PlayerB)

	r := requestWithUser("PUT", "/", body, owner, map[string]string{
		"id": strconv.FormatInt(tourn.ID, 10), "round": "1",
	})
	rec := httptest.NewRecorder()
	api.ReplaceRound(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
}
