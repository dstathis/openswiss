package engine

import (
	"fmt"
	"log/slog"

	st "github.com/dstathis/swisstools"
)

// Amendment is one match's corrected result, stated from the point of view of
// the player identified by PlayerID: Wins/Losses/Draws are games that player
// won, lost and drew.
type Amendment struct {
	PlayerID int
	Wins     int
	Losses   int
	Draws    int
}

// Correction says who is amending what, so the change can be recorded. There is
// no audit table -- this log line is the only record of a correction, and it
// matters because amending a finished tournament rewrites the public career
// statistics of everyone who attended.
//
// Logging lives down here rather than in the handlers so that the web form and
// the REST endpoint produce identical records and neither can forget to.
type Correction struct {
	TournamentID int64
	Round        int // 1-based, for both Swiss and bracket rounds
	ActorUserID  int64
}

// AmendSwissRound corrects results in a Swiss round -- including one that has
// already been completed, in a tournament that has already finished -- and
// rebuilds every player's cumulative totals from the stored round results, so
// points, records and tiebreakers all follow.
//
// Pairings are never touched. Correcting round 1 does not re-pair round 2:
// those matches were actually played between those people, so a correction
// fixes the record of a game, not the history of who sat down together.
//
// RecomputeStandings runs once for the whole batch rather than once per
// amendment, so a form that posts every match on the page costs one replay.
func AmendSwissRound(eng *st.Tournament, c Correction, as []Amendment) error {
	if len(as) == 0 {
		return nil
	}

	pairings, err := eng.GetRoundByNumber(c.Round)
	if err != nil {
		return fmt.Errorf("round %d: %w", c.Round, err)
	}
	before := snapshotResults(pairings, as)

	for _, a := range as {
		if err := eng.SetResult(c.Round, a.PlayerID, a.Wins, a.Losses, a.Draws); err != nil {
			return fmt.Errorf("correcting round %d result for player %d: %w", c.Round, a.PlayerID, err)
		}
	}
	if err := eng.RecomputeStandings(); err != nil {
		return fmt.Errorf("recomputing standings after correcting round %d: %w", c.Round, err)
	}

	logCorrections(c, false, as, before)
	return nil
}

// AmendPlayoffRound corrects results in a playoff round, including one the
// bracket has already advanced past and one in a playoff that has finished.
//
// Later bracket rounds are left alone, for the same reason Swiss pairings are:
// they record matches that were actually played, whoever the engine now says
// won the earlier one. A correction that flips a semifinal therefore leaves the
// final recording the two players who actually played it.
//
// Correction.Round is 1-based, matching matches.round and engine.LiveRound, and
// is converted to the engine's 0-based bracket index here so that nothing above
// this package has to know about the difference.
//
// No recompute is needed: playoff results never reach cumulative player stats.
// Only NextPlayoffRound reads them, to derive who advances.
func AmendPlayoffRound(eng *st.Tournament, c Correction, as []Amendment) error {
	if len(as) == 0 {
		return nil
	}

	// Validate the whole batch before writing any of it. A playoff match has no
	// draw outcome -- NextPlayoffRound refuses to advance one -- so rejecting it
	// at entry gives a better error than one surfacing a round later.
	for _, a := range as {
		if a.Wins == a.Losses {
			return fmt.Errorf("playoff match for player %d cannot be drawn - one player must advance", a.PlayerID)
		}
	}

	pairings, err := eng.GetPlayoffRoundByNumber(c.Round - 1)
	if err != nil {
		return fmt.Errorf("playoff round %d: %w", c.Round, err)
	}
	before := snapshotResults(pairings, as)

	for _, a := range as {
		if err := eng.SetPlayoffResult(c.Round-1, a.PlayerID, a.Wins, a.Losses, a.Draws); err != nil {
			return fmt.Errorf("correcting playoff round %d result for player %d: %w", c.Round, a.PlayerID, err)
		}
	}

	logCorrections(c, true, as, before)
	return nil
}

// snapshotResults records what each amended match held beforehand, keyed by the
// player the amendment names, so the log can report the change rather than just
// the new value. Results are stated from that player's point of view, matching
// Amendment.
func snapshotResults(pairings []st.Pairing, as []Amendment) map[int]Amendment {
	before := make(map[int]Amendment, len(as))
	for _, a := range as {
		for _, p := range pairings {
			switch a.PlayerID {
			case p.PlayerA():
				before[a.PlayerID] = Amendment{a.PlayerID, p.PlayerAWins(), p.PlayerBWins(), p.Draws()}
			case p.PlayerB():
				before[a.PlayerID] = Amendment{a.PlayerID, p.PlayerBWins(), p.PlayerAWins(), p.Draws()}
			default:
				continue
			}
			break
		}
	}
	return before
}

func logCorrections(c Correction, playoff bool, as []Amendment, before map[int]Amendment) {
	for _, a := range as {
		old, ok := before[a.PlayerID]
		oldStr := "unknown"
		if ok {
			oldStr = score(old)
		}
		slog.Info("match result corrected",
			"tournament_id", c.TournamentID,
			"round", c.Round,
			"playoff", playoff,
			"player_id", a.PlayerID,
			"old", oldStr,
			"new", score(a),
			"actor_user_id", c.ActorUserID,
		)
	}
}

func score(a Amendment) string {
	return fmt.Sprintf("%d-%d-%d", a.Wins, a.Losses, a.Draws)
}

// Repairing is one match in a re-partitioned round. PlayerBID may be
// swisstools.BYE_OPPONENT_ID, which the engine accepts only in that slot.
// Results are from player A's point of view; all three being
// swisstools.UNINITIALIZED_RESULT means the match has not been played.
type Repairing struct {
	PlayerAID int
	PlayerBID int
	Wins      int
	Losses    int
	Draws     int
}

// RepairSwissRound replaces who played whom in a Swiss round -- including one
// already completed, in a tournament that has already finished -- and rebuilds
// every player's cumulative totals, so points, records and tiebreakers follow.
//
// This is the other half of AmendSwissRound. That one fixes the record of a
// game; this one fixes the record of who sat down together. Changing a player's
// opponent moves OMW% and OGW%, which is why it cannot be done by correcting
// results alone.
//
// The round is re-partitioned, not re-populated: the engine rejects a proposal
// whose participant set or bye count differs from the round being replaced, and
// leaves the round untouched when it does. Later rounds are never re-paired --
// those matches were played between those people whatever this round now says.
func RepairSwissRound(eng *st.Tournament, c Correction, rows []Repairing) error {
	if len(rows) == 0 {
		return nil
	}

	before, err := eng.GetRoundPairings(c.Round)
	if err != nil {
		return fmt.Errorf("round %d: %w", c.Round, err)
	}

	if err := eng.SetRoundPairings(c.Round, toRoundPairings(rows)); err != nil {
		return fmt.Errorf("re-pairing round %d: %w", c.Round, err)
	}
	if err := eng.RecomputeStandings(); err != nil {
		return fmt.Errorf("recomputing standings after re-pairing round %d: %w", c.Round, err)
	}

	logRepair(eng, c, false, before)
	return nil
}

// RepairPlayoffRound replaces who played whom in a bracket round, including one
// the bracket has advanced past and one in a finished playoff.
//
// Later bracket rounds are left alone, for the same reason Swiss rounds are:
// they record matches that were actually played. No recompute either -- playoff
// results never reach cumulative player stats.
//
// Correction.Round is 1-based, matching matches.round and engine.LiveRound, and
// is converted to the engine's 0-based bracket index here so that nothing above
// this package has to know about the difference.
func RepairPlayoffRound(eng *st.Tournament, c Correction, rows []Repairing) error {
	if len(rows) == 0 {
		return nil
	}

	// The engine rejects byes in the bracket but has no opinion on draws, so
	// this rule lives here, as it does in AmendPlayoffRound: a playoff match has
	// no draw outcome, and refusing at entry beats a confusing error a round
	// later from NextPlayoffRound.
	for _, r := range rows {
		if r.PlayerBID != st.BYE_OPPONENT_ID && r.Wins == r.Losses {
			return fmt.Errorf("playoff match for player %d cannot be drawn - one player must advance", r.PlayerAID)
		}
	}

	before, err := eng.GetPlayoffRoundPairings(c.Round - 1)
	if err != nil {
		return fmt.Errorf("playoff round %d: %w", c.Round, err)
	}

	if err := eng.SetPlayoffRoundPairings(c.Round-1, toRoundPairings(rows)); err != nil {
		return fmt.Errorf("re-pairing playoff round %d: %w", c.Round, err)
	}

	logRepair(eng, c, true, before)
	return nil
}

func toRoundPairings(rows []Repairing) []st.RoundPairing {
	out := make([]st.RoundPairing, len(rows))
	for i, r := range rows {
		out[i] = st.RoundPairing{
			PlayerA:     r.PlayerAID,
			PlayerB:     r.PlayerBID,
			PlayerAWins: r.Wins,
			PlayerBWins: r.Losses,
			Draws:       r.Draws,
		}
	}
	return out
}

// logRepair records the matches whose two players changed, reading the round
// back from the engine so the log reports what was actually stored rather than
// what was asked for. Called after the write succeeds, so there is no line for
// a rejected proposal.
func logRepair(eng *st.Tournament, c Correction, playoff bool, before []st.RoundPairing) {
	var after []st.RoundPairing
	var err error
	if playoff {
		after, err = eng.GetPlayoffRoundPairings(c.Round - 1)
	} else {
		after, err = eng.GetRoundPairings(c.Round)
	}
	if err != nil {
		return
	}

	was := make(map[int]int, len(before)*2)
	for _, p := range before {
		was[p.PlayerA] = p.PlayerB
		if p.PlayerB != st.BYE_OPPONENT_ID {
			was[p.PlayerB] = p.PlayerA
		}
	}

	for _, p := range after {
		// Report from player A's side only, so a changed match logs once.
		if opp, known := was[p.PlayerA]; known && opp == p.PlayerB {
			continue
		}
		slog.Info("round re-paired",
			"tournament_id", c.TournamentID,
			"round", c.Round,
			"playoff", playoff,
			"player_a", p.PlayerA,
			"player_b", p.PlayerB,
			"player_a_previous_opponent", was[p.PlayerA],
			"result", fmt.Sprintf("%d-%d-%d", p.PlayerAWins, p.PlayerBWins, p.Draws),
			"actor_user_id", c.ActorUserID,
		)
	}

	if !playoff {
		warnRematches(eng, c)
	}
}

// warnRematches reports a pair who now appear as opponents in more than one
// Swiss round. The engine allows this deliberately -- it may be what actually
// happened -- so a log line is the only signal that an unusual state was
// entered on purpose.
func warnRematches(eng *st.Tournament, c Correction) {
	type pair struct{ lo, hi int }
	seen := make(map[pair][]int)

	for round := 1; ; round++ {
		pairings, err := eng.GetRoundPairings(round)
		if err != nil {
			break
		}
		for _, p := range pairings {
			if p.PlayerB == st.BYE_OPPONENT_ID {
				continue
			}
			lo, hi := p.PlayerA, p.PlayerB
			if lo > hi {
				lo, hi = hi, lo
			}
			k := pair{lo, hi}
			seen[k] = append(seen[k], round)
		}
	}

	for k, rounds := range seen {
		if len(rounds) < 2 {
			continue
		}
		slog.Warn("players are now paired in more than one round",
			"tournament_id", c.TournamentID,
			"player_a", k.lo,
			"player_b", k.hi,
			"rounds", rounds,
		)
	}
}
