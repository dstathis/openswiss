//go:build integration

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	_ "github.com/lib/pq"
)

func backfillTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set, skipping integration test")
	}
	database, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := database.Ping(); err != nil {
		t.Fatalf("ping db: %v", err)
	}

	driver, err := postgres.WithInstance(database, &postgres.Config{})
	if err != nil {
		t.Fatalf("create migration driver: %v", err)
	}
	m, err := migrate.NewWithDatabaseInstance("file://migrations", "postgres", driver)
	if err != nil {
		t.Fatalf("create migrator: %v", err)
	}
	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		t.Fatalf("run migrations: %v", err)
	}

	for _, table := range []string{"round_timers", "matches", "tournament_results", "password_resets", "registrations", "api_keys", "sessions", "tournaments", "users"} {
		if _, err := database.Exec(fmt.Sprintf("DELETE FROM %s", table)); err != nil {
			t.Fatalf("clean table %s: %v", table, err)
		}
	}

	t.Cleanup(func() { database.Close() })
	return database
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
