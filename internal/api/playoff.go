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

type PlayoffAPI struct {
	DB *sql.DB
}

func (a *PlayoffAPI) Start(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, a.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), a.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if t.TopCut <= 0 {
				return "", fmt.Errorf("tournament has no top cut configured")
			}
			if err := eng.StartPlayoff(t.TopCut); err != nil {
				return "", err
			}
			return models.TournamentStatusPlayoff, nil
		})

	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *PlayoffAPI) Get(w http.ResponseWriter, r *http.Request) {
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
	playoff := eng.GetPlayoff()
	if playoff == nil {
		jsonError(w, http.StatusBadRequest, "no playoff started")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"status":        eng.GetPlayoffStatus(),
		"current_round": playoff.CurrentRound,
		"seeds":         playoff.Seeds,
		"finished":      playoff.Finished,
	})
}

func (a *PlayoffAPI) GetCurrentRound(w http.ResponseWriter, r *http.Request) {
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
	pairings := eng.GetPlayoffRound()
	if pairings == nil {
		jsonError(w, http.StatusBadRequest, "no playoff started")
		return
	}
	jsonResponse(w, http.StatusOK, map[string]interface{}{
		"pairings": formatPairings(&eng, pairings),
	})
}

func (a *PlayoffAPI) SubmitResults(w http.ResponseWriter, r *http.Request) {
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
				if err := eng.AddPlayoffResult(res.PlayerID, res.Wins, res.Losses, res.Draws); err != nil {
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

func (a *PlayoffAPI) NextRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, a.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), a.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.NextPlayoffRound(); err != nil {
				return "", err
			}
			if eng.GetPlayoffStatus() == "finished" {
				return models.TournamentStatusFinished, nil
			}
			return "", nil
		})

	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

// AmendResults corrects results in a playoff round the bracket has already
// advanced past, including one in a playoff that has finished.
//
// The bracket itself is never rebuilt. Later rounds keep the players who
// actually played them even when a correction flips who won this match, because
// those matches really were played between those two people.
//
// round is 1-based, matching the Swiss endpoints and matches.round; the engine's
// 0-based bracket index is an internal detail of internal/engine.
func (a *PlayoffAPI) AmendResults(w http.ResponseWriter, r *http.Request) {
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

	if err := amendRound(r, a.DB, id, round, true, batch.Results); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ReplaceRound replaces a whole bracket round: who played whom and what each
// match scored, including for a round the bracket has already advanced past and
// one in a finished playoff.
//
// The bracket itself is never rebuilt — later rounds keep the players who
// actually played them — and byes are not supported in the playoff. round is
// 1-based here, matching the Swiss endpoints and matches.round.
func (a *PlayoffAPI) ReplaceRound(w http.ResponseWriter, r *http.Request) {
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

	if err := replaceRound(r, a.DB, id, round, true, batch.Pairings); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	jsonResponse(w, http.StatusOK, map[string]string{"status": "ok"})
}
