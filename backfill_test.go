//go:build integration

package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/openswiss/internal/testsupport"
)

// backfillTestDB is a shim over testsupport.DB; the setup is shared across suites.
func backfillTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return testsupport.DB(t)
}

// tournamentWithStatus creates a bare tournament in the given status. The
// projection is not involved: these tests are about which rows the backfill
// query selects, not about what it then writes.
func tournamentWithStatus(t *testing.T, database *sql.DB, name, status string) int64 {
	t.Helper()
	ctx := context.Background()
	org, err := db.CreateUser(ctx, database, name+"@example.com", name, "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	tourn := &models.Tournament{
		Name:        name,
		MaxPlayers:  8,
		PointsWin:   3,
		PointsDraw:  1,
		PointsLoss:  0,
		Status:      status,
		OrganizerID: org.ID,
	}
	if err := db.CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}
	// CreateTournament may not honour a terminal status directly; force it.
	if _, err := database.Exec(`UPDATE tournaments SET status = $1 WHERE id = $2`, status, tourn.ID); err != nil {
		t.Fatalf("set status: %v", err)
	}
	return tourn.ID
}

func contains(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// A tournament in top cut already has a projection, written when finishing the
// Swiss rounds passed through 'finished'. Selecting only 'finished' meant
// --force could never rebuild it, which is the whole point of --force.
func TestProjectableTournamentIDs_IncludesPlayoffStatus(t *testing.T) {
	database := backfillTestDB(t)
	ctx := context.Background()

	finished := tournamentWithStatus(t, database, "bf-finished", models.TournamentStatusFinished)
	playoff := tournamentWithStatus(t, database, "bf-playoff", models.TournamentStatusPlayoff)
	inProgress := tournamentWithStatus(t, database, "bf-inprogress", models.TournamentStatusInProgress)
	scheduled := tournamentWithStatus(t, database, "bf-scheduled", models.TournamentStatusScheduled)

	ids, err := projectableTournamentIDs(ctx, database, true)
	if err != nil {
		t.Fatalf("projectableTournamentIDs: %v", err)
	}

	if !contains(ids, finished) {
		t.Error("a finished tournament must be projectable")
	}
	if !contains(ids, playoff) {
		t.Error("a tournament in top cut must be projectable -- it already has a projection to rebuild")
	}
	if contains(ids, inProgress) {
		t.Error("an in-progress tournament has no projection and must not be selected")
	}
	if contains(ids, scheduled) {
		t.Error("a scheduled tournament has no projection and must not be selected")
	}
}

// Without --force, a tournament that already has rows is left alone -- for both
// selectable statuses.
func TestProjectableTournamentIDs_WithoutForceSkipsProjected(t *testing.T) {
	database := backfillTestDB(t)
	ctx := context.Background()

	finished := tournamentWithStatus(t, database, "bfnf-finished", models.TournamentStatusFinished)
	playoff := tournamentWithStatus(t, database, "bfnf-playoff", models.TournamentStatusPlayoff)

	// Give each one a projection row so the NOT EXISTS guard has something to see.
	for _, id := range []int64{finished, playoff} {
		reg := registrationFor(t, database, id)
		if _, err := database.Exec(
			`INSERT INTO tournament_results (
				tournament_id, registration_id, display_name, final_rank, points,
				wins, losses, draws, game_wins, game_losses, game_draws,
				opp_match_win_pct, game_win_pct, opp_game_win_pct, player_count
			) VALUES ($1,$2,'Someone',1,3,1,0,0,2,0,0,0.5,0.5,0.5,2)`, id, reg); err != nil {
			t.Fatalf("seed projection: %v", err)
		}
	}

	ids, err := projectableTournamentIDs(ctx, database, false)
	if err != nil {
		t.Fatalf("projectableTournamentIDs: %v", err)
	}
	if contains(ids, finished) || contains(ids, playoff) {
		t.Error("without --force, tournaments that already have a projection must be skipped")
	}

	forced, err := projectableTournamentIDs(ctx, database, true)
	if err != nil {
		t.Fatalf("projectableTournamentIDs force: %v", err)
	}
	if !contains(forced, finished) || !contains(forced, playoff) {
		t.Error("with --force, both must come back for rebuilding")
	}
}

func registrationFor(t *testing.T, database *sql.DB, tournamentID int64) int64 {
	t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("guest-%d", tournamentID)
	reg, err := db.CreateGuestRegistration(ctx, database, tournamentID, name)
	if err != nil {
		t.Fatalf("create guest registration: %v", err)
	}
	return reg.ID
}

// A finished tournament with no engine state has nothing to project. That is a
// normal state (an event cancelled before it started), not an error, so
// backfillOne must return nil rather than failing the whole run.
func TestBackfillOne_NoEngineStateIsNotAnError(t *testing.T) {
	database := backfillTestDB(t)
	ctx := context.Background()

	id := tournamentWithStatus(t, database, "bf-noengine", models.TournamentStatusFinished)

	if err := backfillOne(ctx, database, id, false); err != nil {
		t.Errorf("backfillOne: %v, want nil for a tournament with no engine state", err)
	}

	var rows int
	if err := database.QueryRowContext(ctx,
		`SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, id).Scan(&rows); err != nil {
		t.Fatalf("count results: %v", err)
	}
	if rows != 0 {
		t.Errorf("projected %d rows for a tournament with no engine state, want 0", rows)
	}
}

// Note on what is deliberately not tested here: backfillOne's "load engine
// state" error branch is unreachable from the database. engine_state is a JSON
// column, so Postgres rejects malformed JSON on write, and swisstools accepts
// any well-formed JSON object. There is no value this test can store that
// reaches that return.

func TestBackfillOne_UnknownTournamentIsReported(t *testing.T) {
	database := backfillTestDB(t)

	err := backfillOne(context.Background(), database, 999999, false)
	if err == nil {
		t.Fatal("expected an error for a tournament that does not exist")
	}
	if !strings.Contains(err.Error(), "get tournament") {
		t.Errorf("error = %v, want it to name the failing step", err)
	}
}

// applyMigrations runs from the embedded FS and must be idempotent: the
// migrate service runs on every deploy, and a second run has to be a no-op
// rather than an error.
func TestApplyMigrations_IsIdempotent(t *testing.T) {
	database := backfillTestDB(t)

	if err := applyMigrations(database); err != nil {
		t.Fatalf("applyMigrations: %v", err)
	}
	if err := applyMigrations(database); err != nil {
		t.Errorf("second applyMigrations: %v, want a no-op", err)
	}

	// Sanity-check that the schema is actually there.
	var exists bool
	if err := database.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM information_schema.tables
		  WHERE table_schema = 'public' AND table_name = 'tournaments')`).Scan(&exists); err != nil {
		t.Fatalf("check schema: %v", err)
	}
	if !exists {
		t.Error("migrations did not create the tournaments table")
	}
}
