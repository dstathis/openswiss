package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestGetenv(t *testing.T) {
	const key = "OPENSWISS_TEST_GETENV"

	t.Setenv(key, "")
	if got := getenv(key, "fallback"); got != "fallback" {
		t.Errorf("empty value: got %q, want the fallback", got)
	}

	t.Setenv(key, "set")
	if got := getenv(key, "fallback"); got != "set" {
		t.Errorf("got %q, want %q", got, "set")
	}
}

func TestMustEnv_ReturnsValue(t *testing.T) {
	const key = "OPENSWISS_TEST_MUSTENV"
	t.Setenv(key, "present")
	if got := mustEnv(key); got != "present" {
		t.Errorf("got %q, want %q", got, "present")
	}
}

// openDB pings eagerly and retries, because the app and its database usually
// start together. The retry budget is shrunk here so the give-up path is
// exercised in milliseconds instead of 30 seconds.
func TestOpenDB_GivesUpAfterRetries(t *testing.T) {
	origAttempts, origDelay := dbConnectAttempts, dbConnectDelay
	dbConnectAttempts, dbConnectDelay = 3, time.Millisecond
	t.Cleanup(func() { dbConnectAttempts, dbConnectDelay = origAttempts, origDelay })

	start := time.Now()
	database, err := openDB("postgres://nobody:nobody@127.0.0.1:1/nothing?sslmode=disable&connect_timeout=1")
	if err == nil {
		database.Close()
		t.Fatal("expected an error against a closed port")
	}
	if !strings.Contains(err.Error(), "ping") {
		t.Errorf("error = %v, want it to name the failing step", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("took %v; the retry budget was not honoured", elapsed)
	}
}

func TestOpenDB_RejectsMalformedDSN(t *testing.T) {
	origAttempts, origDelay := dbConnectAttempts, dbConnectDelay
	dbConnectAttempts, dbConnectDelay = 1, time.Millisecond
	t.Cleanup(func() { dbConnectAttempts, dbConnectDelay = origAttempts, origDelay })

	database, err := openDB("not-a-dsn://%%%")
	if err == nil {
		database.Close()
		t.Fatal("expected an error for a malformed DSN")
	}
}

func TestPrintUsage_ListsEverySubcommand(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "usage")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	defer f.Close()

	printUsage(f)

	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	usage := string(out)
	// Every subcommand main() dispatches on must be documented, or users have
	// no way to discover it.
	for _, want := range []string{"serve", "migrate", "backfill-results", "help"} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage does not mention %q:\n%s", want, usage)
		}
	}
}

// main() dispatches subcommands and exits; mustEnv and fatal call os.Exit
// directly. Re-executing this test binary as a subprocess is the standard way
// to assert on an exit code without taking the test process down.
func TestMain_SubcommandDispatch(t *testing.T) {
	if os.Getenv("OPENSWISS_TEST_SUBPROCESS") == "1" {
		// The subprocess is this same test binary, so os.Args still carries
		// -test.run. Rebuild it from the env so main() sees only the
		// subcommand under test.
		os.Args = append([]string{"openswiss"}, strings.Fields(os.Getenv("OPENSWISS_TEST_ARGS"))...)
		main()
		return
	}

	for _, tc := range []struct {
		name         string
		args         string
		env          []string
		wantExit     int
		wantInOutput string
	}{
		{
			name:         "help exits cleanly",
			args:         "help",
			wantExit:     0,
			wantInOutput: "Usage:",
		},
		{
			name:         "long help flag",
			args:         "--help",
			wantExit:     0,
			wantInOutput: "Usage:",
		},
		{
			name:         "unknown subcommand exits 2 with usage",
			args:         "wat",
			wantExit:     2,
			wantInOutput: "unknown subcommand: wat",
		},
		{
			// Default subcommand is serve, which needs DATABASE_URL; mustEnv
			// must exit 1 rather than panicking or starting half-configured.
			name:         "missing DATABASE_URL exits 1",
			args:         "",
			env:          []string{"DATABASE_URL="},
			wantExit:     1,
			wantInOutput: "missing required env var",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=TestMain_SubcommandDispatch")
			cmd.Env = append(os.Environ(),
				"OPENSWISS_TEST_SUBPROCESS=1",
				"OPENSWISS_TEST_ARGS="+tc.args,
			)
			cmd.Env = append(cmd.Env, tc.env...)

			out, err := cmd.CombinedOutput()
			exitCode := 0
			if ee, ok := err.(*exec.ExitError); ok {
				exitCode = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("running subprocess: %v", err)
			}

			if exitCode != tc.wantExit {
				t.Errorf("exit code = %d, want %d; output:\n%s", exitCode, tc.wantExit, out)
			}
			if !strings.Contains(string(out), tc.wantInOutput) {
				t.Errorf("output does not contain %q:\n%s", tc.wantInOutput, out)
			}
		})
	}
}
