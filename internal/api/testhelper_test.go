//go:build integration

package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dstathis/openswiss/internal/db"
	"github.com/dstathis/openswiss/internal/engine"
	"github.com/dstathis/openswiss/internal/middleware"
	"github.com/dstathis/openswiss/internal/models"
	"github.com/dstathis/openswiss/internal/testsupport"
	"github.com/dstathis/swisstools"
	"github.com/go-chi/chi/v5"
)

// testDB is a shim over testsupport.DB; the setup is shared across suites.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	return testsupport.DB(t)
}

func mustCreateUser(t *testing.T, database *sql.DB, email, name string, roles ...string) *models.User {
	t.Helper()
	ctx := context.Background()
	u, err := db.CreateUser(ctx, database, email, name, "hash")
	if err != nil {
		t.Fatalf("create user %s: %v", email, err)
	}
	if len(roles) > 0 {
		if err := db.UpdateUserRoles(ctx, database, u.ID, roles); err != nil {
			t.Fatalf("set roles for %s: %v", email, err)
		}
		u.Roles = roles
	}
	return u
}

func mustCreateTournament(t *testing.T, database *sql.DB, organizerID int64, status string) *models.Tournament {
	t.Helper()
	tourn := &models.Tournament{
		Name:        "Test " + t.Name(),
		MaxPlayers:  16,
		PointsWin:   3,
		PointsDraw:  1,
		PointsLoss:  0,
		Status:      status,
		OrganizerID: organizerID,
	}
	if err := db.CreateTournament(context.Background(), database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}
	return tourn
}

// startedTournament returns an organizer + tournament that has been started with
// 4 confirmed players, with all round-1 results submitted (so Finish is valid).
// It uses a unique per-test-name organizer/player set so it is safe to call
// multiple times within a single test (Postgres test DB is cleaned per test).
func startedTournament(t *testing.T, database *sql.DB) (*models.User, *models.Tournament) {
	t.Helper()
	ctx := context.Background()
	owner := mustCreateUser(t, database, "owner-"+t.Name()+"@example.com", "Owner-"+t.Name())
	numRounds := 2
	tourn := &models.Tournament{
		Name:        "Started " + t.Name(),
		MaxPlayers:  16,
		NumRounds:   &numRounds,
		PointsWin:   3,
		PointsDraw:  1,
		PointsLoss:  0,
		TopCut:      0,
		Status:      models.TournamentStatusRegistrationOpen,
		OrganizerID: owner.ID,
	}
	if err := db.CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}

	for i := 0; i < 4; i++ {
		u := mustCreateUser(t, database, fmt.Sprintf("p%d-%s@example.com", i, t.Name()), fmt.Sprintf("P%d-%s", i, t.Name()))
		if _, err := db.CreateRegistration(ctx, database, tourn.ID, u.ID, u.DisplayName); err != nil {
			t.Fatalf("register player %d: %v", i, err)
		}
	}

	regs, _ := db.ListRegistrations(ctx, database, tourn.ID)
	if err := engine.WithTournamentEngine(ctx, database, tourn.ID,
		func(tx *sql.Tx, tm *models.Tournament, eng *swisstools.Tournament) (string, error) {
			state, err := engine.InitTournamentEngine(ctx, tx, tm, regs)
			if err != nil {
				return "", err
			}
			newEng, err := swisstools.LoadTournament(state)
			if err != nil {
				return "", err
			}
			*eng = newEng
			// Submit all results in round 1 so Finish/NextRound is valid
			for _, p := range eng.GetRound() {
				if p.PlayerB() == swisstools.BYE_OPPONENT_ID {
					continue
				}
				if err := eng.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
					return "", err
				}
			}
			return models.TournamentStatusInProgress, nil
		}); err != nil {
		t.Fatalf("init engine: %v", err)
	}

	tourn, err := db.GetTournament(ctx, database, tourn.ID)
	if err != nil {
		t.Fatalf("reload tournament: %v", err)
	}
	return owner, tourn
}

// requestWithUser builds an *http.Request with the given user in the context
// and the given chi URL parameters resolved (so chi.URLParam works).
func requestWithUser(method, target string, body string, user *models.User, params map[string]string) *http.Request {
	if target == "" {
		target = "/"
	}
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	var req *http.Request
	if bodyReader != nil {
		req = httptest.NewRequest(method, target, bodyReader)
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != nil {
		ctx := context.WithValue(req.Context(), middleware.UserContextKey, user)
		req = req.WithContext(ctx)
	}
	if len(params) > 0 {
		rctx := chi.NewRouteContext()
		for k, v := range params {
			rctx.URLParams.Add(k, v)
		}
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	}
	return req
}
