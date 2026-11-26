package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/engine"
	"github.com/dstathis/openswiss/internal/middleware"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/swisstools"
	"github.com/go-chi/chi/v5"
)

type RoundsAPI struct {
	DB *sql.DB
}

func (a *RoundsAPI) ListRounds(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), a.DB, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}
	if t.EngineState == nil {
		jsonResponse(w, http.StatusOK, []interface{}{})
		return
	}
	eng, err := swisstools.LoadTournament(t.EngineState)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "failed to load engine state")
		return
	}

	type roundData struct {
		RoundNumber int               `json:"round_number"`
		Pairings    []pairingResponse `json:"pairings"`
	}
	var rounds []roundData
	for i := 1; i <= eng.GetCurrentRound(); i++ {
		pairings, err := eng.GetRoundByNumber(i)
		if err != nil {
			continue
		}
		rounds = append(rounds, roundData{
			RoundNumber: i,
			Pairings:    formatPairings(&eng, pairings),
		})
	}
	if rounds == nil {
		rounds = []roundData{}
	}
	jsonResponse(w, http.StatusOK, rounds)
}

func (a *RoundsAPI) GetCurrentRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), a.DB, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}
	if t.EngineState == nil {
		jsonError(w, http.StatusBadRequest, "tournament not started")
		return
	}
	eng, err := swisstools.LoadTournament(t.EngineState)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "failed to load engine state")
		return
	}
	pairings := eng.GetRound()
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"round_number": eng.GetCurrentRound(),
		"pairings":     formatPairings(&eng, pairings),
	})
}

func (a *RoundsAPI) GetRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	roundNum, _ := strconv.Atoi(chi.URLParam(r, "round"))
	t, err := db.GetTournament(r.Context(), a.DB, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}
	if t.EngineState == nil {
		jsonError(w, http.StatusBadRequest, "tournament not started")
		return
	}
	eng, err := swisstools.LoadTournament(t.EngineState)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "failed to load engine state")
		return
	}
	pairings, err := eng.GetRoundByNumber(roundNum)
	if err != nil {
		jsonError(w, http.StatusNotFound, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"round_number": roundNum,
		"pairings":     formatPairings(&eng, pairings),
	})
}

type resultBatch struct {
	Results []resultEntry `json:"results"`
}

type resultEntry struct {
	PlayerID int `json:"player_id"`
	Wins     int `json:"wins"`
	Losses   int `json:"losses"`
	Draws    int `json:"draws"`
}

func (a *RoundsAPI) SubmitResults(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, a.DB, id, models.TierJudge) {
		return
	}

	var batch resultBatch
	if err := decodeJSON(r, &batch); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	err := engine.WithTournamentEngine(r.Context(), a.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			for _, res := range batch.Results {
				if err := eng.AddResult(res.PlayerID, res.Wins, res.Losses, res.Draws); err != nil {
					return "", fmt.Errorf("player %d: %w", res.PlayerID, err)
				}
			}
			return "", nil
		})

	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *RoundsAPI) NextRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, a.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), a.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.NextRound(); err != nil {
				return "", err
			}
			if eng.GetStatus() == "finished" {
				return models.TournamentStatusFinished, nil
			}
			if err := eng.Pair(false); err != nil {
				return "", err
			}
			return "", nil
		})

	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *RoundsAPI) GetStandings(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), a.DB, id)
	if err != nil {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}
	if t.EngineState == nil {
		jsonResponse(w, http.StatusOK, []interface{}{})
		return
	}
	eng, err := swisstools.LoadTournament(t.EngineState)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "failed to load engine state")
		return
	}
	// Includes dropped players, ranked in place, matching the web page.
	jsonResponse(w, http.StatusOK, eng.GetFinalStandings())
}

// Helpers

type pairingResponse struct {
	PlayerA     int    `json:"player_a"`
	PlayerB     int    `json:"player_b"`
	PlayerAName string `json:"player_a_name"`
	PlayerBName string `json:"player_b_name"`
	PlayerAWins int    `json:"player_a_wins"`
	PlayerBWins int    `json:"player_b_wins"`
	Draws       int    `json:"draws"`
	IsBye       bool   `json:"is_bye"`
}

func formatPairings(eng *swisstools.Tournament, pairings []swisstools.Pairing) []pairingResponse {
	result := make([]pairingResponse, 0, len(pairings))
	for _, p := range pairings {
		pr := pairingResponse{
			PlayerA:     p.PlayerA(),
			PlayerB:     p.PlayerB(),
			PlayerAWins: p.PlayerAWins(),
			PlayerBWins: p.PlayerBWins(),
			Draws:       p.Draws(),
			IsBye:       p.PlayerB() == swisstools.BYE_OPPONENT_ID,
		}
		if player, ok := eng.GetPlayerById(p.PlayerA()); ok {
			pr.PlayerAName = player.Name
		}
		if player, ok := eng.GetPlayerById(p.PlayerB()); ok {
			pr.PlayerBName = player.Name
		}
		result = append(result, pr)
	}
	return result
}

// AmendResults corrects results in a Swiss round that has already been
// completed, including in a tournament that has already finished. Pairings are
// never changed: later rounds were played as paired, so only points, records
// and tiebreakers move.
//
// Co-organizer rather than Judge, unlike SubmitResults: on a finished
// tournament this rewrites the public career statistics of everyone who
// attended, which deserves the tier that starts and finishes the event.
func (a *RoundsAPI) AmendResults(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, a.DB, id, models.TierCoOrganizer) {
		return
	}
	round, err := strconv.Atoi(chi.URLParam(r, "round"))
	if err != nil || round < 1 {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}

	var batch resultBatch
	if err := decodeJSON(r, &batch); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(batch.Results) == 0 {
		jsonError(w, http.StatusBadRequest, "no results supplied")
		return
	}

	if err := amendRound(r, a.DB, id, round, false, batch.Results); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

// amendRound applies a batch of corrections to one round and rebuilds the
// statistics projection when the tournament already has one. Shared by the
// Swiss and playoff endpoints, and it calls the same internal/engine functions
// as the web form, so the two surfaces cannot disagree about what a correction
// does or about logging it.
func amendRound(r *http.Request, database *sql.DB, tournamentID int64, round int, playoff bool, entries []resultEntry) error {
	amendments := make([]engine.Amendment, len(entries))
	for i, e := range entries {
		amendments[i] = engine.Amendment{
			PlayerID: e.PlayerID,
			Wins:     e.Wins,
			Losses:   e.Losses,
			Draws:    e.Draws,
		}
	}
	var actorID int64
	if u := middleware.GetUser(r.Context()); u != nil {
		actorID = u.ID
	}
	correction := engine.Correction{
		TournamentID: tournamentID,
		Round:        round,
		ActorUserID:  actorID,
	}

	return engine.WithTournamentEngine(r.Context(), database, tournamentID,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			var err error
			if playoff {
				err = engine.AmendPlayoffRound(eng, correction, amendments)
			} else {
				err = engine.AmendSwissRound(eng, correction, amendments)
			}
			if err != nil {
				return "", err
			}
			// A tournament in 'playoff' has a projection too: finishing the
			// Swiss rounds passes through 'finished' before StartPlayoff moves
			// it on.
			if t.Status == models.TournamentStatusFinished || t.Status == models.TournamentStatusPlayoff {
				if err := engine.ReprojectResults(r.Context(), tx, t, eng); err != nil {
					return "", err
				}
			}
			// A correction never moves a tournament between states.
			return "", nil
		})
}

type pairingBatch struct {
	Pairings []pairingEntry `json:"pairings"`
}

type pairingEntry struct {
	PlayerA int `json:"player_a"`
	PlayerB int `json:"player_b"`
	Wins    int `json:"wins"`
	Losses  int `json:"losses"`
	Draws   int `json:"draws"`
}

// ReplaceRound replaces a whole Swiss round: who played whom and what each
// match scored. It is a PUT on the round resource that ListRound GETs, because
// it replaces that resource rather than patching part of it.
//
// A round is re-partitioned, not re-populated: the engine refuses a body whose
// participant set or bye count differs from the round being replaced, and
// leaves the round untouched when it does. Later rounds are never re-paired.
//
// Co-organizer rather than Judge, like the result corrections: on a finished
// tournament this rewrites the public career statistics of everyone who
// attended.
func (a *RoundsAPI) ReplaceRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, a.DB, id, models.TierCoOrganizer) {
		return
	}
	round, err := strconv.Atoi(chi.URLParam(r, "round"))
	if err != nil || round < 1 {
		jsonError(w, http.StatusNotFound, "not found")
		return
	}

	var batch pairingBatch
	if err := decodeJSON(r, &batch); err != nil {
		jsonError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(batch.Pairings) == 0 {
		jsonError(w, http.StatusBadRequest, "no pairings supplied")
		return
	}

	if err := replaceRound(r, a.DB, id, round, false, batch.Pairings); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

// replaceRound applies a whole-round replacement and rebuilds the statistics
// projection when the tournament already has one. Shared by the Swiss and
// playoff endpoints, and it calls the same internal/engine functions as the web
// form, so the two surfaces cannot disagree about what a re-partition does or
// about logging it.
func replaceRound(r *http.Request, database *sql.DB, tournamentID int64, round int, playoff bool, entries []pairingEntry) error {
	rows := make([]engine.Repairing, len(entries))
	for i, e := range entries {
		rows[i] = engine.Repairing{
			PlayerAID: e.PlayerA,
			PlayerBID: e.PlayerB,
			Wins:      e.Wins,
			Losses:    e.Losses,
			Draws:     e.Draws,
		}
	}
	var actorID int64
	if u := middleware.GetUser(r.Context()); u != nil {
		actorID = u.ID
	}
	correction := engine.Correction{
		TournamentID: tournamentID,
		Round:        round,
		ActorUserID:  actorID,
	}

	return engine.WithTournamentEngine(r.Context(), database, tournamentID,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			var err error
			if playoff {
				err = engine.RepairPlayoffRound(eng, correction, rows)
			} else {
				err = engine.RepairSwissRound(eng, correction, rows)
			}
			if err != nil {
				return "", err
			}
			// A tournament in 'playoff' has a projection too: finishing the
			// Swiss rounds passes through 'finished' before StartPlayoff moves
			// it on.
			if t.Status == models.TournamentStatusFinished || t.Status == models.TournamentStatusPlayoff {
				if err := engine.ReprojectResults(r.Context(), tx, t, eng); err != nil {
					return "", err
				}
			}
			// A correction never moves a tournament between states.
			return "", nil
		})
}
