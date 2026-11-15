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
