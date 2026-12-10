//go:build integration

package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/testsupport"
)

// runCLI re-executes this test binary as the openswiss CLI with the given
// subcommand, pointed at the test database. The subcommand entrypoints call
// os.Exit through fatal(), so a subprocess is the only way to assert on them.
func runCLI(t *testing.T, dsn string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestCLI_Subcommands")
	cmd.Env = append(os.Environ(),
		"OPENSWISS_CLI_SUBPROCESS=1",
		"OPENSWISS_CLI_ARGS="+strings.Join(args, " "),
		"DATABASE_URL="+dsn,
	)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("running %v: %v", args, err)
	}
	return string(out), code
}

// The migrate and backfill-results subcommands are the two documented
// operational entrypoints, and neither had any coverage: both are pure
// os.Exit-on-error wiring around functions that are tested directly.
func TestCLI_Subcommands(t *testing.T) {
	if os.Getenv("OPENSWISS_CLI_SUBPROCESS") == "1" {
		os.Args = append([]string{"openswiss"}, strings.Fields(os.Getenv("OPENSWISS_CLI_ARGS"))...)
		main()
		return
	}

	// Ensures the schema exists and gives us the DSN the subprocess will use.
	testsupport.DB(t)
	dsn := os.Getenv("TEST_DATABASE_URL")

	t.Run("migrate applies and is repeatable", func(t *testing.T) {
		out, code := runCLI(t, dsn, "migrate")
		if code != 0 {
			t.Fatalf("exit = %d, want 0; output:\n%s", code, out)
		}
		if !strings.Contains(out, "migrations applied") {
			t.Errorf("output does not confirm the migration ran:\n%s", out)
		}

		// Deploys run this on every release, so a second run must be a no-op.
		out, code = runCLI(t, dsn, "migrate")
		if code != 0 {
			t.Errorf("second run exit = %d, want 0; output:\n%s", code, out)
		}
	})

	t.Run("backfill-results reports a clean run", func(t *testing.T) {
		out, code := runCLI(t, dsn, "backfill-results")
		if code != 0 {
			t.Fatalf("exit = %d, want 0; output:\n%s", code, out)
		}
		if !strings.Contains(out, "backfill complete") {
			t.Errorf("output does not report completion:\n%s", out)
		}
	})

	t.Run("backfill-results accepts --force", func(t *testing.T) {
		out, code := runCLI(t, dsn, "backfill-results", "--force")
		if code != 0 {
			t.Fatalf("exit = %d, want 0; output:\n%s", code, out)
		}
		if !strings.Contains(out, `"force":true`) && !strings.Contains(out, "force=true") {
			t.Errorf("--force was not threaded through to the run:\n%s", out)
		}
	})

	// The unreachable-database path is not re-tested here: a subprocess would
	// sit through openDB's full 30-second retry budget. It is covered directly
	// by TestOpenDB_GivesUpAfterRetries, and fatal()'s exit code by
	// TestMain_SubcommandDispatch.
}
