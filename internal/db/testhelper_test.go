//go:build integration

package db

import (
	"database/sql"
	"testing"

	"github.com/dstathis/openswiss/internal/testsupport"
)

// testDB is a shim over testsupport.DB so this package's tests keep calling it
// unqualified. The setup itself lives in internal/testsupport, shared with the
// other suites.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	return testsupport.DB(t)
}
