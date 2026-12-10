//go:build integration

package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/dstathis/openswiss/internal/models"
)

func TestCreateAndGetUser(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "test@example.com", "TestUser", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.ID == 0 {
		t.Fatal("expected non-zero user ID")
	}
	if u.Email != "test@example.com" {
		t.Errorf("email = %q, want %q", u.Email, "test@example.com")
	}
	if u.DisplayName != "TestUser" {
		t.Errorf("display_name = %q, want %q", u.DisplayName, "TestUser")
	}
	if len(u.Roles) != 1 || u.Roles[0] != "player" {
		t.Errorf("roles = %v, want [player]", u.Roles)
	}

	// GetUserByEmail
	got, err := GetUserByEmail(ctx, database, "test@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if got.ID != u.ID {
		t.Errorf("GetUserByEmail ID = %d, want %d", got.ID, u.ID)
	}

	// GetUserByID
	got2, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if got2.Email != "test@example.com" {
		t.Errorf("GetUserByID email = %q, want %q", got2.Email, "test@example.com")
	}
}

func TestGetUserByEmail_NotFound(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	_, err := GetUserByEmail(ctx, database, "nobody@example.com")
	if err != sql.ErrNoRows {
		t.Errorf("expected sql.ErrNoRows, got %v", err)
	}
}

func TestUpdateUserRoles(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "roles@example.com", "RolesUser", "hash")
	err := UpdateUserRoles(ctx, database, u.ID, []string{"player", "organizer", "admin"})
	if err != nil {
		t.Fatalf("UpdateUserRoles: %v", err)
	}

	got, _ := GetUserByID(ctx, database, u.ID)
	if len(got.Roles) != 3 {
		t.Errorf("roles count = %d, want 3", len(got.Roles))
	}
}

func TestListUsers(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	CreateUser(ctx, database, "a@example.com", "UserA", "hash")
	CreateUser(ctx, database, "b@example.com", "UserB", "hash")
	CreateUser(ctx, database, "c@example.com", "UserC", "hash")

	users, err := ListUsers(ctx, database, 1, 2)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(users) != 2 {
		t.Errorf("page 1 len = %d, want 2", len(users))
	}

	users2, err := ListUsers(ctx, database, 2, 2)
	if err != nil {
		t.Fatalf("ListUsers page 2: %v", err)
	}
	if len(users2) != 1 {
		t.Errorf("page 2 len = %d, want 1", len(users2))
	}
}

func TestUpdateUserPassword(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "pw@example.com", "PWUser", "oldhash")
	err := UpdateUserPassword(ctx, database, u.ID, "newhash")
	if err != nil {
		t.Fatalf("UpdateUserPassword: %v", err)
	}
	got, _ := GetUserByID(ctx, database, u.ID)
	if got.PasswordHash != "newhash" {
		t.Errorf("password_hash = %q, want %q", got.PasswordHash, "newhash")
	}
}

func TestSessions(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "sess@example.com", "SessUser", "hash")

	expires := time.Now().Add(time.Hour)
	err := CreateSession(ctx, database, "sess-token-123", u.ID, expires)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	s, err := GetSession(ctx, database, "sess-token-123")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if s.UserID != u.ID {
		t.Errorf("session user_id = %d, want %d", s.UserID, u.ID)
	}

	// Delete session
	err = DeleteSession(ctx, database, "sess-token-123")
	if err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	_, err = GetSession(ctx, database, "sess-token-123")
	if err != sql.ErrNoRows {
		t.Errorf("expected sql.ErrNoRows after delete, got %v", err)
	}
}

func TestExpiredSession(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "exp@example.com", "ExpUser", "hash")
	expires := time.Now().Add(-time.Hour) // already expired
	CreateSession(ctx, database, "expired-sess", u.ID, expires)

	_, err := GetSession(ctx, database, "expired-sess")
	if err != sql.ErrNoRows {
		t.Errorf("expected sql.ErrNoRows for expired session, got %v", err)
	}

	// DeleteExpiredSessions should clean it up
	err = DeleteExpiredSessions(ctx, database)
	if err != nil {
		t.Fatalf("DeleteExpiredSessions: %v", err)
	}
}

func TestAPIKeys(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "api@example.com", "APIUser", "hash")

	k, err := CreateAPIKey(ctx, database, u.ID, "keyhash123", "os_abc", "My Key", nil)
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if k.ID == 0 {
		t.Fatal("expected non-zero key ID")
	}
	if k.Prefix != "os_abc" {
		t.Errorf("prefix = %q, want %q", k.Prefix, "os_abc")
	}

	// ListAPIKeysByUser
	keys, err := ListAPIKeysByUser(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("ListAPIKeysByUser: %v", err)
	}
	if len(keys) != 1 {
		t.Errorf("keys count = %d, want 1", len(keys))
	}

	// GetAPIKeysByPrefix
	keys2, err := GetAPIKeysByPrefix(ctx, database, "os_abc")
	if err != nil {
		t.Fatalf("GetAPIKeysByPrefix: %v", err)
	}
	if len(keys2) != 1 {
		t.Errorf("keys by prefix count = %d, want 1", len(keys2))
	}

	// UpdateAPIKeyLastUsed
	err = UpdateAPIKeyLastUsed(ctx, database, k.ID)
	if err != nil {
		t.Fatalf("UpdateAPIKeyLastUsed: %v", err)
	}

	// DeleteAPIKey
	err = DeleteAPIKey(ctx, database, k.ID, u.ID)
	if err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}
	keys3, _ := ListAPIKeysByUser(ctx, database, u.ID)
	if len(keys3) != 0 {
		t.Errorf("keys after delete = %d, want 0", len(keys3))
	}
}

func TestDeleteAPIKey_WrongUser(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u1, _ := CreateUser(ctx, database, "u1@example.com", "User1", "hash")
	u2, _ := CreateUser(ctx, database, "u2@example.com", "User2", "hash")

	k, _ := CreateAPIKey(ctx, database, u1.ID, "keyhash", "os_xyz", "Key", nil)

	err := DeleteAPIKey(ctx, database, k.ID, u2.ID)
	if err != sql.ErrNoRows {
		t.Errorf("expected sql.ErrNoRows when wrong user deletes key, got %v", err)
	}
}

func TestPasswordResets(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "reset@example.com", "ResetUser", "hash")

	expires := time.Now().Add(time.Hour)
	err := CreatePasswordReset(ctx, database, u.ID, "tokenhash123", expires)
	if err != nil {
		t.Fatalf("CreatePasswordReset: %v", err)
	}

	r, err := GetPasswordResetByTokenHash(ctx, database, "tokenhash123")
	if err != nil {
		t.Fatalf("GetPasswordResetByTokenHash: %v", err)
	}
	if r.UserID != u.ID {
		t.Errorf("reset user_id = %d, want %d", r.UserID, u.ID)
	}

	// Delete
	err = DeletePasswordReset(ctx, database, r.ID)
	if err != nil {
		t.Fatalf("DeletePasswordReset: %v", err)
	}
	_, err = GetPasswordResetByTokenHash(ctx, database, "tokenhash123")
	if err != sql.ErrNoRows {
		t.Errorf("expected sql.ErrNoRows after delete, got %v", err)
	}
}

func TestPasswordReset_ReplacesExisting(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "replace@example.com", "ReplaceUser", "hash")
	expires := time.Now().Add(time.Hour)

	CreatePasswordReset(ctx, database, u.ID, "token1", expires)
	CreatePasswordReset(ctx, database, u.ID, "token2", expires)

	// First token should be gone
	_, err := GetPasswordResetByTokenHash(ctx, database, "token1")
	if err != sql.ErrNoRows {
		t.Errorf("expected old token deleted, got %v", err)
	}

	// Second token should exist
	r, err := GetPasswordResetByTokenHash(ctx, database, "token2")
	if err != nil {
		t.Fatalf("expected new token to exist: %v", err)
	}
	if r.UserID != u.ID {
		t.Errorf("reset user_id = %d, want %d", r.UserID, u.ID)
	}
}

func TestUpdateUserDisplayName(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "rename@example.com", "OldName", "hash")
	if err := UpdateUserDisplayName(ctx, database, u.ID, "NewName"); err != nil {
		t.Fatalf("UpdateUserDisplayName: %v", err)
	}

	got, _ := GetUserByID(ctx, database, u.ID)
	if got.DisplayName != "NewName" {
		t.Errorf("display_name = %q, want %q", got.DisplayName, "NewName")
	}
}

func TestUpdateUserDisplayNameTaken(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	if _, err := CreateUser(ctx, database, "holder@example.com", "Holder", "hash"); err != nil {
		t.Fatalf("create holder: %v", err)
	}
	u, _ := CreateUser(ctx, database, "renamer@example.com", "Renamer", "hash")

	err := UpdateUserDisplayName(ctx, database, u.ID, "Holder")
	if !errors.Is(err, ErrDisplayNameTaken) {
		t.Fatalf("UpdateUserDisplayName = %v, want ErrDisplayNameTaken", err)
	}
	got, _ := GetUserByID(ctx, database, u.ID)
	if got.DisplayName != "Renamer" {
		t.Errorf("display_name = %q, want the rename to have rolled back", got.DisplayName)
	}
}

// A rename follows the player into tournaments that haven't started, and stays
// out of ones that have — those names are baked into the engine state and are
// the historical record for their pairings.
func TestUpdateUserDisplayNamePropagates(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "propagate@example.com", "BeforeName", "hash")

	open := &models.Tournament{
		Name: "Open", MaxPlayers: 8, PointsWin: 3, PointsDraw: 1,
		Status: models.TournamentStatusRegistrationOpen, OrganizerID: u.ID,
	}
	if err := CreateTournament(ctx, database, open); err != nil {
		t.Fatalf("create open tournament: %v", err)
	}
	started := &models.Tournament{
		Name: "Started", MaxPlayers: 8, PointsWin: 3, PointsDraw: 1,
		Status: models.TournamentStatusRegistrationOpen, OrganizerID: u.ID,
	}
	if err := CreateTournament(ctx, database, started); err != nil {
		t.Fatalf("create started tournament: %v", err)
	}

	openReg, err := CreateRegistration(ctx, database, open.ID, u.ID, u.DisplayName)
	if err != nil {
		t.Fatalf("register in open tournament: %v", err)
	}
	startedReg, err := CreateRegistration(ctx, database, started.ID, u.ID, u.DisplayName)
	if err != nil {
		t.Fatalf("register in started tournament: %v", err)
	}
	if err := UpdateTournamentStatus(ctx, database, started.ID, models.TournamentStatusInProgress); err != nil {
		t.Fatalf("start tournament: %v", err)
	}

	if err := UpdateUserDisplayName(ctx, database, u.ID, "AfterName"); err != nil {
		t.Fatalf("UpdateUserDisplayName: %v", err)
	}

	gotOpen, _ := GetRegistrationByID(ctx, database, openReg.ID)
	if gotOpen.DisplayName != "AfterName" {
		t.Errorf("not-yet-started registration = %q, want AfterName", gotOpen.DisplayName)
	}
	gotStarted, _ := GetRegistrationByID(ctx, database, startedReg.ID)
	if gotStarted.DisplayName != "BeforeName" {
		t.Errorf("in-progress registration = %q, want the historical BeforeName", gotStarted.DisplayName)
	}
}

// The per-tournament unique index means a guest sitting on the new name has to
// move aside, exactly as it does when a real user registers.
func TestUpdateUserDisplayNameBumpsGuest(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "bumper@example.com", "Bumper", "hash")
	tourn := &models.Tournament{
		Name: "Bump", MaxPlayers: 8, PointsWin: 3, PointsDraw: 1,
		Status: models.TournamentStatusRegistrationOpen, OrganizerID: u.ID,
	}
	if err := CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}
	reg, err := CreateRegistration(ctx, database, tourn.ID, u.ID, u.DisplayName)
	if err != nil {
		t.Fatalf("register user: %v", err)
	}
	guest, err := CreateGuestRegistration(ctx, database, tourn.ID, "Wanted")
	if err != nil {
		t.Fatalf("create guest: %v", err)
	}

	if err := UpdateUserDisplayName(ctx, database, u.ID, "Wanted"); err != nil {
		t.Fatalf("UpdateUserDisplayName: %v", err)
	}

	gotUser, _ := GetRegistrationByID(ctx, database, reg.ID)
	if gotUser.DisplayName != "Wanted" {
		t.Errorf("user registration = %q, want Wanted", gotUser.DisplayName)
	}
	gotGuest, _ := GetRegistrationByID(ctx, database, guest.ID)
	if gotGuest.DisplayName != "Wanted (2)" {
		t.Errorf("guest registration = %q, want %q", gotGuest.DisplayName, "Wanted (2)")
	}
}

// Changing only the case of a name must not make the user collide with their
// own registration row and bump themselves to "name (2)".
func TestUpdateUserDisplayNameCaseOnlyChange(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "case@example.com", "lowercase", "hash")
	tourn := &models.Tournament{
		Name: "Case", MaxPlayers: 8, PointsWin: 3, PointsDraw: 1,
		Status: models.TournamentStatusRegistrationOpen, OrganizerID: u.ID,
	}
	if err := CreateTournament(ctx, database, tourn); err != nil {
		t.Fatalf("create tournament: %v", err)
	}
	reg, err := CreateRegistration(ctx, database, tourn.ID, u.ID, u.DisplayName)
	if err != nil {
		t.Fatalf("register user: %v", err)
	}

	if err := UpdateUserDisplayName(ctx, database, u.ID, "LowerCase"); err != nil {
		t.Fatalf("UpdateUserDisplayName: %v", err)
	}

	got, _ := GetRegistrationByID(ctx, database, reg.ID)
	if got.DisplayName != "LowerCase" {
		t.Errorf("registration = %q, want LowerCase", got.DisplayName)
	}
}

func TestUpdateUserEmail(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "before@example.com", "EmailUser", "hash")

	if err := UpdateUserEmail(ctx, database, u.ID, "after@example.com", true); err != nil {
		t.Fatalf("UpdateUserEmail: %v", err)
	}
	got, _ := GetUserByID(ctx, database, u.ID)
	if got.Email != "after@example.com" {
		t.Errorf("email = %q, want after@example.com", got.Email)
	}
	if !got.EmailVerified() {
		t.Error("verified=true should mark the address confirmed")
	}

	if err := UpdateUserEmail(ctx, database, u.ID, "unconfirmed@example.com", false); err != nil {
		t.Fatalf("UpdateUserEmail unverified: %v", err)
	}
	got, _ = GetUserByID(ctx, database, u.ID)
	if got.EmailVerified() {
		t.Error("verified=false should clear the confirmed status")
	}
}

func TestUpdateUserEmailTaken(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	if _, err := CreateUser(ctx, database, "occupied@example.com", "Occupier", "hash"); err != nil {
		t.Fatalf("create occupier: %v", err)
	}
	u, _ := CreateUser(ctx, database, "mover@example.com", "Mover", "hash")

	err := UpdateUserEmail(ctx, database, u.ID, "occupied@example.com", true)
	if !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("UpdateUserEmail = %v, want ErrEmailTaken", err)
	}
}

func TestDeleteUserSessionsExcept(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "sessions@example.com", "SessionUser", "hash")
	other, _ := CreateUser(ctx, database, "bystander@example.com", "Bystander", "hash")
	expires := time.Now().Add(time.Hour)

	for _, id := range []string{"keep-me", "drop-me-1", "drop-me-2"} {
		if err := CreateSession(ctx, database, id, u.ID, expires); err != nil {
			t.Fatalf("create session %s: %v", id, err)
		}
	}
	if err := CreateSession(ctx, database, "someone-else", other.ID, expires); err != nil {
		t.Fatalf("create bystander session: %v", err)
	}

	if err := DeleteUserSessionsExcept(ctx, database, u.ID, "keep-me"); err != nil {
		t.Fatalf("DeleteUserSessionsExcept: %v", err)
	}

	if _, err := GetSession(ctx, database, "keep-me"); err != nil {
		t.Errorf("kept session was deleted: %v", err)
	}
	for _, id := range []string{"drop-me-1", "drop-me-2"} {
		if _, err := GetSession(ctx, database, id); err == nil {
			t.Errorf("session %s survived", id)
		}
	}
	if _, err := GetSession(ctx, database, "someone-else"); err != nil {
		t.Errorf("another user's session was deleted: %v", err)
	}
}

// An empty exceptID is the API-key case: no session to keep, so all go.
func TestDeleteUserSessionsExceptAll(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, _ := CreateUser(ctx, database, "allsessions@example.com", "AllSessions", "hash")
	if err := CreateSession(ctx, database, "only-one", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("create session: %v", err)
	}

	if err := DeleteUserSessionsExcept(ctx, database, u.ID, ""); err != nil {
		t.Fatalf("DeleteUserSessionsExcept: %v", err)
	}
	if _, err := GetSession(ctx, database, "only-one"); err == nil {
		t.Error("session survived a full revocation")
	}
}

// Attempts below the threshold leave locked_until NULL. The RETURNING clause
// compares it to now(), and NULL > now() is NULL, so without a COALESCE the
// scan into a bool fails and every ordinary failed login logs an error.
func TestRecordFailedLogin_BelowThreshold(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "lockout@example.com", "Lockout", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	for i := 1; i < AuthLockoutThreshold; i++ {
		locked, attempts, err := RecordFailedLogin(ctx, database, u.ID)
		if err != nil {
			t.Fatalf("RecordFailedLogin attempt %d: %v", i, err)
		}
		if locked {
			t.Errorf("attempt %d of %d should not lock the account", i, AuthLockoutThreshold)
		}
		if attempts != i {
			t.Errorf("attempt %d reported %d attempts", i, attempts)
		}
	}

	got, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if got.LockedUntil != nil {
		t.Errorf("locked_until should still be NULL, got %v", got.LockedUntil)
	}
	if got.IsLocked(time.Now()) {
		t.Error("account should not be locked below the threshold")
	}
}

func TestRecordFailedLogin_LocksAtThreshold(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "lockout@example.com", "Lockout", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	var locked bool
	var attempts int
	for i := 1; i <= AuthLockoutThreshold; i++ {
		locked, attempts, err = RecordFailedLogin(ctx, database, u.ID)
		if err != nil {
			t.Fatalf("RecordFailedLogin attempt %d: %v", i, err)
		}
	}
	if !locked {
		t.Errorf("account should be locked after %d attempts", AuthLockoutThreshold)
	}
	if attempts != AuthLockoutThreshold {
		t.Errorf("attempts = %d, want %d", attempts, AuthLockoutThreshold)
	}

	got, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if got.LockedUntil == nil {
		t.Fatal("locked_until should be set at the threshold")
	}
	if !got.IsLocked(time.Now()) {
		t.Error("IsLocked should report a fresh lock")
	}
	if remaining := time.Until(*got.LockedUntil); remaining > AuthLockoutDuration {
		t.Errorf("lock lasts %v, longer than the %v duration", remaining, AuthLockoutDuration)
	}

	// A further attempt on an already-locked account keeps it locked and
	// returns a non-NULL comparison, so it must not error either.
	locked, attempts, err = RecordFailedLogin(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("RecordFailedLogin past threshold: %v", err)
	}
	if !locked || attempts != AuthLockoutThreshold+1 {
		t.Errorf("past threshold: locked=%v attempts=%d, want true/%d", locked, attempts, AuthLockoutThreshold+1)
	}
}

// A successful login clears the counter, so the next failure starts over from
// one and the stale locked_until timestamp is gone.
func TestResetFailedLogins_ClearsLockout(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "lockout@example.com", "Lockout", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	for i := 0; i < AuthLockoutThreshold; i++ {
		if _, _, err := RecordFailedLogin(ctx, database, u.ID); err != nil {
			t.Fatalf("RecordFailedLogin: %v", err)
		}
	}

	if err := ResetFailedLogins(ctx, database, u.ID); err != nil {
		t.Fatalf("ResetFailedLogins: %v", err)
	}

	got, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if got.LockedUntil != nil {
		t.Errorf("locked_until should be cleared, got %v", got.LockedUntil)
	}
	if got.IsLocked(time.Now()) {
		t.Error("account should be unlocked after a reset")
	}

	locked, attempts, err := RecordFailedLogin(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("RecordFailedLogin after reset: %v", err)
	}
	if locked || attempts != 1 {
		t.Errorf("after reset: locked=%v attempts=%d, want false/1", locked, attempts)
	}
}

// Email verifications

// An ordinary signup verification carries no new_email, so the column comes
// back NULL. models.EmailVerification.NewEmail is a *string for that reason —
// scanning NULL into a plain string is what broke RecordFailedLogin.
func TestEmailVerification_SignupHasNilNewEmail(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "verify@example.com", "Verify", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := CreateEmailVerification(ctx, database, u.ID, "hash-signup", time.Now().Add(time.Hour), nil); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}

	v, err := GetEmailVerificationByTokenHash(ctx, database, "hash-signup")
	if err != nil {
		t.Fatalf("GetEmailVerificationByTokenHash: %v", err)
	}
	if v.UserID != u.ID {
		t.Errorf("user_id = %d, want %d", v.UserID, u.ID)
	}
	if v.NewEmail != nil {
		t.Errorf("NewEmail = %v, want nil for a signup verification", *v.NewEmail)
	}
}

// A pending email *change* stores the requested address, which stays unapplied
// until the token is consumed.
func TestEmailVerification_ChangeCarriesNewEmail(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "old@example.com", "Changer", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	newAddr := "new@example.com"
	if err := CreateEmailVerification(ctx, database, u.ID, "hash-change", time.Now().Add(time.Hour), &newAddr); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}

	v, err := GetEmailVerificationByTokenHash(ctx, database, "hash-change")
	if err != nil {
		t.Fatalf("GetEmailVerificationByTokenHash: %v", err)
	}
	if v.NewEmail == nil {
		t.Fatal("NewEmail should be set for a pending change")
	}
	if *v.NewEmail != newAddr {
		t.Errorf("NewEmail = %q, want %q", *v.NewEmail, newAddr)
	}

	// The account keeps its current address until the token is used.
	got, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if got.Email != "old@example.com" {
		t.Errorf("email = %q, want the address to be unchanged until confirmation", got.Email)
	}
}

// The lookup filters on expires_at > now(), so an expired token is
// indistinguishable from a bad one.
func TestGetEmailVerificationByTokenHash_Expired(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "expired@example.com", "Expired", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := CreateEmailVerification(ctx, database, u.ID, "hash-expired", time.Now().Add(-time.Second), nil); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}

	if _, err := GetEmailVerificationByTokenHash(ctx, database, "hash-expired"); err != sql.ErrNoRows {
		t.Errorf("expired token error = %v, want sql.ErrNoRows", err)
	}
	if _, err := GetEmailVerificationByTokenHash(ctx, database, "never-existed"); err != sql.ErrNoRows {
		t.Errorf("unknown token error = %v, want sql.ErrNoRows", err)
	}
}

// Issuing a fresh verification invalidates the previous one, so a link mailed
// twice cannot be redeemed with the older token.
func TestCreateEmailVerification_ReplacesExisting(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "replace@example.com", "Replace", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	if err := CreateEmailVerification(ctx, database, u.ID, "hash-first", expires, nil); err != nil {
		t.Fatalf("CreateEmailVerification first: %v", err)
	}
	if err := CreateEmailVerification(ctx, database, u.ID, "hash-second", expires, nil); err != nil {
		t.Fatalf("CreateEmailVerification second: %v", err)
	}

	if _, err := GetEmailVerificationByTokenHash(ctx, database, "hash-first"); err != sql.ErrNoRows {
		t.Errorf("superseded token error = %v, want sql.ErrNoRows", err)
	}
	if _, err := GetEmailVerificationByTokenHash(ctx, database, "hash-second"); err != nil {
		t.Errorf("newest token should still resolve: %v", err)
	}
}

// The UPDATE carries `AND email_verified_at IS NULL`, so redeeming a second
// link cannot move an already-set verification timestamp.
func TestMarkUserEmailVerified_IsIdempotent(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "mark@example.com", "Mark", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.EmailVerified() {
		t.Fatal("a fresh user should not be verified")
	}

	if err := MarkUserEmailVerified(ctx, database, u.ID); err != nil {
		t.Fatalf("MarkUserEmailVerified: %v", err)
	}
	first, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if !first.EmailVerified() {
		t.Fatal("user should be verified after the first call")
	}

	if err := MarkUserEmailVerified(ctx, database, u.ID); err != nil {
		t.Fatalf("MarkUserEmailVerified again: %v", err)
	}
	second, err := GetUserByID(ctx, database, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if !second.EmailVerifiedAt.Equal(*first.EmailVerifiedAt) {
		t.Errorf("verified_at moved from %v to %v; the IS NULL guard should prevent that",
			first.EmailVerifiedAt, second.EmailVerifiedAt)
	}
}

func TestDeleteEmailVerification(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	u, err := CreateUser(ctx, database, "consume@example.com", "Consume", "hash123")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := CreateEmailVerification(ctx, database, u.ID, "hash-consume", time.Now().Add(time.Hour), nil); err != nil {
		t.Fatalf("CreateEmailVerification: %v", err)
	}
	v, err := GetEmailVerificationByTokenHash(ctx, database, "hash-consume")
	if err != nil {
		t.Fatalf("GetEmailVerificationByTokenHash: %v", err)
	}

	if err := DeleteEmailVerification(ctx, database, v.ID); err != nil {
		t.Fatalf("DeleteEmailVerification: %v", err)
	}
	if _, err := GetEmailVerificationByTokenHash(ctx, database, "hash-consume"); err != sql.ErrNoRows {
		t.Errorf("consumed token error = %v, want sql.ErrNoRows", err)
	}
}

// The expiry sweeps must only take rows that are actually past expires_at —
// a sweep that drops live tokens would log users out of their own reset links.
func TestDeleteExpiredEmailVerifications_SparesLiveRows(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	stale, err := CreateUser(ctx, database, "stale@example.com", "Stale", "hash123")
	if err != nil {
		t.Fatalf("CreateUser stale: %v", err)
	}
	live, err := CreateUser(ctx, database, "live@example.com", "Live", "hash123")
	if err != nil {
		t.Fatalf("CreateUser live: %v", err)
	}
	if err := CreateEmailVerification(ctx, database, stale.ID, "hash-stale", time.Now().Add(-time.Hour), nil); err != nil {
		t.Fatalf("CreateEmailVerification stale: %v", err)
	}
	if err := CreateEmailVerification(ctx, database, live.ID, "hash-live", time.Now().Add(time.Hour), nil); err != nil {
		t.Fatalf("CreateEmailVerification live: %v", err)
	}

	if err := DeleteExpiredEmailVerifications(ctx, database); err != nil {
		t.Fatalf("DeleteExpiredEmailVerifications: %v", err)
	}

	var remaining int
	if err := database.QueryRowContext(ctx,
		`SELECT count(*) FROM email_verifications WHERE token_hash = $1`, "hash-stale").Scan(&remaining); err != nil {
		t.Fatalf("count stale: %v", err)
	}
	if remaining != 0 {
		t.Error("expired verification should have been swept")
	}
	if _, err := GetEmailVerificationByTokenHash(ctx, database, "hash-live"); err != nil {
		t.Errorf("live verification should have survived the sweep: %v", err)
	}
}

func TestDeleteExpiredPasswordResets_SparesLiveRows(t *testing.T) {
	database := testDB(t)
	ctx := context.Background()

	stale, err := CreateUser(ctx, database, "stale-pr@example.com", "StalePR", "hash123")
	if err != nil {
		t.Fatalf("CreateUser stale: %v", err)
	}
	live, err := CreateUser(ctx, database, "live-pr@example.com", "LivePR", "hash123")
	if err != nil {
		t.Fatalf("CreateUser live: %v", err)
	}
	if err := CreatePasswordReset(ctx, database, stale.ID, "reset-stale", time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("CreatePasswordReset stale: %v", err)
	}
	if err := CreatePasswordReset(ctx, database, live.ID, "reset-live", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreatePasswordReset live: %v", err)
	}

	if err := DeleteExpiredPasswordResets(ctx, database); err != nil {
		t.Fatalf("DeleteExpiredPasswordResets: %v", err)
	}

	var remaining int
	if err := database.QueryRowContext(ctx,
		`SELECT count(*) FROM password_resets WHERE token_hash = $1`, "reset-stale").Scan(&remaining); err != nil {
		t.Fatalf("count stale: %v", err)
	}
	if remaining != 0 {
		t.Error("expired password reset should have been swept")
	}
	if _, err := GetPasswordResetByTokenHash(ctx, database, "reset-live"); err != nil {
		t.Errorf("live password reset should have survived the sweep: %v", err)
	}
}
