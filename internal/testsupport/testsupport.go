// Package testsupport holds helpers shared by the integration test suites.
//
// It deliberately imports no other openswiss package. internal/db's tests run
// in-package (`package db`), so anything they import must not import internal/db
// back — a cycle the compiler rejects. Keeping this package dependency-free lets
// every suite share one copy of the test-database setup.
package testsupport

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	_ "github.com/lib/pq"
)

// cleanedTables is emptied before every test. Children come before parents so
// the DELETEs never trip a foreign key. email_verifications and tournament_staff
// would also go away via ON DELETE CASCADE from users, but they are listed
// explicitly so the order above them stays free to change.
var cleanedTables = []string{
	"round_timers",
	"matches",
	"tournament_results",
	"password_resets",
	"email_verifications",
	"tournament_staff",
	"registrations",
	"api_keys",
	"sessions",
	"tournaments",
	"users",
}

// DB connects to TEST_DATABASE_URL, applies all migrations, and empties every
// table so each test starts from a known state. The returned handle is closed
// on test cleanup.
//
// The test is skipped when TEST_DATABASE_URL is unset, which is what makes
// `go test ./...` without a database a no-op rather than a wall of failures.
// Use `make test` (or `make test-integration`) to run these for real.
func DB(t *testing.T) *sql.DB {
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
	m, err := migrate.NewWithDatabaseInstance("file://"+MigrationsDir(t), "postgres", driver)
	if err != nil {
		t.Fatalf("create migrator: %v", err)
	}
	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		t.Fatalf("run migrations: %v", err)
	}

	for _, table := range cleanedTables {
		if _, err := database.Exec(fmt.Sprintf("DELETE FROM %s", table)); err != nil {
			t.Fatalf("clean table %s: %v", table, err)
		}
	}

	t.Cleanup(func() { database.Close() })
	return database
}

// MigrationsDir returns an absolute path to the repo's migrations directory.
//
// It walks up from the test's working directory looking for go.mod rather than
// hardcoding a relative path, because `go test` runs each package in its own
// directory: a fixed "../../migrations" is correct for internal/db but wrong
// for the root package and for cmd/devseed.
func MigrationsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, "migrations")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod above %s", dir)
		}
		dir = parent
	}
}
