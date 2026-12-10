//go:build integration

package db

import (
	"os"
	"testing"
	"time"
)

// Connect is the pool every request goes through, so the limits it sets are
// load-bearing: the compose stack runs multiple replicas against one Postgres.
func TestConnect_AppliesPoolLimits(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set, skipping integration test")
	}

	database, err := Connect(dsn)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer database.Close()

	if got := database.Stats().MaxOpenConnections; got != 25 {
		t.Errorf("MaxOpenConnections = %d, want 25", got)
	}
	if err := database.Ping(); err != nil {
		t.Errorf("returned pool should be usable: %v", err)
	}
}

// Connect pings eagerly rather than handing back a lazy pool, so a bad address
// fails at startup instead of on the first request. connect_timeout keeps this
// quick when the port is firewalled rather than closed.
func TestConnect_PingFailureIsReported(t *testing.T) {
	start := time.Now()
	database, err := Connect("postgres://nobody:nobody@127.0.0.1:1/nothing?sslmode=disable&connect_timeout=2")
	if err == nil {
		database.Close()
		t.Fatal("expected an error connecting to a closed port")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("Connect took %v to fail; it should not retry", elapsed)
	}
}
