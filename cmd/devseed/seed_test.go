//go:build integration

package main

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/auth"
	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/openswiss/internal/testsupport"
)

// newSeeder builds a seeder against the test database with the organizer and a
// roster already created, mirroring what main() sets up.
//
// These tests call the seeder methods directly rather than main(), which
// TRUNCATEs every table named in DATABASE_URL. main() is exercised once, in a
// subprocess, by TestDevseedMain_SeedsTheDemoDataset.
func newSeeder(t *testing.T, roster ...string) *seeder {
	t.Helper()
	database := testsupport.DB(t)
	s := &seeder{
		ctx:      context.Background(),
		database: database,
		users:    map[string]*models.User{},
	}
	s.org = s.user("organizer@openswiss.test", "TournamentOrg",
		models.RolePlayer, models.RoleOrganizer, models.RoleAdmin)
	for _, n := range roster {
		s.user(lower(n)+"@openswiss.test", n, models.RolePlayer)
	}
	return s
}

func countRows(t *testing.T, database *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := database.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func tournamentByName(t *testing.T, database *sql.DB, name string) *models.Tournament {
	t.Helper()
	var id int64
	if err := database.QueryRow(`SELECT id FROM tournaments WHERE name = $1`, name).Scan(&id); err != nil {
		t.Fatalf("find tournament %q: %v", name, err)
	}
	tourn, err := db.GetTournament(context.Background(), database, id)
	if err != nil {
		t.Fatalf("GetTournament: %v", err)
	}
	return tourn
}

// The seeded accounts all share one password, and the demo instructions tell
// people to log in with it. A user created without that hash makes the demo
// unusable.
func TestSeeder_UserIsLoginableAndCached(t *testing.T) {
	s := newSeeder(t)

	u := s.user("alice@openswiss.test", "Alice", models.RolePlayer)
	if u.ID == 0 {
		t.Fatal("user was not persisted")
	}
	if s.users["Alice"] != u {
		t.Error("the created user should be cached by display name for later specs")
	}

	stored, err := db.GetUserByEmail(s.ctx, s.database, "alice@openswiss.test")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if !hasRole(stored.Roles, models.RolePlayer) {
		t.Errorf("roles = %v, want the player role", stored.Roles)
	}
	if stored.PasswordHash == "" {
		t.Error("no password hash stored; the demo login would not work")
	}
}

func hasRole(roles []string, want string) bool {
	for _, r := range roles {
		if r == want {
			return true
		}
	}
	return false
}

// runTournament is the seeder's main flow, and it drives the engine the same
// way an organizer does: register, start, enter results, advance, finish. It
// doubles as an end-to-end check that those operations compose.
func TestSeeder_RunTournament_FinishesAndProjects(t *testing.T) {
	players := []string{"Dylan", "Alice", "Bob", "Carol"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "Test Open", daysAgo: 30, rounds: 2, players: players,
	})

	tourn := tournamentByName(t, s.database, "Test Open")
	if tourn.Status != models.TournamentStatusFinished {
		t.Errorf("status = %q, want finished", tourn.Status)
	}
	if len(tourn.EngineState) == 0 {
		t.Error("finished tournament has no engine state")
	}
	// Finishing writes the statistics projection, which is what the demo's
	// Stats page reads.
	if n := countRows(t, s.database,
		`SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID); n != len(players) {
		t.Errorf("projected %d result rows, want one per player (%d)", n, len(players))
	}
	if n := countRows(t, s.database,
		`SELECT count(*) FROM matches WHERE tournament_id = $1`, tourn.ID); n == 0 {
		t.Error("no match rows projected")
	}
}

// An odd entrant count means somebody gets a bye every round. The seed relies
// on this working, and byes are a common source of pairing bugs.
func TestSeeder_RunTournament_HandlesByesAndGuests(t *testing.T) {
	players := []string{"Dylan", "Alice", "Carol"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "Odd Count", daysAgo: 20, rounds: 2,
		players: players,
		guests:  []string{"Walk In"},
	})

	tourn := tournamentByName(t, s.database, "Odd Count")
	if tourn.Status != models.TournamentStatusFinished {
		t.Errorf("status = %q, want finished", tourn.Status)
	}
	// Three accounts plus one guest registration.
	if n := countRows(t, s.database,
		`SELECT count(*) FROM registrations WHERE tournament_id = $1`, tourn.ID); n != 4 {
		t.Errorf("registrations = %d, want 4 (3 players + 1 guest)", n)
	}
	if n := countRows(t, s.database,
		`SELECT count(*) FROM registrations WHERE tournament_id = $1 AND user_id IS NULL`, tourn.ID); n != 1 {
		t.Errorf("guest registrations = %d, want 1", n)
	}
}

// stopAfterRound leaves the event live, which is what gives the demo a
// tournament with pairings on screen. timerMinutes additionally starts the
// clock so the page shows it without anyone pressing Start.
func TestSeeder_RunTournament_StopsInProgressWithRunningTimer(t *testing.T) {
	players := []string{"Dylan", "Alice", "Bob", "Carol"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "Live League", daysAgo: -2, rounds: 3,
		players:        players,
		stopAfterRound: 1,
		roundMinutes:   50,
		timerMinutes:   50,
	})

	tourn := tournamentByName(t, s.database, "Live League")
	if tourn.Status != models.TournamentStatusInProgress {
		t.Errorf("status = %q, want in_progress", tourn.Status)
	}
	if tourn.RoundMinutes == nil || *tourn.RoundMinutes != 50 {
		t.Errorf("round_minutes = %v, want 50", tourn.RoundMinutes)
	}
	if n := countRows(t, s.database,
		`SELECT count(*) FROM round_timers WHERE tournament_id = $1`, tourn.ID); n != 1 {
		t.Errorf("round_timers rows = %d, want 1 running clock", n)
	}
	// A live tournament must not have a projection: it would pollute the
	// statistics pages with an unfinished event.
	if n := countRows(t, s.database,
		`SELECT count(*) FROM tournament_results WHERE tournament_id = $1`, tourn.ID); n != 0 {
		t.Errorf("projected %d rows for a live tournament, want 0", n)
	}
}

// requestDrop is the player-facing drop: the registration is marked dropped
// but the engine keeps pairing them, so they still finish with a rank.
func TestSeeder_RunTournament_RequestDropLeavesPlayerInEngine(t *testing.T) {
	players := []string{"Dylan", "Alice", "Bob", "Carol"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "Requested Drop", daysAgo: 15, rounds: 2,
		players:     players,
		requestDrop: "Dylan",
	})

	tourn := tournamentByName(t, s.database, "Requested Drop")
	dylan := s.users["Dylan"]

	var status string
	if err := s.database.QueryRow(
		`SELECT status FROM registrations WHERE tournament_id = $1 AND user_id = $2`,
		tourn.ID, dylan.ID).Scan(&status); err != nil {
		t.Fatalf("read registration: %v", err)
	}
	if status != models.RegistrationStatusDropped {
		t.Errorf("registration status = %q, want dropped", status)
	}
	// Still projected, because the engine never removed them.
	if n := countRows(t, s.database,
		`SELECT count(*) FROM tournament_results WHERE tournament_id = $1 AND user_id = $2`,
		tourn.ID, dylan.ID); n != 1 {
		t.Errorf("result rows for the requesting player = %d, want 1", n)
	}
}

// organizerDrop is the real thing: an engine removal part way through.
func TestSeeder_RunTournament_OrganizerDropRemovesFromEngine(t *testing.T) {
	players := []string{"Dylan", "Alice", "Bob", "Carol", "Dave", "Erin"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "Organizer Drop", daysAgo: 10, rounds: 3,
		players:            players,
		organizerDrop:      "Erin",
		organizerDropRound: 2,
	})

	tourn := tournamentByName(t, s.database, "Organizer Drop")
	if tourn.Status != models.TournamentStatusFinished {
		t.Errorf("status = %q, want finished", tourn.Status)
	}
	var status string
	if err := s.database.QueryRow(
		`SELECT status FROM registrations WHERE tournament_id = $1 AND user_id = $2`,
		tourn.ID, s.users["Erin"].ID).Scan(&status); err != nil {
		t.Fatalf("read registration: %v", err)
	}
	if status != models.RegistrationStatusDropped {
		t.Errorf("dropped player's registration status = %q, want dropped", status)
	}
}

// A top cut runs the bracket after the Swiss rounds, leaving the tournament
// finished with playoff matches projected.
func TestSeeder_RunTournament_RunsPlayoff(t *testing.T) {
	players := []string{"Dylan", "Alice", "Bob", "Carol", "Dave", "Erin", "Frank", "Grace"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "Cut Open", daysAgo: 60, rounds: 3, topCut: 4,
		players: players,
	})

	tourn := tournamentByName(t, s.database, "Cut Open")
	if tourn.Status != models.TournamentStatusFinished {
		t.Errorf("status = %q, want finished", tourn.Status)
	}
	if tourn.TopCut != 4 {
		t.Errorf("top_cut = %d, want 4", tourn.TopCut)
	}
	if n := countRows(t, s.database,
		`SELECT count(*) FROM matches WHERE tournament_id = $1 AND playoff = true`, tourn.ID); n == 0 {
		t.Error("no playoff matches projected")
	}
}

// The open event is what makes the Register button clickable in the demo.
func TestSeeder_OpenForRegistration(t *testing.T) {
	s := newSeeder(t, "Alice", "Bob", "Carol")

	s.openForRegistration("Next Showcase", -30)

	tourn := tournamentByName(t, s.database, "Next Showcase")
	if tourn.Status != models.TournamentStatusRegistrationOpen {
		t.Errorf("status = %q, want registration_open", tourn.Status)
	}
	if tourn.ScheduledAt == nil {
		t.Fatal("no scheduled_at set")
	}
	if n := countRows(t, s.database,
		`SELECT count(*) FROM registrations WHERE tournament_id = $1`, tourn.ID); n != 3 {
		t.Errorf("registrations = %d, want 3", n)
	}
	if len(tourn.EngineState) != 0 {
		t.Error("an unstarted tournament should have no engine state")
	}
}

// timerMinutes of zero means no clock, which is the case for every finished
// event in the seed.
func TestSeeder_StartRoundTimer_NoClockWhenUnset(t *testing.T) {
	players := []string{"Dylan", "Alice", "Bob", "Carol"}
	s := newSeeder(t, players...)

	s.runTournament(tourneySpec{
		name: "No Clock", daysAgo: 5, rounds: 2,
		players:        players,
		stopAfterRound: 1,
	})

	tourn := tournamentByName(t, s.database, "No Clock")
	if n := countRows(t, s.database,
		`SELECT count(*) FROM round_timers WHERE tournament_id = $1`, tourn.ID); n != 0 {
		t.Errorf("round_timers rows = %d, want 0 when timerMinutes is unset", n)
	}
}

// main() is the whole seed end to end. It is safe to run here only because it
// points at TEST_DATABASE_URL: it TRUNCATEs every table, which is exactly what
// it would do to a real database. A subprocess is needed because it calls
// log.Fatal on any error.
//
// This doubles as the engine canary the demo tool is worth testing for: it
// drives registration, pairing, results, drops, round advancement and a
// playoff bracket in one run.
func TestDevseedMain_SeedsTheDemoDataset(t *testing.T) {
	if os.Getenv("OPENSWISS_DEVSEED_SUBPROCESS") == "1" {
		main()
		return
	}

	database := testsupport.DB(t)
	dsn := os.Getenv("TEST_DATABASE_URL")

	cmd := exec.Command(os.Args[0], "-test.run=TestDevseedMain_SeedsTheDemoDataset")
	cmd.Env = append(os.Environ(), "OPENSWISS_DEVSEED_SUBPROCESS=1", "DATABASE_URL="+dsn)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("devseed failed: %v\noutput:\n%s", err, out)
	}

	if !strings.Contains(string(out), "seeded:") {
		t.Errorf("output does not report a completed seed:\n%s", out)
	}

	// The dataset the demo instructions promise: four finished events, one in
	// progress, one open for registration.
	for _, tc := range []struct {
		status string
		want   int
	}{
		{models.TournamentStatusFinished, 4},
		{models.TournamentStatusInProgress, 1},
		{models.TournamentStatusRegistrationOpen, 1},
	} {
		got := countRows(t, database, `SELECT count(*) FROM tournaments WHERE status = $1`, tc.status)
		if got != tc.want {
			t.Errorf("%s tournaments = %d, want %d", tc.status, got, tc.want)
		}
	}

	// The login the demo banner tells people to use must exist and be usable.
	for _, addr := range []string{"dylan@openswiss.test", "organizer@openswiss.test"} {
		u, err := db.GetUserByEmail(context.Background(), database, addr)
		if err != nil {
			t.Errorf("demo login %s was not seeded: %v", addr, err)
			continue
		}
		if !auth.CheckPassword(u.PasswordHash, password) {
			t.Errorf("demo login %s does not accept the documented password", addr)
		}
	}

	// Stats pages need a projection to show anything, which is the whole
	// reason devseed exists.
	if n := countRows(t, database, `SELECT count(*) FROM tournament_results`); n == 0 {
		t.Error("no statistics projection was written; the Stats page would be empty")
	}
	// The live event must have its running clock.
	if n := countRows(t, database, `SELECT count(*) FROM round_timers`); n != 1 {
		t.Errorf("round_timers rows = %d, want 1 running clock on the live event", n)
	}
}
