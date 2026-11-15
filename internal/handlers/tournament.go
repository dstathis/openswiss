package handlers

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/engine"
	"github.com/dstathis/openswiss/internal/markdown"
	"github.com/dstathis/openswiss/internal/middleware"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/swisstools"
	"github.com/go-chi/chi/v5"
)

type TournamentHandler struct {
	DB   *sql.DB
	Tmpl TemplateRenderer
}

type resolvedPairing struct {
	PlayerAID   int
	PlayerBID   int
	PlayerAName string
	PlayerBName string
	PlayerAWins int
	PlayerBWins int
	Draws       int
	IsBye       bool

	// Recorded reports that the pairing holds a real result rather than the
	// engine's "not played yet" sentinel. The display values above clamp that
	// sentinel to 0, so this is the only way to tell 0-0-0 from unplayed.
	Recorded bool

	// Editable and Note drive the shared result table template: Editable gates
	// the three result inputs, and Note is what replaces them when it is false.
	// The caller sets them, because the same pairing is editable on the
	// live-round form and not on the correction page for a round whose result
	// was never entered.
	Editable bool
	Note     string
}

func resolvePairings(eng *swisstools.Tournament, pairings []swisstools.Pairing) []resolvedPairing {
	resolved := make([]resolvedPairing, len(pairings))
	for i, p := range pairings {
		rp := resolvedPairing{
			PlayerAID:   p.PlayerA(),
			PlayerBID:   p.PlayerB(),
			PlayerAWins: max(p.PlayerAWins(), 0),
			PlayerBWins: max(p.PlayerBWins(), 0),
			Draws:       max(p.Draws(), 0),
			IsBye:       p.PlayerB() == swisstools.BYE_OPPONENT_ID,
			Recorded: p.PlayerAWins() != swisstools.UNINITIALIZED_RESULT &&
				p.PlayerBWins() != swisstools.UNINITIALIZED_RESULT &&
				p.Draws() != swisstools.UNINITIALIZED_RESULT,
		}
		// A bye is scored by the engine at pairing time and has nothing to
		// enter; everything else is editable on the live-round form.
		rp.Editable = !rp.IsBye
		if rp.IsBye {
			rp.Note = "Bye"
		}
		if player, ok := eng.GetPlayerById(p.PlayerA()); ok {
			rp.PlayerAName = player.Name
		}
		if player, ok := eng.GetPlayerById(p.PlayerB()); ok {
			rp.PlayerBName = player.Name
		}
		resolved[i] = rp
	}
	return resolved
}

// PreviewDescription renders a Markdown description to an HTML fragment for
// the live preview in the tournament create/edit forms. It touches neither
// the database nor any tournament state — the body is whatever the author is
// currently typing, and the response is thrown away when they navigate off.
func (h *TournamentHandler) PreviewDescription(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	desc := r.FormValue("description")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(markdown.ToHTML(&desc)))
}

func (h *TournamentHandler) Home(w http.ResponseWriter, r *http.Request) {
	tournaments, _ := db.ListUpcomingTournaments(r.Context(), h.DB, 20)
	h.Tmpl.ExecuteTemplate(w, "home.html", map[string]interface{}{
		"User":        middleware.GetUser(r.Context()),
		"Tournaments": tournaments,
	})
}

func (h *TournamentHandler) List(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	tournaments, _ := db.ListTournaments(r.Context(), h.DB, status, 1, 50)
	h.Tmpl.ExecuteTemplate(w, "tournaments.html", map[string]interface{}{
		"User":        middleware.GetUser(r.Context()),
		"Tournaments": tournaments,
		"Status":      status,
	})
}

func (h *TournamentHandler) Detail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	regs, _ := db.ListRegistrations(r.Context(), h.DB, id)

	user := middleware.GetUser(r.Context())
	var myReg *models.Registration
	if user != nil {
		for i := range regs {
			if regs[i].UserID != nil && *regs[i].UserID == user.ID {
				myReg = &regs[i]
				break
			}
		}
	}

	// Load engine for standings/pairings if in progress
	var standings []swisstools.PlayerStanding
	var pairings []resolvedPairing
	var currentRound int
	var pairingsLabel string
	var timer *models.RoundTimer
	var live engine.LiveRound
	var roundIsLive bool
	if len(t.EngineState) > 0 {
		eng, err := swisstools.LoadTournament(t.EngineState)
		if err == nil {
			// GetFinalStandings, not GetStandings: dropped players are shown
			// at the position their points earned them, so this page and a
			// player's own statistics never disagree about where they finished.
			standings = eng.GetFinalStandings()
			currentRound = eng.GetCurrentRound()
			pairings = resolvePairings(&eng, eng.GetRound())
			pairingsLabel = fmt.Sprintf("Round %d", currentRound)

			timer, live, roundIsLive = roundTimerFor(r, h.DB, t, &eng)
			if roundIsLive {
				// Label the pairings by the round actually being played. During
				// the playoff that is a bracket round, not the last Swiss round
				// -- which is what this page used to keep showing.
				pairingsLabel = live.Label
				if live.Playoff {
					pairings = resolvePairings(&eng, eng.GetPlayoffRound())
				}
			}
		}
	}

	tier, err := db.EffectiveTournamentTier(r.Context(), h.DB, t.ID, user)
	if err != nil {
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	canManage := tier.AtLeast(models.TierJudge)
	staff, _ := db.ListTournamentStaff(r.Context(), h.DB, id)
	h.Tmpl.ExecuteTemplate(w, "tournament_detail.html", map[string]interface{}{
		"User":           user,
		"Tournament":     t,
		"Registrations":  regs,
		"MyRegistration": myReg,
		"Standings":      standings,
		"Pairings":       pairings,
		"PairingsLabel":  pairingsLabel,
		"CurrentRound":   currentRound,
		"CanManage":      canManage,
		"Staff":          staff,

		// RoundIsLive gates the timer section entirely: with no round being
		// played there is nothing to time, so no markup is emitted. RoundTimer
		// is nil until a judge starts one, which keeps the section hidden
		// while still letting the poll reveal it without a page reload.
		"RoundIsLive": roundIsLive,
		"RoundTimer":  timer,
		"TimerLabel":  live.Label,
	})
}

func (h *TournamentHandler) NewPage(w http.ResponseWriter, r *http.Request) {
	h.Tmpl.ExecuteTemplate(w, "tournament_new.html", map[string]interface{}{
		"User": middleware.GetUser(r.Context()),
	})
}

func (h *TournamentHandler) Create(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	user := middleware.GetUser(r.Context())
	t := &models.Tournament{
		Name:            r.FormValue("name"),
		OrganizerID:     user.ID,
		RequireDecklist: r.FormValue("require_decklist") == "on",
		DecklistPublic:  r.FormValue("decklist_public") == "on",
		PointsWin:       3,
		PointsDraw:      1,
		PointsLoss:      0,
		Status:          models.TournamentStatusScheduled,
	}
	if desc := r.FormValue("description"); desc != "" {
		t.Description = &desc
	}
	if loc := r.FormValue("location"); loc != "" {
		t.Location = &loc
	}
	if sa := r.FormValue("scheduled_at"); sa != "" {
		if parsed, err := time.Parse("2006-01-02T15:04", sa); err == nil {
			t.ScheduledAt = &parsed
		}
	}
	if mp := r.FormValue("max_players"); mp != "" {
		if v, err := strconv.Atoi(mp); err == nil {
			t.MaxPlayers = v
		}
	}
	if nr := r.FormValue("num_rounds"); nr != "" {
		if v, err := strconv.Atoi(nr); err == nil {
			t.NumRounds = &v
		}
	}
	if rm := r.FormValue("round_minutes"); rm != "" {
		if v, err := strconv.Atoi(rm); err == nil && v > 0 && v <= maxRoundMinutes {
			t.RoundMinutes = &v
		}
	}
	if tc := r.FormValue("top_cut"); tc != "" {
		if v, err := strconv.Atoi(tc); err == nil {
			t.TopCut = v
		}
	}
	if pw := r.FormValue("points_win"); pw != "" {
		if v, err := strconv.Atoi(pw); err == nil {
			t.PointsWin = v
		}
	}
	if pd := r.FormValue("points_draw"); pd != "" {
		if v, err := strconv.Atoi(pd); err == nil {
			t.PointsDraw = v
		}
	}
	if pl := r.FormValue("points_loss"); pl != "" {
		if v, err := strconv.Atoi(pl); err == nil {
			t.PointsLoss = v
		}
	}

	if err := db.CreateTournament(r.Context(), h.DB, t); err != nil {
		h.Tmpl.ExecuteTemplate(w, "tournament_new.html", map[string]interface{}{
			"User":  user,
			"Error": "Failed to create tournament.",
		})
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d", t.ID), http.StatusSeeOther)
}

func (h *TournamentHandler) EditTournament(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierCoOrganizer) {
		return
	}
	if t.Status != models.TournamentStatusScheduled && t.Status != models.TournamentStatusRegistrationOpen {
		http.Error(w, "Cannot edit a tournament that has already started", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	t.Name = r.FormValue("name")
	t.RequireDecklist = r.FormValue("require_decklist") == "on"
	t.DecklistPublic = r.FormValue("decklist_public") == "on"
	if desc := r.FormValue("description"); desc != "" {
		t.Description = &desc
	} else {
		t.Description = nil
	}
	if loc := r.FormValue("location"); loc != "" {
		t.Location = &loc
	} else {
		t.Location = nil
	}
	if sa := r.FormValue("scheduled_at"); sa != "" {
		if parsed, err := time.Parse("2006-01-02T15:04", sa); err == nil {
			t.ScheduledAt = &parsed
		}
	} else {
		t.ScheduledAt = nil
	}
	if mp := r.FormValue("max_players"); mp != "" {
		if v, err := strconv.Atoi(mp); err == nil {
			t.MaxPlayers = v
		}
	}
	if nr := r.FormValue("num_rounds"); nr != "" {
		if v, err := strconv.Atoi(nr); err == nil {
			t.NumRounds = &v
		}
	} else {
		t.NumRounds = nil
	}
	if rm := r.FormValue("round_minutes"); rm != "" {
		if v, err := strconv.Atoi(rm); err == nil && v > 0 && v <= maxRoundMinutes {
			t.RoundMinutes = &v
		}
	} else {
		t.RoundMinutes = nil
	}
	if tc := r.FormValue("top_cut"); tc != "" {
		if v, err := strconv.Atoi(tc); err == nil {
			t.TopCut = v
		}
	}
	if pw := r.FormValue("points_win"); pw != "" {
		if v, err := strconv.Atoi(pw); err == nil {
			t.PointsWin = v
		}
	}
	if pd := r.FormValue("points_draw"); pd != "" {
		if v, err := strconv.Atoi(pd); err == nil {
			t.PointsDraw = v
		}
	}
	if pl := r.FormValue("points_loss"); pl != "" {
		if v, err := strconv.Atoi(pl); err == nil {
			t.PointsLoss = v
		}
	}

	if err := db.UpdateTournament(r.Context(), h.DB, t); err != nil {
		http.Error(w, "Failed to update tournament", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

// manageData assembles everything tournament_manage.html needs. It is shared
// with Delete, which re-renders this page when the confirmation phrase does not
// match -- a mistyped phrase is an ordinary user slip and deserves the form
// back with an error on it, not a bare status page.
func (h *TournamentHandler) manageData(r *http.Request, t *models.Tournament, tier models.TournamentTier) map[string]interface{} {
	user := middleware.GetUser(r.Context())
	regs, _ := db.ListRegistrations(r.Context(), h.DB, t.ID)

	var standings []swisstools.PlayerStanding
	var pairings []resolvedPairing
	var currentRound int
	var playoffStatus string
	var playoffPairings []resolvedPairing
	var timer *models.RoundTimer
	var live engine.LiveRound
	var roundIsLive bool
	var rounds []RoundLink
	if len(t.EngineState) > 0 {
		eng, err := swisstools.LoadTournament(t.EngineState)
		if err == nil {
			rounds = roundLinks(&eng)
			// GetFinalStandings, not GetStandings: dropped players are shown
			// at the position their points earned them, so this page and a
			// player's own statistics never disagree about where they finished.
			standings = eng.GetFinalStandings()
			pairings = resolvePairings(&eng, eng.GetRound())
			currentRound = eng.GetCurrentRound()
			playoffStatus = eng.GetPlayoffStatus()
			playoffPairings = resolvePairings(&eng, eng.GetPlayoffRound())
			timer, live, roundIsLive = roundTimerFor(r, h.DB, t, &eng)
		}
	}

	return map[string]interface{}{
		"User":            user,
		"Tournament":      t,
		"Registrations":   regs,
		"Standings":       standings,
		"Pairings":        pairings,
		"CurrentRound":    currentRound,
		"PlayoffStatus":   playoffStatus,
		"PlayoffPairings": playoffPairings,
		"IsAdmin":         tier == models.TierAdmin,

		// Round history, for correcting a result in a round that is already
		// complete. Co-organizer because on a finished tournament a correction
		// rewrites the public career statistics of everyone who attended, so
		// the control never renders for someone who would only get a 403.
		"Rounds":   rounds,
		"CanAmend": tier.AtLeast(models.TierCoOrganizer),

		// The timer controls live only on this page. RoundIsLive gates them,
		// since a tournament between rounds has nothing to time.
		"RoundIsLive": roundIsLive,
		"RoundTimer":  timer,
		"TimerLabel":  live.Label,
		// Mirrors Delete's own checks so the control never renders for
		// someone who would only get a 403 from pressing it.
		"CanDelete":           tier == models.TierAdmin && models.CanDeleteTournament(user, t.Status),
		"DeleteConfirmPhrase": deleteConfirmPhrase,
	}
}

func (h *TournamentHandler) ManagePage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierJudge) {
		return
	}
	tier, _ := db.EffectiveTournamentTier(r.Context(), h.DB, t.ID, middleware.GetUser(r.Context()))
	h.Tmpl.ExecuteTemplate(w, "tournament_manage.html", h.manageData(r, t, tier))
}

func (h *TournamentHandler) OpenRegistration(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierCoOrganizer) {
		return
	}
	if t.Status != models.TournamentStatusScheduled {
		http.Error(w, "Tournament is not in scheduled state", http.StatusBadRequest)
		return
	}
	db.UpdateTournamentStatus(r.Context(), h.DB, id, models.TournamentStatusRegistrationOpen)
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

// deleteConfirmPhrase is what the Delete Tournament form makes the user type
// out. It is checked server-side: the browser confirm() this replaced was
// trivially bypassed by a hand-made POST, and deletion is irrecoverable.
const deleteConfirmPhrase = "I want to permanently delete the tournament."

// Delete permanently removes a tournament at any stage. The row is hard
// deleted; FK cascades take the registrations, staff grants, and the
// tournament_results / matches projection with it, which is what makes the
// event disappear from every player's statistics page. Nothing restores it but
// a database backup.
func (h *TournamentHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierAdmin) {
		return
	}
	if !models.CanDeleteTournament(middleware.GetUser(r.Context()), t.Status) {
		http.Error(w, "Deleting a tournament that has already started requires a site administrator", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if r.FormValue("confirm") != deleteConfirmPhrase {
		// Hand the page back with the form on it rather than a bare status
		// page: typing a sentence by hand is easy to get slightly wrong, and
		// a dead end with a browser Back button is a poor answer to a typo.
		//
		// The attempt is deliberately not echoed back into the input. Showing
		// a near-miss phrase pre-filled would put deletion one click away,
		// which is the opposite of what making the user type it is for.
		//
		// Still a 400: the request was refused and nothing changed.
		tier, _ := db.EffectiveTournamentTier(r.Context(), h.DB, t.ID, middleware.GetUser(r.Context()))
		data := h.manageData(r, t, tier)
		data["DeleteError"] = "That did not match. To delete this tournament, type the phrase exactly: " + deleteConfirmPhrase
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		h.Tmpl.ExecuteTemplate(w, "tournament_manage.html", data)
		return
	}
	if err := db.DeleteTournament(r.Context(), h.DB, id); err != nil {
		http.Error(w, "Failed to delete tournament", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/tournaments", http.StatusSeeOther)
}

func (h *TournamentHandler) Register(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if t.Status != models.TournamentStatusRegistrationOpen {
		http.Error(w, "Registration is not open", http.StatusBadRequest)
		return
	}
	user := middleware.GetUser(r.Context())

	if t.MaxPlayers > 0 {
		count, _ := db.CountRegistrations(r.Context(), h.DB, id)
		if count >= t.MaxPlayers {
			http.Error(w, "Tournament is full", http.StatusBadRequest)
			return
		}
	}

	if t.RequireDecklist {
		db.CreatePendingRegistration(r.Context(), h.DB, id, user.ID, user.DisplayName)
	} else {
		db.CreateRegistration(r.Context(), h.DB, id, user.ID, user.DisplayName)
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d", id), http.StatusSeeOther)
}

func (h *TournamentHandler) Unregister(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if t.Status != models.TournamentStatusRegistrationOpen {
		http.Error(w, "Cannot unregister after tournament started", http.StatusBadRequest)
		return
	}
	user := middleware.GetUser(r.Context())
	db.DeleteRegistration(r.Context(), h.DB, id, user.ID)
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d", id), http.StatusSeeOther)
}

func (h *TournamentHandler) DecklistPage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	user := middleware.GetUser(r.Context())
	reg, err := db.GetRegistration(r.Context(), h.DB, id, user.ID)
	if err != nil {
		http.Error(w, "Not registered", http.StatusNotFound)
		return
	}
	t, _ := db.GetTournament(r.Context(), h.DB, id)

	var deckText string
	if reg.Decklist != nil {
		var dl swisstools.Decklist
		if json.Unmarshal(reg.Decklist, &dl) == nil {
			deckText = formatDecklist(dl)
		}
	}

	h.Tmpl.ExecuteTemplate(w, "decklist.html", map[string]interface{}{
		"User":       user,
		"Tournament": t,
		"DeckText":   deckText,
	})
}

func (h *TournamentHandler) SubmitDecklist(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	user := middleware.GetUser(r.Context())
	deckText := r.FormValue("decklist")
	dl := parseDecklist(deckText)
	data, _ := json.Marshal(dl)
	db.UpdateRegistrationDecklist(r.Context(), h.DB, id, user.ID, data)
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d", id), http.StatusSeeOther)
}

func (h *TournamentHandler) Start(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierCoOrganizer) {
		return
	}

	regs, _ := db.ListRegistrations(r.Context(), h.DB, id)

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if t.Status != models.TournamentStatusRegistrationOpen && t.Status != models.TournamentStatusScheduled {
				return "", fmt.Errorf("tournament cannot be started from state %s", t.Status)
			}

			// Initialize the engine: add all confirmed players, start tournament
			state, err := engine.InitTournamentEngine(r.Context(), tx, t, regs)
			if err != nil {
				return "", err
			}

			// We need to load the initialized state into eng
			newEng, err := swisstools.LoadTournament(state)
			if err != nil {
				return "", err
			}
			*eng = newEng
			return models.TournamentStatusInProgress, nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) SubmitResults(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierJudge) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			// Parse results from form: wins_a_<playerID>, wins_b_<playerID>, draws_<playerID>
			for key := range r.Form {
				if !strings.HasPrefix(key, "wins_a_") {
					continue
				}
				playerIDStr := strings.TrimPrefix(key, "wins_a_")
				playerID, err := strconv.Atoi(playerIDStr)
				if err != nil {
					continue
				}
				wins, _ := strconv.Atoi(r.FormValue("wins_a_" + playerIDStr))
				losses, _ := strconv.Atoi(r.FormValue("wins_b_" + playerIDStr))
				draws, _ := strconv.Atoi(r.FormValue("draws_" + playerIDStr))
				if err := eng.AddResult(playerID, wins, losses, draws); err != nil {
					return "", fmt.Errorf("adding result for player %d: %w", playerID, err)
				}
			}
			return "", nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) NextRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.NextRound(); err != nil {
				return "", err
			}
			// Check if tournament auto-finished (max rounds reached)
			if eng.GetStatus() == "finished" {
				return models.TournamentStatusFinished, nil
			}
			if err := eng.Pair(false); err != nil {
				return "", err
			}
			return "", nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) RepairRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.Pair(true); err != nil {
				return "", err
			}
			return "", nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) Finish(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			if err := eng.FinishTournament(); err != nil {
				return "", err
			}
			if t.TopCut > 0 {
				return models.TournamentStatusFinished, nil
			}
			return models.TournamentStatusFinished, nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

// AddPlayer manually adds a guest player (no user account) to a tournament.
// Pre-tournament (scheduled / registration_open) it writes a guest registration
// only; mid-tournament (in_progress) it also adds the player to the engine and
// records the engine_player_id back onto the registration row.
func (h *TournamentHandler) AddPlayer(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	playerName := strings.TrimSpace(r.FormValue("player_name"))
	if playerName == "" {
		http.Error(w, "player name is required", http.StatusBadRequest)
		return
	}

	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierCoOrganizer) {
		return
	}
	switch t.Status {
	case models.TournamentStatusScheduled,
		models.TournamentStatusRegistrationOpen,
		models.TournamentStatusInProgress:
	default:
		http.Error(w, "cannot add players in this tournament state", http.StatusBadRequest)
		return
	}

	reg, err := db.CreateGuestRegistration(r.Context(), h.DB, id, playerName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Mid-tournament: also push into the engine and record engine_player_id.
	if t.Status == models.TournamentStatusInProgress {
		err := engine.WithTournamentEngine(r.Context(), h.DB, id,
			func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
				if err := eng.AddPlayer(reg.DisplayName); err != nil {
					return "", err
				}
				playerID, ok := eng.GetPlayerID(reg.DisplayName)
				if !ok {
					return "", fmt.Errorf("player %s not found after adding", reg.DisplayName)
				}
				return "", db.UpdateRegistrationEnginePlayerID(r.Context(), tx, reg.ID, playerID)
			})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

// DropPlayer removes a player from a tournament. Form takes either
// `registration_id` (pre-tournament: deletes the row outright) or `player_id`
// (mid-tournament: removes from engine and marks registration dropped).
func (h *TournamentHandler) DropPlayer(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierJudge) {
		return
	}

	// Pre-tournament: delete the registration row outright.
	if regIDStr := r.FormValue("registration_id"); regIDStr != "" {
		regID, err := strconv.ParseInt(regIDStr, 10, 64)
		if err != nil {
			http.Error(w, "Invalid registration ID", http.StatusBadRequest)
			return
		}
		if t.Status != models.TournamentStatusScheduled && t.Status != models.TournamentStatusRegistrationOpen {
			http.Error(w, "use player_id to drop after start", http.StatusBadRequest)
			return
		}
		if err := db.DeleteRegistrationByID(r.Context(), h.DB, regID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
		return
	}

	playerID, err := strconv.Atoi(r.FormValue("player_id"))
	if err != nil {
		http.Error(w, "Invalid player ID", http.StatusBadRequest)
		return
	}

	err = engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			return "", eng.RemovePlayerById(playerID)
		})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if reg, err := db.GetRegistrationByEnginePlayerID(r.Context(), h.DB, id, playerID); err == nil {
		db.UpdateRegistrationStatusByID(r.Context(), h.DB, reg.ID, models.RegistrationStatusDropped)
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) StartPlayoff(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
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
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) PlayoffResults(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierJudge) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
		func(tx *sql.Tx, t *models.Tournament, eng *swisstools.Tournament) (string, error) {
			for key := range r.Form {
				if !strings.HasPrefix(key, "wins_a_") {
					continue
				}
				playerIDStr := strings.TrimPrefix(key, "wins_a_")
				playerID, err := strconv.Atoi(playerIDStr)
				if err != nil {
					continue
				}
				wins, _ := strconv.Atoi(r.FormValue("wins_a_" + playerIDStr))
				losses, _ := strconv.Atoi(r.FormValue("wins_b_" + playerIDStr))
				draws, _ := strconv.Atoi(r.FormValue("draws_" + playerIDStr))
				if err := eng.AddPlayoffResult(playerID, wins, losses, draws); err != nil {
					return "", fmt.Errorf("adding playoff result for player %d: %w", playerID, err)
				}
			}
			return "", nil
		})

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) NextPlayoffRound(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if !middleware.AuthorizeTournament(w, r, h.DB, id, models.TierCoOrganizer) {
		return
	}

	err := engine.WithTournamentEngine(r.Context(), h.DB, id,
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
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

func (h *TournamentHandler) RequestDrop(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	user := middleware.GetUser(r.Context())
	db.UpdateRegistrationStatus(r.Context(), h.DB, id, user.ID, models.RegistrationStatusDropped)
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// OrganizerDecklistPage renders the decklist editor for any registration in a
// tournament the organizer manages. Works for both real-user and guest rows.
func (h *TournamentHandler) OrganizerDecklistPage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	regID, err := strconv.ParseInt(chi.URLParam(r, "regID"), 10, 64)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierJudge) {
		return
	}
	user := middleware.GetUser(r.Context())
	reg, err := db.GetRegistrationByID(r.Context(), h.DB, regID)
	if err != nil || reg.TournamentID != id {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	var deckText string
	if reg.Decklist != nil {
		var dl swisstools.Decklist
		if json.Unmarshal(reg.Decklist, &dl) == nil {
			deckText = formatDecklist(dl)
		}
	}

	h.Tmpl.ExecuteTemplate(w, "organizer_decklist.html", map[string]interface{}{
		"User":         user,
		"Tournament":   t,
		"Registration": reg,
		"DeckText":     deckText,
	})
}

func (h *TournamentHandler) OrganizerSubmitDecklist(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	regID, err := strconv.ParseInt(chi.URLParam(r, "regID"), 10, 64)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	t, err := db.GetTournament(r.Context(), h.DB, id)
	if err != nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if !middleware.AuthorizeTournament(w, r, h.DB, t.ID, models.TierJudge) {
		return
	}
	reg, err := db.GetRegistrationByID(r.Context(), h.DB, regID)
	if err != nil || reg.TournamentID != id {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	dl := parseDecklist(r.FormValue("decklist"))
	data, _ := json.Marshal(dl)
	if err := db.UpdateRegistrationDecklistByID(r.Context(), h.DB, regID, data); err != nil {
		http.Error(w, "Failed to save decklist", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/tournaments/%d/manage", id), http.StatusSeeOther)
}

// Helpers

func parseDecklist(text string) swisstools.Decklist {
	dl := swisstools.Decklist{
		Main:      map[string]int{},
		Sideboard: map[string]int{},
	}
	inSideboard := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.EqualFold(line, "sideboard") {
			if strings.EqualFold(line, "sideboard") {
				inSideboard = true
			}
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) != 2 {
			continue
		}
		qty, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		name := strings.TrimSpace(parts[1])
		if inSideboard {
			dl.Sideboard[name] = qty
		} else {
			dl.Main[name] = qty
		}
	}
	return dl
}

func formatDecklist(dl swisstools.Decklist) string {
	var sb strings.Builder
	for name, qty := range dl.Main {
		fmt.Fprintf(&sb, "%d %s\n", qty, name)
	}
	if len(dl.Sideboard) > 0 {
		sb.WriteString("\nSideboard\n")
		for name, qty := range dl.Sideboard {
			fmt.Fprintf(&sb, "%d %s\n", qty, name)
		}
	}
	return sb.String()
}
