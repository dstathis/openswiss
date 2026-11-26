package handlers

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"sort"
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

// participant is one player who can be selected into a slot of this round. The
// list is the round's own players, because a round is re-partitioned and never
// re-populated.
type participant struct {
	ID   int
	Name string
}

// editRow is one match as the correction page shows and submits it. Rows are
// addressed by index rather than by player, because the players in a row are
// exactly what this page can change.
type editRow struct {
	Index       int
	PlayerAID   int
	PlayerBID   int
	PlayerAName string
	PlayerBName string
	PlayerAWins int
	PlayerBWins int
	Draws       int
	IsBye       bool

	// Editable gates the result inputs. A bye is scored by the engine, and a
	// match whose result was never entered belongs on the live-round form -- but
	// both still get their player dropdowns, so the current round can be
	// re-paired before it is played.
	Editable bool
	Note     string
}

// editableRound is one round ready to be displayed, re-paired and re-scored.
// baseline is what the engine currently holds, kept to tell a result-only
// correction from a re-partition and an edited result from an untouched one.
type editableRound struct {
	Number       int
	Playoff      bool
	Label        string
	Rows         []editRow
	Participants []participant

	baseline []swisstools.RoundPairing
}

// roundLinks lists every round that has been paired, Swiss then bracket, for
// the manage page's history list. Rounds with no pairings are skipped:
// StartPlayoff pre-allocates the whole bracket, so its later rounds exist as
// empty slots long before they are played.
func roundLinks(eng *swisstools.Tournament) []RoundLink {
	var links []RoundLink
	for n := 1; n <= eng.GetCurrentRound(); n++ {
		pairings, err := eng.GetRoundPairings(n)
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
// engine.LiveRound; the engine's 0-based bracket index stays inside here.
func resolveEditableRound(eng *swisstools.Tournament, round int, playoff bool) (editableRound, error) {
	er := editableRound{Number: round, Playoff: playoff}

	if playoff {
		pl := eng.GetPlayoff()
		if pl == nil {
			return editableRound{}, fmt.Errorf("no playoff started")
		}
		pairings, err := eng.GetPlayoffRoundPairings(round - 1)
		if err != nil {
			return editableRound{}, err
		}
		er.baseline = pairings
		er.Label = export.PlayoffRoundName(len(pl.Rounds), round-1)
	} else {
		pairings, err := eng.GetRoundPairings(round)
		if err != nil {
			return editableRound{}, err
		}
		er.baseline = pairings
		er.Label = fmt.Sprintf("Round %d", round)
	}

	if len(er.baseline) == 0 {
		return editableRound{}, fmt.Errorf("round %d has no pairings", round)
	}

	name := func(id int) string {
		if p, ok := eng.GetPlayerById(id); ok {
			return p.Name
		}
		return ""
	}

	for i, p := range er.baseline {
		a, b := p.PlayerA, p.PlayerB
		aWins, bWins := p.PlayerAWins, p.PlayerBWins
		// Normalize the bye into slot B. RemovePlayerById can leave it in slot A
		// (see issue #6), and the engine only accepts a bye as PlayerB on the way
		// back in -- so a page that rendered it in slot A would offer a dropdown
		// facing nobody and then be rejected on save.
		if a == swisstools.BYE_OPPONENT_ID {
			a, b = b, a
			aWins, bWins = bWins, aWins
		}

		row := editRow{
			Index:       i,
			PlayerAID:   a,
			PlayerBID:   b,
			PlayerAName: name(a),
			PlayerAWins: max(aWins, 0),
			PlayerBWins: max(bWins, 0),
			Draws:       max(p.Draws, 0),
			IsBye:       b == swisstools.BYE_OPPONENT_ID,
		}
		if !row.IsBye {
			row.PlayerBName = name(b)
		}

		recorded := p.PlayerAWins != swisstools.UNINITIALIZED_RESULT &&
			p.PlayerBWins != swisstools.UNINITIALIZED_RESULT &&
			p.Draws != swisstools.UNINITIALIZED_RESULT
		switch {
		case row.IsBye:
			row.Editable, row.Note = false, "Bye"
		case !recorded:
			row.Editable, row.Note = false, "Not entered yet"
		default:
			row.Editable = true
		}
		er.Rows = append(er.Rows, row)
	}

	er.Participants = roundParticipants(er.Rows)
	return er, nil
}

// roundParticipants lists the round's players by name, for the slot dropdowns.
func roundParticipants(rows []editRow) []participant {
	seen := map[int]bool{}
	var out []participant
	for _, r := range rows {
		for _, p := range []participant{{r.PlayerAID, r.PlayerAName}, {r.PlayerBID, r.PlayerBName}} {
			if p.ID == swisstools.BYE_OPPONENT_ID || seen[p.ID] {
				continue
			}
			seen[p.ID] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// submissionFromForm reads the posted round back as engine rows. Every row is
// read, so the result is the whole proposed round -- which is what a
// re-partition has to be validated and applied as.
//
// A row the page did not make editable keeps whatever the engine already holds,
// including the "not played yet" sentinel, so re-pairing the current round does
// not force results to be invented for it.
func submissionFromForm(form url.Values, er editableRound) ([]engine.Repairing, error) {
	rows := make([]engine.Repairing, 0, len(er.Rows))

	for _, row := range er.Rows {
		i := strconv.Itoa(row.Index)

		playerA, ok := formInt(form, "pair_a_"+i)
		if !ok {
			return nil, fmt.Errorf("table %d: no player selected", row.Index+1)
		}
		playerB := swisstools.BYE_OPPONENT_ID
		if !row.IsBye {
			playerB, ok = formInt(form, "pair_b_"+i)
			if !ok {
				return nil, fmt.Errorf("table %d: no opponent selected", row.Index+1)
			}
		}

		out := engine.Repairing{PlayerAID: playerA, PlayerBID: playerB}

		switch {
		case row.IsBye:
			// The engine scores byes from config whatever is sent.
			out.Wins, out.Losses, out.Draws = row.PlayerAWins, row.PlayerBWins, row.Draws
		case !row.Editable:
			// Never played; leave it that way.
			out.Wins = swisstools.UNINITIALIZED_RESULT
			out.Losses = swisstools.UNINITIALIZED_RESULT
			out.Draws = swisstools.UNINITIALIZED_RESULT
		default:
			// The one check worth making here rather than leaving to the engine:
			// a blank field would be accepted as "not played", and the failure
			// would surface later from RecomputeStandings as "incomplete match
			// found in round N" -- correct, but a worse message than naming the
			// table. The browser blanks these when a pairing changes, so this is
			// also what makes re-entering a changed row mandatory.
			wins, okW := formInt(form, "wins_a_"+i)
			losses, okL := formInt(form, "wins_b_"+i)
			draws, okD := formInt(form, "draws_"+i)
			if !okW || !okL || !okD {
				return nil, fmt.Errorf("table %d: enter the result", row.Index+1)
			}
			out.Wins, out.Losses, out.Draws = wins, losses, draws
		}

		rows = append(rows, out)
	}
	return rows, nil
}

// repartitions reports whether the submission changes who played whom, as
// opposed to only what the result was. Slot order within a match does not
// count: A versus B and B versus A are the same match.
func repartitions(rows []engine.Repairing, baseline []swisstools.RoundPairing) bool {
	if len(rows) != len(baseline) {
		return true
	}
	for i, r := range rows {
		b := baseline[i]
		same := (r.PlayerAID == b.PlayerA && r.PlayerBID == b.PlayerB) ||
			(r.PlayerAID == b.PlayerB && r.PlayerBID == b.PlayerA)
		if !same {
			return true
		}
	}
	return false
}

// amendmentsFor returns the result changes in a submission that leaves the
// pairings alone, so an untouched form is a no-op and the audit log records
// only real corrections.
func amendmentsFor(rows []engine.Repairing, er editableRound) []engine.Amendment {
	var out []engine.Amendment
	for i, r := range rows {
		if !er.Rows[i].Editable {
			continue
		}
		b := er.baseline[i]
		// The baseline may hold this match the other way round; state it from
		// the submitted player A's point of view before comparing.
		wasWins, wasLosses := b.PlayerAWins, b.PlayerBWins
		if r.PlayerAID == b.PlayerB {
			wasWins, wasLosses = b.PlayerBWins, b.PlayerAWins
		}
		if r.Wins == wasWins && r.Losses == wasLosses && r.Draws == b.Draws {
			continue
		}
		out = append(out, engine.Amendment{
			PlayerID: r.PlayerAID,
			Wins:     r.Wins,
			Losses:   r.Losses,
			Draws:    r.Draws,
		})
	}
	return out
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

// EditRoundPage renders the correction form for one round: its pairings and its
// recorded results, both editable.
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

// AmendRound applies a round's corrections: a result fix, a re-partition of who
// played whom, or both at once.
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
			rows, err := submissionFromForm(r.Form, er)
			if err != nil {
				return "", err
			}

			correction := engine.Correction{
				TournamentID: t.ID,
				Round:        round,
				ActorUserID:  userID(user),
			}

			// A plain result fix stays on the narrower path that has been
			// running in production since the correction feature shipped; only a
			// change of opponents goes through a whole-round replacement. The
			// engine functions log the change either way.
			if repartitions(rows, er.baseline) {
				if playoff {
					err = engine.RepairPlayoffRound(eng, correction, rows)
				} else {
					err = engine.RepairSwissRound(eng, correction, rows)
				}
			} else {
				amendments := amendmentsFor(rows, er)
				if len(amendments) == 0 {
					return "", nil
				}
				if playoff {
					err = engine.AmendPlayoffRound(eng, correction, amendments)
				} else {
					err = engine.AmendSwissRound(eng, correction, amendments)
				}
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
