//go:build integration

package engine

import (
	"context"
	"database/sql"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/models"
	st "github.com/dstathis/swisstools"
)

// finishedTournament builds a tournament with `n` registered users, plays one
// round, and finishes it through WithTournamentEngine -- the same path the
// handlers and API use. Returns the tournament and its users.
func finishedTournament(t *testing.T, database *sql.DB, prefix string, n int) (*models.Tournament, []*models.User) {
	t.Helper()
	ctx := context.Background()

	org, err := db.CreateUser(ctx, database, prefix+"-org@example.com", prefix+"Org", "hash")
	if err != nil {
		t.Fatalf("create organizer: %v", err)
	}
	rounds := 1
	tourn := &models.Tournament{
		Name:        prefix + " Cup",
		MaxPlayers:  16,
		NumRounds:   &rounds,
		PointsWin:   3,
		PointsDraw:  1,
		PointsLoss:  0,
		Status:      models.TournamentStatusRegistrationOpen,
		OrganizerID: org.ID,
	}
	if err := db.CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}

	var users []*models.User
	for i := 0; i < n; i++ {
		name := prefix + string(rune('A'+i))
		u, err := db.CreateUser(ctx, database, prefix+string(rune('a'+i))+"@example.com", name, "hash")
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		if _, err := db.CreateRegistration(ctx, database, tourn.ID, u.ID, u.DisplayName); err != nil {
			t.Fatalf("register: %v", err)
		}
		users = append(users, u)
	}

	// Start: initialise the engine from the registrations.
	regs, _ := db.ListRegistrations(ctx, database, tourn.ID)
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	state, err := InitTournamentEngine(ctx, tx, tourn, regs)
	if err != nil {
		t.Fatalf("InitTournamentEngine: %v", err)
	}
	if err := db.UpdateTournamentEngineState(ctx, tx, tourn.ID, models.TournamentStatusInProgress, state); err != nil {
		t.Fatalf("save state: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Play round 1 and finish, through the same wrapper the app uses.
	err = WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tr *models.Tournament, eng *st.Tournament) (string, error) {
			for _, p := range eng.GetRound() {
				if p.PlayerB() != st.BYE_OPPONENT_ID {
					if err := eng.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
						return "", err
					}
				}
			}
			// FinishTournament calls UpdatePlayerStandings itself; calling it
			// here as well would count every result twice, which is why the
			// app never calls it directly either.
			if err := eng.FinishTournament(); err != nil {
				return "", err
			}
			return models.TournamentStatusFinished, nil
		})
	if err != nil {
		t.Fatalf("finish tournament: %v", err)
	}

	tourn, err = db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload tournament: %v", err)
	}
	return tourn, users
}

func countRows(t *testing.T, database *sql.DB, query string, args ...interface{}) int {
	t.Helper()
	var n int
	if err := database.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestFinishingTournamentWritesProjection(t *testing.T) {
	database := testDB(t)
	tourn, _ := finishedTournament(t, database, "proj", 4)

	results := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID)
	if results != 4 {
		t.Errorf("expected 4 tournament_results rows, got %d", results)
	}

	// Two pairings, mirrored.
	matches := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID)
	if matches != 4 {
		t.Errorf("expected 4 match rows, got %d", matches)
	}

	// Every player got a rank, and ranks start at 1.
	best := countRows(t, database, `SELECT min(final_rank) FROM tournament_results WHERE tournament_id = $1`, tourn.ID)
	if best != 1 {
		t.Errorf("expected a first place, got min rank %d", best)
	}
}

// The projection must be written in the same transaction that flips the
// status, so a finished tournament can never exist without its rows.
func TestProjectionIsAtomicWithStatus(t *testing.T) {
	database := testDB(t)
	tourn, _ := finishedTournament(t, database, "atomic", 4)

	if tourn.Status != models.TournamentStatusFinished {
		t.Fatalf("expected finished, got %q", tourn.Status)
	}
	if n := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID); n == 0 {
		t.Error("tournament is finished but has no projection rows")
	}
}

// Running the finish path again must not duplicate rows.
func TestProjectionIsIdempotent(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	tourn, _ := finishedTournament(t, database, "idem", 4)

	before := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID)

	// Re-enter the wrapper returning 'finished' again. The guard on the prior
	// status should skip the projection entirely; even if it did not, the
	// inserts are ON CONFLICT DO NOTHING.
	err := WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tr *models.Tournament, eng *st.Tournament) (string, error) {
			return models.TournamentStatusFinished, nil
		})
	if err != nil {
		t.Fatalf("second finish: %v", err)
	}

	after := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID)
	if before != after {
		t.Errorf("projection duplicated rows: %d -> %d", before, after)
	}
}

// Deleting a tournament must take its projection with it. This guards the
// planned "delete past tournaments" feature: the schema has to be correct
// before that state gate is lifted.
func TestDeletingTournamentClearsProjection(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	tourn, _ := finishedTournament(t, database, "del", 4)

	if n := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID); n == 0 {
		t.Fatal("expected match rows before delete")
	}
	if err := db.DeleteTournament(ctx, database, tourn.ID); err != nil {
		t.Fatalf("delete tournament: %v", err)
	}
	if n := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID); n != 0 {
		t.Errorf("expected matches to cascade away, got %d", n)
	}
	if n := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID); n != 0 {
		t.Errorf("expected tournament_results to cascade away, got %d", n)
	}
}

// correctRound applies a Swiss correction the way the handlers and the REST
// endpoint do: amend inside WithTournamentEngine, then rebuild the projection
// in the same transaction when the tournament already has one.
func correctRound(t *testing.T, database *sql.DB, tournamentID int64, round int, as []Amendment) {
	t.Helper()
	ctx := context.Background()
	err := WithTournamentEngine(ctx, database, tournamentID,
		func(tx *sql.Tx, tr *models.Tournament, eng *st.Tournament) (string, error) {
			if err := AmendSwissRound(eng, Correction{TournamentID: tr.ID, Round: round}, as); err != nil {
				return "", err
			}
			if tr.Status == models.TournamentStatusFinished || tr.Status == models.TournamentStatusPlayoff {
				if err := ReprojectResults(ctx, tx, tr, eng); err != nil {
					return "", err
				}
			}
			return "", nil
		})
	if err != nil {
		t.Fatalf("correct round %d: %v", round, err)
	}
}

// regIDFor maps a swisstools player ID to the registration row it belongs to.
func regIDFor(t *testing.T, database *sql.DB, tournamentID int64, enginePlayerID int) int64 {
	t.Helper()
	regs, err := db.ListRegistrations(context.Background(), database, tournamentID)
	if err != nil {
		t.Fatalf("list registrations: %v", err)
	}
	for _, r := range regs {
		if r.EnginePlayerID != nil && *r.EnginePlayerID == enginePlayerID {
			return r.ID
		}
	}
	t.Fatalf("no registration for engine player %d", enginePlayerID)
	return 0
}

// firstRealPairing returns the first round-1 pairing that is not a bye.
func firstRealPairing(t *testing.T, tourn *models.Tournament) st.Pairing {
	t.Helper()
	eng, err := st.LoadTournament(tourn.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	pairings, err := eng.GetRoundByNumber(1)
	if err != nil {
		t.Fatalf("round 1: %v", err)
	}
	for _, p := range pairings {
		if p.PlayerB() != st.BYE_OPPONENT_ID {
			return p
		}
	}
	t.Fatal("no non-bye pairing in round 1")
	return st.Pairing{}
}

type projectedResult struct {
	Points    int
	Wins      int
	Losses    int
	FinalRank int
}

func resultRowFor(t *testing.T, database *sql.DB, tournamentID, regID int64) projectedResult {
	t.Helper()
	var p projectedResult
	err := database.QueryRow(
		`SELECT points, wins, losses, final_rank FROM tournament_results
		 WHERE tournament_id = $1 AND registration_id = $2`,
		tournamentID, regID).Scan(&p.Points, &p.Wins, &p.Losses, &p.FinalRank)
	if err != nil {
		t.Fatalf("read tournament_results for reg %d: %v", regID, err)
	}
	return p
}

func matchOutcomeFor(t *testing.T, database *sql.DB, tournamentID, regID int64, round int) string {
	t.Helper()
	var outcome string
	err := database.QueryRow(
		`SELECT outcome FROM matches
		 WHERE tournament_id = $1 AND player_reg_id = $2 AND round = $3 AND NOT playoff`,
		tournamentID, regID, round).Scan(&outcome)
	if err != nil {
		t.Fatalf("read match outcome for reg %d: %v", regID, err)
	}
	return outcome
}

// Correcting a result in a finished tournament must rewrite the statistics
// projection, because that is the only thing the player statistics pages read.
func TestCorrectionReprojectsResults(t *testing.T) {
	database := testDB(t)
	tourn, _ := finishedTournament(t, database, "amend", 4)

	match := firstRealPairing(t, tourn)
	winnerReg := regIDFor(t, database, tourn.ID, match.PlayerA())
	loserReg := regIDFor(t, database, tourn.ID, match.PlayerB())

	if got := resultRowFor(t, database, tourn.ID, winnerReg); got.Points != 3 || got.Wins != 1 {
		t.Fatalf("fixture winner should have 3 points and 1 win, got %+v", got)
	}
	if got := matchOutcomeFor(t, database, tourn.ID, winnerReg, 1); got != "win" {
		t.Fatalf("fixture winner outcome = %q, want win", got)
	}

	resultsBefore := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID)
	matchesBefore := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID)

	// Flip the match: the recorded winner actually lost 0-2.
	correctRound(t, database, tourn.ID, 1, []Amendment{
		{PlayerID: match.PlayerA(), Wins: 0, Losses: 2, Draws: 0},
	})

	if got := resultRowFor(t, database, tourn.ID, winnerReg); got.Points != 0 || got.Wins != 0 || got.Losses != 1 {
		t.Errorf("former winner after correction = %+v, want 0 points / 0 wins / 1 loss", got)
	}
	if got := resultRowFor(t, database, tourn.ID, loserReg); got.Points != 3 || got.Wins != 1 || got.Losses != 0 {
		t.Errorf("former loser after correction = %+v, want 3 points / 1 win / 0 losses", got)
	}
	if got := matchOutcomeFor(t, database, tourn.ID, winnerReg, 1); got != "loss" {
		t.Errorf("former winner match outcome = %q, want loss", got)
	}
	if got := matchOutcomeFor(t, database, tourn.ID, loserReg, 1); got != "win" {
		t.Errorf("former loser match outcome = %q, want win", got)
	}
	// Ranks are rebuilt, so the corrected loser is no longer alone at the top.
	if got := resultRowFor(t, database, tourn.ID, loserReg); got.FinalRank != 1 {
		t.Errorf("former loser final_rank = %d, want 1", got.FinalRank)
	}

	// Clear-then-rebuild, not insert-over-the-top: no duplicates, no orphans.
	if got := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID); got != resultsBefore {
		t.Errorf("tournament_results count changed: %d -> %d", resultsBefore, got)
	}
	if got := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID); got != matchesBefore {
		t.Errorf("matches count changed: %d -> %d", matchesBefore, got)
	}
}

// Re-projecting an already-corrected tournament must be a no-op. This is the
// invariant that makes `backfill-results --force` safe to run afterwards: if
// the live correction path and the backfill path ever disagreed, running the
// rebuild twice would change something.
func TestCorrectionReprojectionIsStable(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()
	tourn, _ := finishedTournament(t, database, "stable", 4)

	match := firstRealPairing(t, tourn)
	correctRound(t, database, tourn.ID, 1, []Amendment{
		{PlayerID: match.PlayerA(), Wins: 0, Losses: 2, Draws: 0},
	})

	type row struct {
		reg    int64
		points int
		rank   int
	}
	snapshot := func() []row {
		rows, err := database.Query(
			`SELECT registration_id, points, final_rank FROM tournament_results
			 WHERE tournament_id = $1 ORDER BY registration_id`, tourn.ID)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.reg, &r.points, &r.rank); err != nil {
				t.Fatalf("scan: %v", err)
			}
			out = append(out, r)
		}
		return out
	}

	before := snapshot()

	err := WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tr *models.Tournament, eng *st.Tournament) (string, error) {
			return "", ReprojectResults(ctx, tx, tr, eng)
		})
	if err != nil {
		t.Fatalf("reproject: %v", err)
	}

	after := snapshot()
	if len(before) != len(after) {
		t.Fatalf("row count changed: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("row %d changed on re-projection: %+v -> %+v", i, before[i], after[i])
		}
	}
}

// repairRound re-partitions a round the way the handlers and the REST endpoint
// do: replace inside WithTournamentEngine, then rebuild the projection in the
// same transaction when the tournament already has one.
func repairRound(t *testing.T, database *sql.DB, tournamentID int64, round int, rows []Repairing) {
	t.Helper()
	ctx := context.Background()
	err := WithTournamentEngine(ctx, database, tournamentID,
		func(tx *sql.Tx, tr *models.Tournament, eng *st.Tournament) (string, error) {
			if err := RepairSwissRound(eng, Correction{TournamentID: tr.ID, Round: round}, rows); err != nil {
				return "", err
			}
			if tr.Status == models.TournamentStatusFinished || tr.Status == models.TournamentStatusPlayoff {
				if err := ReprojectResults(ctx, tx, tr, eng); err != nil {
					return "", err
				}
			}
			return "", nil
		})
	if err != nil {
		t.Fatalf("repair round %d: %v", round, err)
	}
}

func opponentRegFor(t *testing.T, database *sql.DB, tournamentID, regID int64, round int) int64 {
	t.Helper()
	var opp int64
	err := database.QueryRow(
		`SELECT opponent_reg_id FROM matches
		 WHERE tournament_id = $1 AND player_reg_id = $2 AND round = $3 AND NOT playoff`,
		tournamentID, regID, round).Scan(&opp)
	if err != nil {
		t.Fatalf("read opponent for reg %d: %v", regID, err)
	}
	return opp
}

// Re-partitioning a round has to rewrite the opponents recorded in `matches`,
// because those rows are the only thing head-to-head records are built from.
func TestRepartitionReprojectsOpponents(t *testing.T) {
	database := testDB(t)
	tourn, _ := finishedTournament(t, database, "repart", 4)

	eng, err := st.LoadTournament(tourn.EngineState)
	if err != nil {
		t.Fatalf("load engine: %v", err)
	}
	round1, err := eng.GetRoundPairings(1)
	if err != nil {
		t.Fatalf("GetRoundPairings: %v", err)
	}
	if len(round1) != 2 {
		t.Fatalf("expected 2 pairings, got %d", len(round1))
	}

	a0, b0 := round1[0].PlayerA, round1[0].PlayerB
	a1, b1 := round1[1].PlayerA, round1[1].PlayerB
	regA0 := regIDFor(t, database, tourn.ID, a0)
	regB0 := regIDFor(t, database, tourn.ID, b0)
	regB1 := regIDFor(t, database, tourn.ID, b1)

	if got := opponentRegFor(t, database, tourn.ID, regA0, 1); got != regB0 {
		t.Fatalf("fixture: A0's opponent = %d, want %d", got, regB0)
	}
	resultsBefore := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID)
	matchesBefore := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID)

	// Transpose the two player Bs, keeping every player's record identical so
	// only the opponents move.
	repairRound(t, database, tourn.ID, 1, []Repairing{
		{PlayerAID: a0, PlayerBID: b1, Wins: 2, Losses: 0, Draws: 0},
		{PlayerAID: a1, PlayerBID: b0, Wins: 2, Losses: 0, Draws: 0},
	})

	if got := opponentRegFor(t, database, tourn.ID, regA0, 1); got != regB1 {
		t.Errorf("A0's recorded opponent = %d, want %d after the transposition", got, regB1)
	}
	// The mirrored row moved too, or head-to-head would disagree with itself.
	if got := opponentRegFor(t, database, tourn.ID, regB1, 1); got != regA0 {
		t.Errorf("B1's recorded opponent = %d, want %d", got, regA0)
	}

	// Clear-then-rebuild, not insert-over-the-top.
	if got := countRows(t, database, `SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID); got != resultsBefore {
		t.Errorf("tournament_results count changed: %d -> %d", resultsBefore, got)
	}
	if got := countRows(t, database, `SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID); got != matchesBefore {
		t.Errorf("matches count changed: %d -> %d", matchesBefore, got)
	}

	// And re-projecting again is a no-op, which is what keeps
	// `backfill-results --force` honest after a re-partition.
	ctx := context.Background()
	before := opponentRegFor(t, database, tourn.ID, regA0, 1)
	err = WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tr *models.Tournament, e *st.Tournament) (string, error) {
			return "", ReprojectResults(ctx, tx, tr, e)
		})
	if err != nil {
		t.Fatalf("reproject: %v", err)
	}
	if got := opponentRegFor(t, database, tourn.ID, regA0, 1); got != before {
		t.Errorf("re-projection was not stable: %d -> %d", before, got)
	}
}
