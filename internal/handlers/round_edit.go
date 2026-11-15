package handlers

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/engine"
	"github.com/dstathis/openswiss/internal/export"
	"github.com/dstathis/openswiss/internal/middleware"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/swisstools"
	"github.com/go-chi/chi/v5"
)

// RoundLink is one entry in the manage page's round history list: enough to
// label a round and link to its edit page, without loading its pairings.
type RoundLink struct {
	Number  int
	Playoff bool
	Label   string
}

// editableRound is one round ready to be displayed and corrected. raw is kept
// alongside the display pairings because the display values clamp the engine's
// -1 "no result" sentinel to 0, and comparing a submission against a clamped
// value cannot tell "unchanged" from "0-0-0 entered on an empty match".
type editableRound struct {
	Number   int
	Playoff  bool
	Label    string
	Pairings []resolvedPairing

	raw []swisstools.Pairing
}

// roundLinks lists every round that has been paired, Swiss then bracket, for
// the manage page's history list. Rounds with no pairings are skipped:
// StartPlayoff pre-allocates the whole bracket, so its later rounds exist as
// empty slots long before they are played.
func roundLinks(eng *swisstools.Tournament) []RoundLink {
	var links []RoundLink
	for n := 1; n <= eng.GetCurrentRound(); n++ {
		pairings, err := eng.GetRoundByNumber(n)
		if err != nil || len(pairings) == 0 {
			continue
		}
		links = append(links, RoundLink{Number: n, Label: fmt.Sprintf("Round %d", n)})
	}
	if pl := eng.GetPlayoff(); pl != nil {
		for i, round := range pl.Rounds {
			if len(round) == 0 {
				continue
			}
			links = append(links, RoundLink{
				Number:  i + 1,
				Playoff: true,
				// Same helper the live round, the stats projection and the OTR
				// export use, so a match is named identically everywhere.
				Label: export.PlayoffRoundName(len(pl.Rounds), i),
			})
		}
	}
	return links
}

// resolveEditableRound loads one round for display or correction. round is
// 1-based for both Swiss and bracket rounds, matching RoundLink and
// engine.LiveRound.
func resolveEditableRound(eng *swisstools.Tournament, round int, playoff bool) (editableRound, error) {
	er := editableRound{Number: round, Playoff: playoff}

	if playoff {
		pl := eng.GetPlayoff()
		if pl == nil {
			return editableRound{}, fmt.Errorf("no playoff started")
		}
		pairings, err := eng.GetPlayoffRoundByNumber(round - 1)
		if err != nil {
			return editableRound{}, err
		}
		er.raw = pairings
		er.Label = export.PlayoffRoundName(len(pl.Rounds), round-1)
	} else {
		pairings, err := eng.GetRoundByNumber(round)
		if err != nil {
			return editableRound{}, err
		}
		er.raw = pairings
		er.Label = fmt.Sprintf("Round %d", round)
	}

	if len(er.raw) == 0 {
		return editableRound{}, fmt.Errorf("round %d has no pairings", round)
	}

	er.Pairings = resolvePairings(eng, er.raw)
	for i := range er.Pairings {
		p := &er.Pairings[i]
		switch {
		// Testing both sides rather than trusting IsBye: RemovePlayerById can
		// leave the bye in slot A (see issue #6), and offering result inputs
		// for a match against nobody is worse here than on a live round.
		case p.IsBye || p.PlayerAID == swisstools.BYE_OPPONENT_ID || p.PlayerBID == swisstools.BYE_OPPONENT_ID:
			p.Editable, p.Note = false, "Bye"
		// This page corrects results that were recorded. A match still waiting
		// for its first entry belongs on the live-round form, and offering it
		// here would silently do nothing on submit.
		case !p.Recorded:
			p.Editable, p.Note = false, "Not entered yet"
		default:
			p.Editable, p.Note = true, ""
		}
	}
	return er, nil
}

// amendmentsFromForm builds one amendment per pairing whose posted values
// differ from the stored ones, using the same wins_a_/wins_b_/draws_ keys keyed
// on player A that the live-round results form uses. Amendments are therefore
// always stated from player A's point of view.
//
// Comparing rather than rewriting every row matters three times over: an
// untouched round is left alone, the audit log records only real corrections,
// and a bracket match that has not been played cannot be submitted as the drawn
// 0-0 result its empty inputs would otherwise produce.
func amendmentsFromForm(form url.Values, er editableRound) []engine.Amendment {
	var changes []engine.Amendment
	for i, p := range er.Pairings {
		// resolveEditableRound has already cleared Editable for byes and for
		// matches whose result was never entered, so this one test covers both.
		if !p.Editable {
			continue
		}

		suffix := strconv.Itoa(p.PlayerAID)
		wins, okWins := formInt(form, "wins_a_"+suffix)
		losses, okLosses := formInt(form, "wins_b_"+suffix)
		draws, okDraws := formInt(form, "draws_"+suffix)
		if !okWins || !okLosses || !okDraws {
			// Row absent or unparseable in this submission: leave it as it is
			// rather than reading a missing field as a zero.
			continue
		}

		raw := er.raw[i]
		if wins == raw.PlayerAWins() && losses == raw.PlayerBWins() && draws == raw.Draws() {
			continue
		}

		changes = append(changes, engine.Amendment{
			PlayerID: p.PlayerAID,
			Wins:     wins,
			Losses:   losses,
			Draws:    draws,
		})
	}
	return changes
}

func formInt(form url.Values, key string) (int, bool) {
	raw, ok := form[key]
	if !ok || len(raw) == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(raw[0])
	if err != nil {
		return 0, false
	}
	return n, true
}

// parseRoundRequest resolves the tournament, the round number and the bracket
// flag shared by both correction handlers, writing the error response itself.
// Correcting a completed round is Co-organizer tier rather than Judge: on a
// finished tournament it rewrites the public career statistics of everyone who
// attended, which deserves the same tier that starts and finishes the event.
func (h *TournamentHandler) parseRoundRequest(w http.ResponseWriter, r *http.Request) (*models.Tournament, int, bool, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return nil, 0, false, false
	}
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return nil, 0, false, false
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierCoOrganizer) {
		return nil, 0, false, false
	}
	round, err := strconv.Atoi(chi.URLParam(r, "round"))
	if err != nil || round < 1 {
		http.Error(w, "Not found", http.StatusNotFound)
		return nil, 0, false, false
	}
	if len(t.EngineState) == 0 {
		http.Error(w, "Tournament has not started", http.StatusBadRequest)
		return nil, 0, false, false
	}
	return t, round, r.URL.Query().Get("playoff") == "1", true
}

// EditRoundPage renders the result-correction form for one completed round.
func (h *TournamentHandler) EditRoundPage(w http.ResponseWriter, r *http.Request) {
	t, round, playoff, ok := h.parseRoundRequest(w, r)
	if !ok {
		return
	}

	eng, err := swisstools.LoadTournament(t.EngineState)
	if err != nil {
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	er, err := resolveEditableRound(&eng, round, playoff)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	h.Tmpl.ExecuteTemplate(w, "round_edit.html", map[string]interface{}{
		"User":       middleware.GetUser(r.Context()),
		"Tournament": t,
		"Round":      er,
		// Both drive the confirmation wording only. A finished tournament has a
		// published projection behind it; a bracket round the playoff has moved
		// past keeps the players who actually played the rounds after it.
		"TournamentFinished": t.Status == models.TournamentStatusFinished,
		"RoundAdvanced":      roundAdvanced(&eng, round, playoff),
	})
}

// roundAdvanced reports that the tournament has moved on past this round, so a
// correction is rewriting settled history rather than the round in play.
func roundAdvanced(eng *swisstools.Tournament, round int, playoff bool) bool {
	if playoff {
		pl := eng.GetPlayoff()
		if pl == nil {
			return false
		}
		return pl.Finished || round-1 < pl.CurrentRound
	}
	return eng.GetStatus() == "finished" || round < eng.GetCurrentRound()
}

// AmendRound applies corrections to one round's recorded results.
func (h *TournamentHandler) AmendRound(w http.ResponseWriter, r *http.Request) {
	t, round, playoff, ok := h.parseRoundRequest(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	user := middleware.GetUser(r.Context())

	err := engine.WithTournamentEngine(r.Context(), h.DB, t.ID,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			er, err := resolveEditableRound(eng, round, playoff)
			if err != nil {
				return "", err
			}
			amendments := amendmentsFromForm(r.Form, er)
			if len(amendments) == 0 {
				return "", nil
			}

			// AmendSwissRound / AmendPlayoffRound log the correction themselves,
			// so this path and the REST endpoint record it identically.
			correction := engine.Correction{
				TournamentID: t.ID,
				Round:        round,
				ActorUserID:  userID(user),
			}
			if playoff {
				err = engine.AmendPlayoffRound(eng, correction, amendments)
			} else {
				err = engine.AmendSwissRound(eng, correction, amendments)
			}
			if err != nil {
				return "", err
			}

			// Rebuild the statistics projection when one already exists. A
			// tournament in 'playoff' has one too: finishing the Swiss rounds
			// passes through 'finished' before StartPlayoff moves it on.
			if t.Status == models.TournamentStatusFinished || t.Status == models.TournamentStatusPlayoff {
				if err := engine.ReprojectResults(r.Context(), tx, t, eng); err != nil {
					return "", err
				}
			}

			// A correction never moves a tournament between states.
			return "", nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", t.ID), http.StatusSeeOther)
}

func userID(u *models.User) int64 {
	if u == nil {
		return 0
	}
	return u.ID
}
