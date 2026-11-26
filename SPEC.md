# OpenSwiss — Software Specification

**Version:** 0.4 (Draft)
**License:** AGPL-3.0
**Date:** 2026-05-10

---

## 1. Overview

OpenSwiss is an open-source web application for running Swiss-style trading card game tournaments. It provides tournament scheduling, player registration, live tournament management, optional single-elimination top cut (playoff), and results export. The application is game-agnostic and contains no game-specific branding.

The core Swiss pairing engine and playoff bracket are provided by [`github.com/dstathis/swisstools`](https://github.com/dstathis/swisstools) (v0.2.0+).

---

## 2. Technology Stack

| Layer | Technology |
|---|---|
| Language | Go |
| Web Framework | Standard library (`net/http`) + [chi](https://github.com/go-chi/chi) router |
| Frontend | Server-side rendered Go templates, responsive/mobile-first CSS |
| Database | PostgreSQL |
| DB Migrations | [golang-migrate](https://github.com/golang-migrate/migrate) (embedded via `go:embed`) |
| Authentication | Session-based (web) and bearer API keys (REST), bcrypt password hashing, email verification, per-account lockout |
| Swiss Engine | `github.com/dstathis/swisstools` (v0.2.0+) |
| Configuration | Environment variables |

**Rationale:** Keeping the entire stack in Go (server-rendered HTML, plain HTML forms) minimizes build complexity, makes the project easy to contribute to, and avoids a separate frontend build pipeline. State changes use full-page POST/redirect; partial-update interactivity (live standings updates without a refresh) is deferred — see §11. The round timer is the single deliberate exception, and is plain `fetch` + `setInterval` in one small file rather than a framework.

### 2.1 Mobile-Friendly Design

The UI must be fully usable on phones and tablets. Tournament organizers may enter results from a phone at an event, and players will check pairings/standings on their devices.

**Approach:**
- **Mobile-first responsive CSS** — All layouts designed for small screens first, scaled up with media queries.
- **No CSS framework dependency** — Use a small custom stylesheet with CSS Grid/Flexbox. No Bootstrap/Tailwind to keep the project dependency-free on the frontend.
- **Key mobile considerations:**
  - Pairings and standings tables scroll horizontally on small screens or reflow to a card-based layout.
  - Result entry forms use large touch targets (minimum 44×44px tap areas).
  - Navigation collapses to a hamburger menu on narrow viewports.
  - Font sizes and spacing follow accessibility best practices (minimum 16px base font to prevent iOS zoom).
- **Viewport meta tag** on all pages: `<meta name="viewport" content="width=device-width, initial-scale=1">`.

---

## 3. User System

### 3.1 Roles

| Role | Description |
|---|---|
| **Admin** | Full system access. Can manage all users, events, and settings. Created via CLI seed command. Implicitly holds `admin` tier on every tournament. |
| **Organizer** | Can **create** tournaments. Management of an individual tournament is controlled by the per-tournament tier (see 3.2), not the global Organizer role — so most management endpoints don't require this role. |
| **Player** | Can browse events, register/unregister, submit decklists, and view results. |

A user can hold multiple roles (e.g., an Organizer is also a Player).

### 3.2 Per-tournament staff tiers

Beyond the global Roles in 3.1, each tournament has its own staff list with three tiers — **Admin**, **Co-organizer**, and **Judge** — that decide who can do what on that specific tournament. The creator is automatically inserted as the tournament's first Admin; any Admin can grant or revoke tiers for other users (subject to a "can't remove the last Admin" safeguard).

Any registered user can hold any tier; the invitee does **not** need the global Organizer role.

Tier authority (higher tiers inherit lower-tier abilities):

| Action | Admin | Co-organizer | Judge |
|---|:---:|:---:|:---:|
| Grant / revoke staff, delete tournament | ✓ | | |
| Edit settings, open/close registration, start/finish, advance/repair rounds, add player, start/advance playoff | ✓ | ✓ | |
| Drop player, submit results (Swiss + playoff), view/submit decklists | ✓ | ✓ | ✓ |
| Set / start / pause / resume / clear the round timer | ✓ | ✓ | ✓ |

The global `admin` role transparently maps to per-tournament `Admin` everywhere, so system admins can intervene on any tournament without explicit grants.

**Deleting a tournament escalates past the start line.** While a tournament is `scheduled` or `registration_open`, its own Admin may delete it — the only thing lost is a registration list they control. Once it is `in_progress`, `playoff`, or `finished` it holds match records that feed every participant's career statistics, and deleting it rewrites the public record for players who are not the organizer. From that point deletion requires the **global `admin` role**, not merely tournament Admin.

### 3.3 Authentication & Accounts

- Email + password registration with bcrypt hashing.
- Session-based auth using secure, HTTP-only cookies backed by a DB session table.
- Password reset via email token (requires SMTP configuration; optional — if unconfigured, admins reset passwords manually).
- Admins can promote users to Organizer role.

### 3.4 User Profile

Fields:
- Display name (unique, used in tournaments)
- Email (unique, used for login)
- Password (hashed)
- Role(s)

**Account settings** (`/account`) let a signed-in user manage all of these themselves:

- **Display name.** Renaming is propagated to the user's registrations in tournaments that have not
  started (`scheduled` / `registration_open`), bumping any colliding guest to the next free
  "Name (n)" suffix just as registration does (see 4.3). Tournaments that have started keep the name
  the player registered under: it is the historical record for their pairings and standings, and the
  swisstools engine state those are drawn from cannot safely be rewritten mid-event.
- **Password.** Requires the current password. A successful change revokes every other session for
  that account, so a change actually evicts anyone else who is already signed in. A wrong current
  password does not count toward the account lockout in 5.x — a stolen session must not be able to
  lock the real owner out — the per-IP rate limit on the route bounds guessing instead.
- **Email.** Requires the current password. With SMTP configured the new address is held pending
  until a confirmation link sent *to that address* is clicked, so the account keeps working from the
  old address in the meantime; without SMTP there is no link to send and the change applies at once.
- **API keys.** Create (shown in full exactly once) and revoke keys for the REST API.

### 3.5 Player Statistics

Every account has a public statistics page at `/players/{display_name}`; `/stats` redirects a
signed-in user to their own. It shows career totals (match and game record, win rates, events
played, events won, best finish), a per-tournament table of finishes with tiebreakers, the full
round-by-round match history, and head-to-head records.

It is public because it re-indexes data that is already public — `/tournaments/{id}` serves
standings, pairings and results without authentication. Decklists are never included, so the
per-tournament `decklist_public` setting is not involved.

Rules:

- **Only `finished` tournaments count.** A tournament in progress contributes nothing until its
  organizer finishes it, so every record shown is complete.
- **Rounds played before a drop count; rounds after it do not.** A dropped player keeps their match
  history, their contribution to career totals, and a real finishing rank (see 4.6). The engine has
  no record of rounds they did not play, so those are excluded automatically.
- **`dropped` is taken from the engine, not `registrations.status`.** The player-facing "Request
  Drop" action sets the registration status without removing the player from the engine; a request
  an organizer never actioned is not a drop.
- **Head-to-head covers opponents with an account only.** Byes and guest players are excluded,
  because a guest has no identity that is stable across tournaments and two unrelated walk-ins
  sharing a name would otherwise merge into one record. Guest matches still appear in the match
  history and still count toward career totals, so head-to-head totals are deliberately lower than
  the career record; the page says so.
- **Names.** Opponents are linked by their *current* display name and labelled with the name they
  played under, which differ after a rename. Identity is keyed on `users.id`, never on a name.
- **A corrected opponent moves head-to-head, not just the record.** An organizer can change who played whom in a completed round as well as what the match scored (see 4.5). Head-to-head is built entirely from the `matches` rows, so re-pairing a round rewrites which opponent each player is recorded against — and because opponents drive OMW% and OGW%, it moves the tiebreakers and possibly the finishing ranks of players who were not in the changed matches at all.

- **A corrected result updates these pages with no invalidation step.** An organizer can fix a mis-entered result in a completed round (see 4.5). Because career totals are aggregated per request from `tournament_results` and `matches`, and because a correction rebuilds both tables for that tournament inside the same transaction as the engine change (see 5.2), the correction appears on every affected player's page immediately — including their per-tournament rank and tiebreakers, their head-to-head record, and their match history. Nothing is cached and nothing needs recomputing out of band.

- **A deleted tournament stops counting immediately.** Career totals are never stored — they are
  aggregated per request from `tournament_results` and `matches`, both of which cascade away with
  the tournament row (see 5.2). Deleting a finished tournament therefore removes it from the
  statistics of every player who attended, with no recomputation step and nothing to invalidate.

---

## 4. Tournament Lifecycle

### 4.1 States

```
Scheduled → Registration Open → In Progress → [Playoff] → Finished → (Archived)
```

| State | Description |
|---|---|
| **Scheduled** | Event created with date/time/details. Not yet accepting registrations. |
| **Registration Open** | Players can register (and optionally submit decklists). |
| **In Progress** | Tournament is live. Swiss rounds are paired, results are entered. |
| **Playoff** | (Optional) Single-elimination top cut bracket is running. |
| **Finished** | All rounds (and playoff, if applicable) complete. Final standings available. Results exportable. |

### 4.2 Tournament Settings (set at creation)

| Setting | Type | Description |
|---|---|---|
| Name | string | Tournament name |
| Description | text | Free-form description (format, rules, etc.). Written in Markdown (CommonMark + GFM tables) and rendered on the tournament detail page; the API returns the raw source. Raw HTML and dangerous URL schemes are stripped at render time. |
| Date/Time | timestamp | Scheduled start time |
| Location | string | Venue or "Online" |
| Max Players | int (optional) | Player cap; 0 = unlimited |
| Number of Rounds | int (optional) | If unset, organizer advances rounds manually. When set, `NextRound()` auto-finishes the Swiss portion after this many rounds. Uses `swisstools.SetMaxRounds()`. |
| Round Length | int (optional) | Default round length in minutes, 1–600. Used **only to prefill** the start-timer form (see 4.5) — it never starts a clock on its own. Unset = the field comes up blank. |
| Top Cut | int (optional) | Number of players for single-elimination playoff (must be a power of 2: 4, 8, 16…). 0 = no top cut. |
| Require Decklist | bool | If true, players must submit a decklist to complete registration |
| Decklist Public | bool | If true, decklists are visible to all players after the tournament starts |
| Points for Win | int | Default: 3 |
| Points for Draw | int | Default: 1 |
| Points for Loss | int | Default: 0 |

### 4.3 Registration

- Players register via the event page when registration is open.
- If decklists are required, registration is considered **pending** until a decklist is submitted.
- Organizers can view the registration list and manually add/remove players.
- Players can unregister before the tournament starts.
- **Manual add (guests):** Organizers can add players who never created an account. Guest registrations have `user_id = NULL` and a stored `guest_name`/`display_name`; they appear in the registrations list and standings just like real-user registrations. The same flow works pre-tournament (`scheduled` / `registration_open`) and mid-tournament (`in_progress`); pre-tournament writes only the registration row, mid-tournament also adds the player to the engine and stores the engine player id back. Guests are created `confirmed` regardless of `require_decklist`; the organizer can submit a decklist on their behalf later via the per-registration decklist editor.
- **Display name collisions:** The denormalized `registrations.display_name` is enforced unique per tournament (case-insensitive). When the organizer adds a guest whose name collides with any existing entry in the tournament, a "(2)", "(3)", … suffix is appended until unique. When a real user registers and their `display_name` collides with an existing **guest**, the guest is renamed to the next free suffix and the real user keeps their account name; real users never have their name suffixed (and two real users can never collide because `users.display_name` is globally unique).

### 4.4 Decklists

Decklists use the swisstools `Decklist` type (`Main map[string]int`, `Sideboard map[string]int`).

**Input format:** Plain text, one entry per line, in the form `<quantity> <card name>`. A blank line or the header `Sideboard` separates main deck from sideboard.

Example:
```
4 Lightning Bolt
4 Monastery Swiftspear
20 Mountain

Sideboard
3 Smash to Smithereens
2 Tormod's Crypt
```

### 4.5 Running a Tournament

The organizer drives the tournament through a management dashboard:

#### Swiss Rounds

1. **Start Tournament** — Locks registration (no new registrations unless organizer manually adds late entries). If `num_rounds` is set, calls `swisstools.SetMaxRounds()`. Calls `swisstools.StartTournament()` which pairs Round 1.
2. **View Pairings** — Current round pairings displayed with table numbers. Past rounds viewable via `swisstools.GetRoundByNumber()`. Match results readable via `Pairing.PlayerAWins()`, `PlayerBWins()`, `Draws()`. Players also see their pairing on their own dashboard.
3. **Enter Results** — Organizer enters match results (wins/losses/draws for each match). Calls `swisstools.AddResult()`.
4. **Correct a Completed Round** — Both halves of a clerical mistake can be fixed later in the event or after it is over: the result, and who played whom. Each paired round is listed on the manage dashboard with a link to `/tournaments/{id}/rounds/{round}/edit`, which shows that round with every slot as a dropdown of the round's own players and the recorded results as editable inputs. Co-organizer tier, not Judge: on a finished tournament a correction rewrites the public career statistics of everyone who attended. See 5.2 for how the statistics projection is rebuilt.

   A submission that leaves the pairings alone takes the narrower path — `swisstools.SetResult()` per changed match, then one `swisstools.RecomputeStandings()` — so a plain result fix keeps using the code that has been running since that feature shipped. A submission that changes who played whom replaces the whole round with `swisstools.SetRoundPairings()` and then recomputes. Bracket rounds work the same way via `SetPlayoffResult()` and `SetPlayoffRoundPairings()`.

   **A round is re-partitioned, not re-populated.** Its set of players cannot change — only how they are paired among themselves, including which of them takes the bye. The engine rejects a proposal whose participant set or bye count differs and leaves the round untouched, so a structurally invalid round cannot be saved; openswiss surfaces that refusal, which names the offending player. This is what keeps every player's round count consistent and the round replayable.

   Changing a pairing invalidates that match's recorded result, since it belonged to a different match: the browser clears the row's result inputs and the server refuses a save that leaves them blank, naming the table. A match whose result was never entered keeps its slots selectable but offers no result inputs, which is how the current, not-yet-played round can be re-paired through the same page.

   **A correction never changes any round but the one being corrected — Swiss or bracket.** Correcting or re-pairing round 1 does not re-pair round 2, and changing a semifinal does not rebuild the final. Those matches were actually played between those people, so a correction fixes the record of one round, not the history that followed from it. One consequence is deliberate and surfaced in the UI: if a past playoff round is corrected so that someone else won, the bracket still records that the player who lost advanced, because those two people did play the next round. Correcting the *current*, not-yet-advanced bracket round needs no special handling — `NextPlayoffRound()` reads it when it advances, so the corrected winner progresses.

   Re-pairing can leave two players facing each other in two rounds. That is allowed on purpose — it may be what actually happened — and is recorded with a `slog.Warn` rather than refused.
5. **Advance Round** — Once all results are in, organizer clicks "Next Round". Calls `swisstools.NextRound()` then `swisstools.Pair()`. If max rounds is set and reached, `NextRound()` automatically finishes the Swiss portion.
6. **Round Timer** — Any staff member down to Judge sets a length in minutes and presses Start; the clock is then shared by everyone looking at the tournament page. It can be paused and resumed (the paused interval is added back, so the round does not lose it), restarted with a new length, or cleared. **Nothing is displayed until someone starts it** — there is no automatic clock. Past zero the display counts *up* in red, because a round does not end at time: players finish the turn they are on, and staff need to know how far over it has run. Timers are per round: advancing the round leaves the new round with no clock. Playoff rounds can be timed the same way.
7. **Drop Player** — Organizer can drop a player between rounds. Calls `swisstools.RemovePlayerById()`.
8. **Finish Swiss** — Organizer can explicitly end Swiss rounds via `swisstools.FinishTournament()`, or let `NextRound()` auto-finish when max rounds is reached.
9. **View Standings** — Live standings available to all via `swisstools.GetStandings()`. Full player data available via `swisstools.GetPlayers()`.

#### Top Cut (Playoff)

If the tournament has a top cut configured:

10. **Start Playoff** — After Swiss rounds finish, organizer starts the single-elimination bracket. Calls `swisstools.StartPlayoff(topN)` which seeds the top N players by Swiss standings into a bracket (seed 1 vs seed N, seed 2 vs seed N-1, etc.).
11. **View Playoff Bracket** — The bracket is displayed showing all rounds, seeds, and matchups. Current round pairings via `swisstools.GetPlayoffRound()`, historical via `GetPlayoffRoundByNumber()`.
12. **Enter Playoff Results** — Organizer enters game results for each playoff match. Calls `swisstools.AddPlayoffResult()`. Draws are not allowed — one player must advance.
13. **Advance Playoff Round** — Calls `swisstools.NextPlayoffRound()` which validates results, determines winners, and either pairs the next round or finishes the playoff.
14. **Playoff Complete** — When the final match is decided, the playoff auto-finishes. The tournament status transitions to Finished.

### 4.6 Player Self-Service During Tournament

- View the round timer and current round pairing at the top of the tournament page. During a live round these come first, ahead of standings and the event description: they are what a player opening the page mid-round needs. The clock keeps itself current without a page reload.
- View current round pairing and table assignment.
- View live standings.
- Request a drop (organizer approves).

---

## 5. Database Schema

The application uses PostgreSQL for all persistent data. The swisstools tournament state (pairing engine state) is stored as a JSON blob via `DumpTournament()` / `LoadTournament()` and is the source of truth for pairings and standings.

### 5.1 Tables

```sql
-- Users
CREATE TABLE users (
    id          BIGSERIAL PRIMARY KEY,
    email       TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    roles       TEXT[] NOT NULL DEFAULT '{player}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Sessions
CREATE TABLE sessions (
    id         TEXT PRIMARY KEY,  -- secure random token
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Tournaments
CREATE TABLE tournaments (
    id               BIGSERIAL PRIMARY KEY,
    name             TEXT NOT NULL,
    description      TEXT,
    scheduled_at     TIMESTAMPTZ,
    location         TEXT,
    max_players      INT NOT NULL DEFAULT 0,
    num_rounds       INT,                         -- NULL = manual advancement
    require_decklist BOOL NOT NULL DEFAULT false,
    decklist_public  BOOL NOT NULL DEFAULT false,
    points_win       INT NOT NULL DEFAULT 3,
    points_draw      INT NOT NULL DEFAULT 1,
    points_loss      INT NOT NULL DEFAULT 0,
    top_cut          INT NOT NULL DEFAULT 0,             -- 0 = no top cut; must be power of 2 (4, 8, 16...)
    status           TEXT NOT NULL DEFAULT 'scheduled',  -- scheduled, registration_open, in_progress, playoff, finished
    organizer_id     BIGINT NOT NULL REFERENCES users(id), -- creator-of-record; not authoritative for permissions (see tournament_staff)
    engine_state     JSONB,                       -- swisstools DumpTournament() output
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Per-tournament staff (admin / co_organizer / judge). The creator is
-- inserted as the first admin atomically with the tournament insert.
-- All tournament-management permission checks route through this table.
CREATE TABLE tournament_staff (
    tournament_id BIGINT      NOT NULL REFERENCES tournaments(id) ON DELETE CASCADE,
    user_id       BIGINT      NOT NULL REFERENCES users(id)       ON DELETE CASCADE,
    tier          TEXT        NOT NULL CHECK (tier IN ('admin', 'co_organizer', 'judge')),
    granted_by    BIGINT               REFERENCES users(id)       ON DELETE SET NULL,
    granted_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tournament_id, user_id)
);

-- Registrations
-- A registration is either a real user (user_id NOT NULL, guest_name NULL)
-- or a guest added by the organizer (user_id NULL, guest_name NOT NULL).
-- display_name is denormalized so a single unique index covers both cases.
CREATE TABLE registrations (
    id            BIGSERIAL PRIMARY KEY,
    tournament_id BIGINT NOT NULL REFERENCES tournaments(id) ON DELETE CASCADE,
    user_id       BIGINT REFERENCES users(id) ON DELETE CASCADE,
    guest_name    TEXT,
    display_name  TEXT NOT NULL,                  -- copied from users.display_name or guest_name input
    decklist      JSONB,                          -- {main: {card: count}, sideboard: {card: count}}
    status        TEXT NOT NULL DEFAULT 'pending', -- pending (awaiting decklist), confirmed, dropped
    engine_player_id INT,                          -- swisstools internal player ID
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((user_id IS NULL) <> (guest_name IS NULL))
);
CREATE UNIQUE INDEX idx_registrations_user_per_tournament
    ON registrations (tournament_id, user_id) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX idx_registrations_display_name_per_tournament
    ON registrations (tournament_id, lower(display_name));
```

**Round timers** (added in migration 005):

```sql
ALTER TABLE tournaments ADD COLUMN round_minutes INT;  -- default round length; prefill only

CREATE TABLE round_timers (
    tournament_id    BIGINT      NOT NULL REFERENCES tournaments(id) ON DELETE CASCADE,
    round            INT         NOT NULL,   -- 1-based, matching matches.round
    playoff          BOOLEAN     NOT NULL DEFAULT false,
    duration_seconds INT         NOT NULL,
    ends_at          TIMESTAMPTZ NOT NULL,   -- authoritative; past it the round is in overtime
    paused_at        TIMESTAMPTZ,            -- non-NULL = frozen
    started_by       BIGINT               REFERENCES users(id) ON DELETE SET NULL,
    started_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tournament_id, round, playoff)
);
```

**Statistics projection** (added in migration 004):

```sql
CREATE TABLE tournament_results (
    tournament_id     BIGINT NOT NULL REFERENCES tournaments(id)   ON DELETE CASCADE,
    registration_id   BIGINT NOT NULL REFERENCES registrations(id) ON DELETE CASCADE,
    user_id           BIGINT          REFERENCES users(id)         ON DELETE SET NULL,
    display_name      TEXT   NOT NULL,   -- name at the time of the event
    final_rank        INT    NOT NULL,   -- from GetFinalStandings(); dropped players included
    points, wins, losses, draws, game_wins, game_losses, game_draws  INT NOT NULL,
    opp_match_win_pct, game_win_pct, opp_game_win_pct  DOUBLE PRECISION NOT NULL,
    dropped           BOOLEAN NOT NULL DEFAULT false,  -- engine Player.Removed
    dropped_in_round  INT,
    player_count      INT    NOT NULL,
    PRIMARY KEY (tournament_id, registration_id)
);

CREATE TABLE matches (
    id               BIGSERIAL PRIMARY KEY,
    tournament_id    BIGINT  NOT NULL REFERENCES tournaments(id)   ON DELETE CASCADE,
    round            INT     NOT NULL,
    playoff          BOOLEAN NOT NULL DEFAULT false,
    round_label      TEXT    NOT NULL,   -- 'Round 3' / 'Semifinals'
    player_reg_id    BIGINT  NOT NULL REFERENCES registrations(id) ON DELETE CASCADE,
    player_user_id   BIGINT           REFERENCES users(id)         ON DELETE SET NULL,
    player_name      TEXT    NOT NULL,
    opponent_reg_id  BIGINT           REFERENCES registrations(id) ON DELETE SET NULL,
    opponent_user_id BIGINT           REFERENCES users(id)         ON DELETE SET NULL,
    opponent_name    TEXT,              -- NULL for a bye
    game_wins, game_losses, game_draws  INT NOT NULL,
    outcome          TEXT    NOT NULL CHECK (outcome IN ('win','loss','draw','bye')),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX idx_matches_unique ON matches (tournament_id, playoff, round, player_reg_id);
CREATE INDEX idx_matches_head_to_head ON matches (player_user_id, opponent_user_id)
    WHERE player_user_id IS NOT NULL;
```

### 5.2 Design Notes

- **engine_state (JSONB):** The full swisstools tournament state is serialized and stored after every mutation (result entry, round advance, etc.). This is the authoritative source for pairings, standings, and playoff bracket. It is loaded with `LoadTournament()` before every operation and saved with `DumpTournament()` after. The dump includes the playoff state when present.
- **engine_player_id:** Links a registration row to the swisstools internal player ID so we can map pairings/standings back to users.
- **display_name on registrations:** Denormalized from `users.display_name` for real-user registrations (or copied from the organizer's guest input). This lets a single unique index `(tournament_id, lower(display_name))` enforce per-tournament name uniqueness across both real-user and guest entries atomically. Writes that risk collision (`Register`, `CreateGuestRegistration`) take `SELECT … FOR UPDATE` on the tournament row to serialize collision resolution.
- **round_timers is keyed by `(tournament_id, round, playoff)`**, the same key shape as `matches`, rather than being one row per tournament. Rounds have no table of their own — they live inside `engine_state` — so the timer needs its own home, and keying it by round buys two things. Advancing a round leaves the new round with no row, so "display nothing until a judge starts the clock" needs no clearing code on the round-advance path and a finished round's clock can never leak forward. And a Swiss round 1 and a playoff round 1 are different rounds that cannot collide.
- **`ends_at` is authoritative; there is deliberately no stored "remaining" column.** Pausing stamps `paused_at` and resuming pushes `ends_at` forward by the paused interval, which leaves one value to reason about and makes overtime fall out as a negative `ends_at - now` instead of needing its own state. `ends_at` is computed from the database's `now()` rather than the app server's, so the clock is anchored to the same clock that later serves it and the pause/resume arithmetic can stay in SQL.
- **Roles** are stored as a PostgreSQL text array for simplicity.
- **top_cut:** Stored in the tournaments table so the UI knows whether to offer the "Start Playoff" action after Swiss rounds complete.
- **matches / tournament_results (the statistics projection):** `engine_state` is opaque to SQL, so no cross-tournament question — a career record, a head-to-head tally — can be expressed as a query against it. These two tables are a normalized *read model* derived from that blob when a tournament reaches `finished`, written inside the same transaction that sets the status (see `engine.WithTournamentEngine`), which is the only code path that reaches `finished`. They are derived and disposable: `engine_state` stays authoritative and `openswiss backfill-results --force` rebuilds them (it selects tournaments that are `finished` **or** `playoff`, since a tournament in top cut already has a projection). A rebuild is also the migration step after a swisstools release that changes a derived value — tiebreakers and ranks re-derive from the engine on every page view, but the copies stored here do not. The projection is written on the transition to `finished` and rewritten whenever a result in an already-projected tournament is corrected (see the next note); it is otherwise never touched. The one way it goes away is the tournament being deleted, which cascades both tables (see 6.3). That cascade is the whole mechanism by which a deleted tournament disappears from every player's statistics — because career totals are aggregated per request rather than stored, there is nothing else to update.
- **A correction clears and rebuilds the projection rather than patching it.** `results.Project` inserts with `ON CONFLICT ... DO NOTHING`, which is what makes the finish path idempotent — but it also means projecting over existing rows would silently keep the stale ones, so a corrected result would never reach the statistics pages. `engine.ReprojectResults` therefore runs `results.Clear` first and then rebuilds from `engine_state`, in the same transaction as the engine mutation. That is the same clear-then-rebuild `openswiss backfill-results --force` performs, which is the point: the live correction path and the backfill path call the same three primitives (`results.Clear`, `results.BuildRows`, `results.Project`), so running the backfill after a correction is a no-op rather than a second opinion. Rebuilding is also what keeps `final_rank` honest — a correction can reorder players who did not play the corrected match, and their rows have to move too. The rebuild runs whenever the tournament is `finished` **or** `playoff`, because a tournament in `playoff` already has its Swiss projection: finishing the Swiss rounds passes through `finished` before `StartPlayoff` moves it on.

- **Two rows per match:** `matches` stores each match twice, once from each player's point of view (a bye once). This keeps every query symmetric — head-to-head is `WHERE player_user_id = $1 GROUP BY opponent_user_id` with no need to check both sides of a pairing and swap columns. Both rows carry `tournament_id`, so deleting a tournament can never leave an orphaned half-match.
- **`opponent_reg_id` is `ON DELETE SET NULL`, unlike `player_reg_id`:** deleting a user cascades to their registrations. If the opponent reference cascaded too, removing one account would delete the mirrored rows belonging to *other* players and silently rewrite the stats of accounts that still exist. Instead the opponent keeps the row and falls back to the preserved `opponent_name`.

---

## 6. Web UI Routes

The application is server-rendered. All routes return full HTML pages; state-changing actions are plain HTML POST forms that redirect on success (`303 See Other`). All pages are responsive and mobile-friendly.

### 6.1 Public Routes

| Method | Path | Description |
|---|---|---|
| GET | `/` | Homepage — upcoming tournaments |
| GET | `/tournaments` | Browse all tournaments |
| GET | `/tournaments/{id}` | Tournament detail (schedule, standings, registrations) |
| GET | `/players/{display_name}` | Player statistics — career record, finishes, match history, head-to-head |
| GET | `/login` | Login page |
| POST | `/login` | Login |
| GET | `/register` | Registration page |
| POST | `/register` | Create account |
| POST | `/logout` | Logout |

### 6.2 Player Routes (auth required)

| Method | Path | Description |
|---|---|---|
| GET | `/stats` | Redirects to your own `/players/{display_name}` page |
| POST | `/tournaments/{id}/register` | Register for a tournament |
| POST | `/tournaments/{id}/unregister` | Unregister from a tournament |
| GET | `/tournaments/{id}/decklist` | Decklist submission form |
| POST | `/tournaments/{id}/decklist` | Submit/update decklist |
| GET | `/dashboard` | Player dashboard — upcoming registrations, active tournaments |
| POST | `/tournaments/{id}/drop` | Request drop from active tournament |
| GET | `/account` | Account settings — display name, password, email, API keys |
| POST | `/account/display-name` | Change display name. Form field: `display_name`. |
| POST | `/account/password` | Change password. Form fields: `current_password`, `password`, `confirm_password`. Revokes all other sessions. |
| POST | `/account/email` | Change email. Form fields: `current_password`, `email`. Sends a confirmation link when SMTP is configured; applies immediately when it isn't. |
| POST | `/account/api-keys` | Create an API key. Form field: `name`. The full key is shown once. |
| POST | `/account/api-keys/{id}/delete` | Revoke an API key |

### 6.3 Tournament Management Routes

Creating a tournament requires the global `organizer` role. Once it exists, access to each management route is governed by the per-tournament staff tier (see 3.2). The **Min tier** column shows the lowest tier that may invoke the route.

| Method | Path | Min tier | Description |
|---|---|---|---|
| GET | `/tournaments/new` | _global `organizer`_ | Create tournament form |
| POST | `/tournaments/new` | _global `organizer`_ | Create tournament (creator becomes the first Admin) |
| GET | `/tournaments/{id}/manage` | Judge | Tournament management dashboard |
| POST | `/tournaments/{id}/edit` | Co-organizer | Edit tournament settings |
| POST | `/tournaments/{id}/open-registration` | Co-organizer | Open registration |
| POST | `/tournaments/{id}/start` | Co-organizer | Start tournament (lock reg, pair round 1) |
| POST | `/tournaments/{id}/results` | Judge | Submit match results for current round |
| GET | `/tournaments/{id}/rounds/{round}/edit` | Co-organizer | Correction form for one round: player dropdowns per slot plus the recorded results. `?playoff=1` for a bracket round; `round` is 1-based in both cases. |
| POST | `/tournaments/{id}/rounds/{round}/edit` | Co-organizer | Apply corrections: the result, who played whom, or both. A submission identical to what is stored is a no-op. A round is re-partitioned, not re-populated (see 4.5). |
| POST | `/tournaments/{id}/next-round` | Co-organizer | Advance to next round |
| POST | `/tournaments/{id}/re-pair` | Co-organizer | Re-pair current round |
| POST | `/tournaments/{id}/round-timer/start` | Judge | Start or restart the round clock. Form field: `minutes` (1–600). Restarting over a running timer overwrites it. |
| POST | `/tournaments/{id}/round-timer/pause` | Judge | Freeze the clock. Idempotent. |
| POST | `/tournaments/{id}/round-timer/resume` | Judge | Continue a frozen clock, adding back the paused interval. |
| POST | `/tournaments/{id}/round-timer/clear` | Judge | Remove the clock for this round. |
| POST | `/tournaments/{id}/finish` | Co-organizer | Finish Swiss rounds explicitly |
| POST | `/tournaments/{id}/add-player` | Co-organizer | Manually add a guest player. Form field: `player_name`. |
| POST | `/tournaments/{id}/drop-player` | Judge | Drop a player. Form field is `registration_id` pre-tournament or `player_id` mid-tournament. |
| GET  | `/tournaments/{id}/registrations/{regID}/decklist` | Judge | Organizer-side decklist editor for any registration (works for guests). |
| POST | `/tournaments/{id}/registrations/{regID}/decklist` | Judge | Submit/replace a decklist on a player's behalf. |
| POST | `/tournaments/{id}/start-playoff` | Co-organizer | Start single-elimination top cut bracket |
| POST | `/tournaments/{id}/playoff-results` | Judge | Submit playoff match results |
| POST | `/tournaments/{id}/next-playoff-round` | Co-organizer | Advance playoff bracket |
| POST | `/tournaments/{id}/delete` | Admin † | Permanently delete the tournament and everything hanging off it. Form field: `confirm`, which must equal exactly `I want to permanently delete the tournament.` — checked server-side, not by the browser. On success redirects to `/tournaments`; on a mismatch re-renders the manage page with the error and the form (`400`), without echoing the failed attempt back into the field. |
| GET | `/tournaments/{id}/export` | Public | Export results |
| GET  | `/tournaments/{id}/staff` | Admin | Staff management page: list current staff with controls to change tier or remove, plus a grant form with DisplayName typeahead. |
| POST | `/tournaments/{id}/staff` | Admin | Grant a user staff access. Form fields: `display_name`, `tier`. Sends a best-effort email to the new staff member. |
| POST | `/tournaments/{id}/staff/{userID}/tier` | Admin | Change a staff member's tier. Form field: `tier`. Refused (409) if it would demote the last admin. |
| POST | `/tournaments/{id}/staff/{userID}/remove` | Admin (or self) | Remove a staff member. Any user may remove themselves; everyone else needs Admin. Refused (409) if it would remove the last admin. |

† Deleting a tournament that is `in_progress`, `playoff` or `finished` additionally requires the **global `admin` role** — tournament Admin alone is not enough, because the delete cascades to `tournament_results` and `matches` and so rewrites the career statistics of every player who attended (see 3.2). The delete is a hard delete with no undo; the only recovery is a database backup.

### 6.4 Admin Routes (admin role required)

| Method | Path | Description |
|---|---|---|
| GET | `/admin/users` | User management |
| POST | `/admin/users/{id}/role` | Update user roles |

---

## 7. REST API

OpenSwiss exposes a JSON REST API under the `/api/v1/` prefix for programmatic access. The API supports all operations available through the web UI, enabling third-party tools, bots, and automation.

### 7.1 Authentication

- API requests authenticate via **API key** passed in the `Authorization` header: `Authorization: Bearer <api_key>`.
- API keys are tied to a user account and inherit that user's roles/permissions.
- Users generate and revoke API keys from their profile page (or via the API itself after session auth).
- API keys are stored as bcrypt hashes in the database (only the prefix is shown to the user after creation).

### 7.2 Database Addition

```sql
CREATE TABLE api_keys (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key_hash    TEXT NOT NULL,           -- bcrypt hash of the full key
    prefix      TEXT NOT NULL,           -- first 8 chars, for display/identification
    name        TEXT NOT NULL,           -- user-provided label (e.g. "CI bot")
    last_used   TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at  TIMESTAMPTZ              -- NULL = never expires
);
```

### 7.3 General Conventions

- All request/response bodies are `application/json`.
- Errors return a JSON object: `{"error": "message"}`.
- List endpoints support pagination via `?page=N&per_page=N` (default 50, max 100).
- Timestamps are ISO 8601 / RFC 3339.
- Rate limiting: 60 requests/minute per API key (configurable).

### 7.4 Endpoints

#### Tournaments

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tournaments` | Public | List tournaments (filterable by status, date) |
| POST | `/api/v1/tournaments` | Global `organizer` | Create a tournament (creator becomes the first Admin) |
| GET | `/api/v1/tournaments/{id}` | Public | Get tournament details |
| PATCH | `/api/v1/tournaments/{id}` | Co-organizer | Update tournament settings |
| DELETE | `/api/v1/tournaments/{id}` | Admin † | Delete a tournament at any stage. No confirmation field — the tier requirement is the guard. `204` on success. |
| POST | `/api/v1/tournaments/{id}/open-registration` | Co-organizer | Open registration |
| POST | `/api/v1/tournaments/{id}/start` | Co-organizer | Start tournament |
| POST | `/api/v1/tournaments/{id}/finish` | Co-organizer | Finish Swiss rounds |
| GET | `/api/v1/tournaments/{id}/export` | Public | Export OTR results (finished tournaments only) |

† Deleting a tournament that is `in_progress`, `playoff` or `finished` additionally requires the **global `admin` role** — tournament Admin alone is not enough, because the delete cascades to `tournament_results` and `matches` and so rewrites the career statistics of every player who attended (see 3.2). The delete is a hard delete with no undo; the only recovery is a database backup.

#### Player Statistics

Public, and covering finished tournaments only. Decklists never appear.

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/players/{name}/stats` | Public | Career totals and per-tournament finishes |
| GET | `/api/v1/players/{name}/matches` | Public | Match history, paginated (`page`, `per_page`) |
| GET | `/api/v1/players/{name}/head-to-head` | Public | Record against each opponent who has an account |
| GET | `/api/v1/users/me/stats` | Auth | Same payload as `/players/{name}/stats` for the caller |

`{name}` is the player's current display name, matched case-insensitively; an unknown name returns
`404 {"error": "player not found"}`. These live under `/players/` rather than `/users/` so that a
player whose display name is literally `me` cannot shadow `/users/me`.

In `/matches`, `opponent` is `null` for a bye, and `opponent.user_id` is `null` for a guest.
`opponent.display_name` is the opponent's current name (for linking) and `opponent.name_at_event` is
the name they played under; these differ after a rename. `/head-to-head` excludes byes and guests,
so its counts intentionally do not sum to the career match total.

#### Rounds & Results

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tournaments/{id}/rounds` | Public | List all rounds with pairings and results |
| GET | `/api/v1/tournaments/{id}/rounds/current` | Public | Get current round pairings |
| GET | `/api/v1/tournaments/{id}/rounds/{round}` | Public | Get specific round pairings/results |
| POST | `/api/v1/tournaments/{id}/rounds/current/results` | Judge | Submit match results (batch) |
| POST | `/api/v1/tournaments/{id}/rounds/{round}/results` | Co-organizer | Correct results in a completed round (batch, same body as above). `400` on an empty batch. |
| PUT | `/api/v1/tournaments/{id}/rounds/{round}` | Co-organizer | Replace a whole Swiss round — who played whom and what each match scored. Body: `{"pairings": [{"player_a": 1, "player_b": 2, "wins": 2, "losses": 0, "draws": 0}]}`; `player_b: -1` is a bye. Rejected with the offending player named if the participant set or bye count differs from the round being replaced. Replaces the resource the matching `GET` returns. |
| POST | `/api/v1/tournaments/{id}/rounds/next` | Co-organizer | Advance to next round |
| GET | `/api/v1/tournaments/{id}/round-timer` | Public | Current round clock. This is what the tournament page polls. |
| POST | `/api/v1/tournaments/{id}/round-timer` | Judge | `{"minutes": N}` starts/restarts; `{"action": "pause"\|"resume"}` freezes/continues. |
| DELETE | `/api/v1/tournaments/{id}/round-timer` | Judge | Clear the clock. `204` on success. |

The round-timer `GET` is a `200` in every case, including when no round is live or no clock has been
started — `state` is then `"none"`. It is polled continuously by every open tournament page, so a
`404` would be indistinguishable from a broken deployment. `remaining_seconds` goes **negative**
once the round is in overtime; the sign is what tells the client to count up rather than down.
`server_now` is returned so a client can correct for a wrong device clock rather than trusting it.

The response carries **`Cache-Control: no-store`**, and the client asks for `cache: 'no-store'`. Both
halves matter. Every open tournament page polls this one unchanging URL on a timer, and under the
default fetch cache mode browsers answer the repeats out of their memory cache — the page's view of
the clock then freezes at whatever it was when the page loaded, so a started timer never appears and
a cleared one never goes away until the viewer refreshes by hand. `TestRoundTimerAPI_GetIsNotCacheable`
pins the header.

```json
{"state": "running", "round": 3, "playoff": false, "round_label": "Round 3",
 "duration_seconds": 3000, "ends_at": "2026-11-13T19:42:00Z",
 "paused_at": null, "remaining_seconds": 1247, "server_now": "2026-11-13T19:21:13Z"}
```

#### Standings

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tournaments/{id}/standings` | Public | Get current standings |

#### Players & Registration

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tournaments/{id}/players` | Public | List registered players |
| POST | `/api/v1/tournaments/{id}/players` | Player | Register for tournament |
| DELETE | `/api/v1/tournaments/{id}/players/me` | Player | Unregister from tournament |
| POST | `/api/v1/tournaments/{id}/players/add` | Co-organizer | Add a guest player. JSON body: `{"player_name": "..."}`. Returns the created registration. Works in `scheduled`, `registration_open`, `in_progress`. |
| POST | `/api/v1/tournaments/{id}/players/{pid}/drop` | Judge | Drop a player. `pid` is interpreted as a `registration_id` pre-tournament (deletes the row) or as the swisstools `engine_player_id` once `in_progress`. |
| GET  | `/api/v1/tournaments/{id}/registrations/{regID}/decklist` | Judge | View the decklist on any registration (works for guests). |
| PUT  | `/api/v1/tournaments/{id}/registrations/{regID}/decklist` | Judge | Submit/replace a decklist on a player's behalf. |

#### Decklists

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tournaments/{id}/players/me/decklist` | Player | Get own decklist |
| PUT | `/api/v1/tournaments/{id}/players/me/decklist` | Player | Submit/update decklist |
| GET | `/api/v1/tournaments/{id}/players/{pid}/decklist` | Judge | View a player's decklist |

#### Playoff

| Method | Path | Auth | Description |
|---|---|---|---|
| POST | `/api/v1/tournaments/{id}/playoff/start` | Co-organizer | Start top cut bracket |
| GET | `/api/v1/tournaments/{id}/playoff` | Public | Get playoff bracket state |
| GET | `/api/v1/tournaments/{id}/playoff/rounds/current` | Public | Get current playoff round |
| POST | `/api/v1/tournaments/{id}/playoff/rounds/current/results` | Judge | Submit playoff results |
| POST | `/api/v1/tournaments/{id}/playoff/rounds/{round}/results` | Co-organizer | Correct results in a bracket round the playoff has already advanced past, including a finished one. `round` is 1-based here, matching the Swiss endpoints and `matches.round`. A drawn result is refused. |
| PUT | `/api/v1/tournaments/{id}/playoff/rounds/{round}` | Co-organizer | Replace a whole bracket round, same body as the Swiss `PUT`. Byes are refused. Later bracket rounds keep the players who actually played them. |
| POST | `/api/v1/tournaments/{id}/playoff/rounds/next` | Co-organizer | Advance playoff round |

#### Staff

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/tournaments/{id}/staff` | Public | List the tournament's staff (user ID, display name, tier, granted-by, granted-at). |
| GET | `/api/v1/tournaments/{id}/staff/search?q=...` | Admin | DisplayName typeahead for the grant form. Returns up to 10 `{id, display_name}` matches (case-insensitive substring). Empty query returns `[]`. |
| POST | `/api/v1/tournaments/{id}/staff` | Admin | Grant access. JSON body: `{"user_id": N, "tier": "..."}` or `{"display_name": "...", "tier": "..."}` (when both are present `user_id` wins). Returns `409` if the user is already on staff — use `PATCH` instead. Sends a best-effort email to the new staff member. |
| PATCH | `/api/v1/tournaments/{id}/staff/{userID}` | Admin | Change a staff member's tier. JSON body: `{"tier": "..."}`. Returns `409` if demoting the last admin. |
| DELETE | `/api/v1/tournaments/{id}/staff/{userID}` | Admin or self | Revoke access. Authenticated users may revoke their own row. Returns `409` if removing the last admin. |

#### Users & API Keys

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/users/me` | Any | Get current user profile |
| PATCH | `/api/v1/users/me` | Any | Update own profile. Body: any of `display_name`, `email`, `password`; `current_password` is required alongside `email` or `password`. 409 if the name or address is taken. A password change revokes other sessions; an email change applies immediately and marks the address unverified, since there is no link to click over the API. |
| POST | `/api/v1/users/me/api-keys` | Any | Create a new API key (returns full key once) |
| GET | `/api/v1/users/me/api-keys` | Any | List API keys (prefix + name only) |
| DELETE | `/api/v1/users/me/api-keys/{id}` | Any | Revoke an API key |

#### Admin

| Method | Path | Auth | Description |
|---|---|---|---|
| GET | `/api/v1/admin/users` | Admin | List all users |
| PATCH | `/api/v1/admin/users/{id}` | Admin | Update user roles |

---

## 8. Tournament Results Export Format

Since no widely-adopted open standard exists for Swiss tournament results, OpenSwiss defines a JSON export format called **OpenSwiss Tournament Record (OTR)**.

### 8.1 OTR Schema (v1)

```json
{
  "otr_version": 1,
  "tournament": {
    "name": "Friday Night Swiss",
    "date": "2026-04-14T19:00:00Z",
    "location": "Local Game Store",
    "format": "Swiss",
    "swiss_rounds": 4,
    "player_count": 16,
    "points_win": 3,
    "points_draw": 1,
    "points_loss": 0,
    "top_cut": 8
  },
  "players": [
    {
      "id": 1,
      "name": "Alice",
      "external_id": 10101,
      "final_rank": 1,
      "points": 12,
      "record": { "wins": 4, "losses": 0, "draws": 0 },
      "tiebreakers": {
        "opponent_match_win_pct": 0.6875,
        "game_win_pct": 0.8333,
        "opponent_game_win_pct": 0.5912
      },
      "decklist": {
        "main": { "Lightning Bolt": 4, "Mountain": 20 },
        "sideboard": { "Tormod's Crypt": 2 }
      }
    }
  ],
  "rounds": [
    {
      "round_number": 1,
      "pairings": [
        {
          "player_a": { "id": 1, "wins": 2 },
          "player_b": { "id": 2, "wins": 1 },
          "draws": 0
        },
        {
          "player_a": { "id": 3, "wins": 0 },
          "player_b": null,
          "draws": 0
        }
      ]
    }
  ],
  "playoff": {
    "seeds": [1, 3, 5, 7, 2, 4, 6, 8],
    "rounds": [
      {
        "round_name": "Quarterfinals",
        "pairings": [
          {
            "player_a": { "id": 1, "wins": 2 },
            "player_b": { "id": 8, "wins": 0 },
            "draws": 0
          }
        ]
      },
      {
        "round_name": "Semifinals",
        "pairings": []
      },
      {
        "round_name": "Finals",
        "pairings": []
      }
    ],
    "winner": { "id": 1, "name": "Alice" }
  }
}
```

### 8.2 Design Notes

- `player_b: null` represents a bye.
- `external_id` is optional and intended for linking to an external player database.
- Decklists are included only if the tournament had decklists enabled and public.
- The `playoff` key is only present if the tournament had a top cut. It includes seeding, all bracket rounds with results, and the winner.
- `top_cut` in the tournament metadata is 0 or absent if no top cut was used.
- Bracket round names are derived from the bracket size (Quarterfinals, Semifinals, Finals, etc.).
- The format is intentionally game-agnostic.

---

## 9. Key Implementation Details

### 9.1 swisstools Integration Strategy

Each tournament operation follows this pattern:

```
1. Load engine_state from DB → swisstools.LoadTournament(data)
2. Perform operation (AddResult, NextRound, Pair, etc.)
3. Serialize state → tournament.DumpTournament()
4. Save engine_state back to DB
```

All engine mutations are wrapped in a database transaction. The engine_state column is loaded with `SELECT ... FOR UPDATE` to prevent concurrent modifications.

### 9.2 Mapping Users to Engine Players

When a player registers for a tournament, we:

1. Call `swisstools.AddPlayer(displayName)` on the engine.
2. Call `swisstools.GetPlayerID(displayName)` to get the internal ID.
3. Call `swisstools.SetPlayerExternalID(internalID, user.ID)` to link back.
4. Store `engine_player_id` in the `registrations` table.

This two-way mapping lets us translate between swisstools pairings/standings and our user system.

### 9.3 Project Structure

```
openswiss/
├── cmd/
│   └── openswiss/
│       └── main.go              # Entry point, config loading, server startup
├── internal/
│   ├── auth/                    # Authentication, sessions, middleware, API key validation
│   ├── db/                      # Database connection, queries
│   ├── engine/                  # swisstools wrapper (load/mutate/save pattern)
│   │   ├── amend.go             # Result corrections, shared by web and REST
│   │   ├── engine.go            # WithTournamentEngine, projection hooks
│   │   └── round.go             # Which round is live
│   ├── results/                 # Statistics projection (build / write / clear)
│   ├── handlers/                # HTTP handlers organized by domain
│   │   ├── admin.go
│   │   ├── auth.go
│   │   ├── player.go
│   │   ├── round_edit.go        # Correcting results in a completed round
│   │   └── tournament.go
│   ├── api/                     # REST API handlers (JSON)
│   │   ├── tournaments.go
│   │   ├── players.go
│   │   ├── rounds.go
│   │   ├── playoff.go
│   │   ├── users.go
│   │   └── admin.go
│   ├── models/                  # Domain types
│   ├── export/                  # OTR export logic
│   └── middleware/              # HTTP middleware (auth, roles, logging, rate limiting)
├── migrations/                  # SQL migration files
├── templates/                   # Go HTML templates (embedded into the binary)
│   ├── layouts/
│   ├── partials/                # {{define}} blocks shared between pages
│   └── pages/
├── static/                      # CSS, JS (minimal), favicon (embedded into the binary)
├── go.mod
├── go.sum
├── LICENSE                      # AGPL-3.0
├── README.md
└── SPEC.md
```

---

## 10. swisstools API Summary

All previously identified library gaps have been resolved. Key additions used by OpenSwiss:

| Feature | Method(s) | Notes |
|---|---|---|
| Round history | `GetRoundByNumber(round int) ([]Pairing, error)` | 1-based round number |
| Match result access | `Pairing.PlayerAWins()`, `PlayerBWins()`, `Draws()` | Readable on any pairing |
| Explicit finish | `FinishTournament() error` | Records standings, marks finished |
| Auto-finish | `SetMaxRounds(n int)` / `GetMaxRounds() int` | `NextRound()` auto-finishes when cap reached |
| Player listing | `GetPlayers() map[int]Player` | Full copy, includes removed players |
| Player type | All fields exported | `Name`, `Points`, `Wins`, `Losses`, `Draws`, `GameWins`, `GameLosses`, `GameDraws`, `Notes`, `Removed`, `RemovedInRound`, `ExternalID`, `Decklist` |
| Final standings (v0.4.0) | `GetFinalStandings() []PlayerStanding` | Includes dropped players, ranked in place by the same keys as `GetStandings()`. `PlayerStanding` gained `Removed` / `RemovedInRound`. Used for all display and for the statistics projection. `GetStandings()` still omits dropped players and remains the view that decides who is competing — `StartPlayoff()` seeds the top cut from it, so a dropped player must never appear there. |
| Playoff bracket | `StartPlayoff(topN int) error` | Seeds top N from Swiss standings; N must be power of 2 |
| Playoff pairings | `GetPlayoffRound()`, `GetPlayoffRoundByNumber(round int)` | 0-based round index for bracket |
| Playoff results | `AddPlayoffResult(id, wins, losses, draws int) error` | Draws recorded but one player must have more wins |
| Playoff advance | `NextPlayoffRound() error` | Validates results, pairs winners or finishes |
| Playoff state | `GetPlayoff() *Playoff`, `GetPlayoffStatus() string` | `none`, `in_progress`, `finished` |
| Pairing corrections (v0.8.0) | `SetRoundPairings(round int, pairings []RoundPairing) error`, `SetPlayoffRoundPairings(...)`, `GetRoundPairings(round int)`, `GetPlayoffRoundPairings(round int)` | Replace a whole round's pairings *and* results, in any round including a completed one. Not blocked by recorded results, which is the point — a completed round has one on every pairing, and byes have carried config-derived results from birth. The engine enforces re-partition-only: same participants, same bye count, no player twice, byes only as `PlayerB` and always re-scored from config; it leaves the round untouched on any error and names the offending player. The getters return copies, so a round can be read, edited and written back. |
| Result corrections (v0.6.0) | `SetResult(round, id, wins, losses, draws int) error`, `RecomputeStandings() error`, `SetPlayoffResult(round, id, wins, losses, draws int) error` | `SetResult` writes into any 1-based Swiss round, including a completed one, and does not touch cumulative stats; `RecomputeStandings` zeroes every player's `Points`/`Wins`/`Losses`/`Draws`/`GameWins`/`GameLosses`/`GameDraws` and replays the completed rounds (`1..currentRound-1`, plus the current round once finished), preserving identity and metadata. `SetPlayoffResult` takes a 0-based bracket index and works after the playoff has finished. None of the three changes pairings or bracket structure. |
| Manual pairing modification (v0.5.0) | `SwapPlayers`, `SetPairing`, `RemovePairing`, and the `*Playoff*` variants | Current round only. **Not yet used by OpenSwiss.** Note that v0.5.0 also made `UpdatePlayerStandings()` reject a round in which any active player is unpaired, which is why adding a late entry mid-round currently blocks the round advance (openswiss#9). |
| Persistence | `DumpTournament()` / `LoadTournament()` | Includes playoff state when present |

---

## 11. Out of Scope (Future Work)

These are explicitly deferred and not part of the initial build:

- Live partial-update interactivity (htmx, Hotwire/Turbo, or WebSockets) **in general**. Standings and pairings still refresh on a full page reload. The one exception is the round timer (4.5), which ticks client-side and polls `GET /api/v1/tournaments/{id}/round-timer` so a page left open mid-round stays correct: a clock that is wrong until you refresh is worse than no clock. That poll is a single small JSON read from `static/round-timer.js` every 5 seconds — plus an immediate one whenever the tab regains focus, so returning to a page left open mid-round shows the current clock at once rather than after the next interval. Hidden tabs are not polled. It introduces no framework and no build step.
- Judge/staff role
- Multi-day events with separate Swiss and playoff scheduling
- Payment integration
- Native mobile app (the responsive web UI serves mobile users)
- GraphQL API
- OAuth / social login
- API webhook/event notifications

---

## 12. Summary

| Aspect | Decision |
|---|---|
| Stack | Go + chi + PostgreSQL |
| Auth | Sessions (web) + API keys (REST), bcrypt, email verification, per-account lockout |
| Tournament Engine | swisstools v0.2.0 (JSON state persisted in DB, includes playoff) |
| Frontend | Server-rendered Go templates, mobile-first responsive CSS (one polling script: the round timer) |
| API | REST JSON under `/api/v1/`, bearer token auth |
| Export Format | OTR v1 (JSON, game-agnostic) |
| License | AGPL-3.0 |

---

**Please review this specification and let me know if everything looks good, or if there are any features to add, remove, or modify.**
