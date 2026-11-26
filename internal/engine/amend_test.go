package engine

import (
	"testing"

	st "github.com/dstathis/swisstools"
)

// playedSwiss builds a finished two-round Swiss tournament with four players.
// Pair randomizes within point groups, so tests read the pairings back rather
// than assuming who met whom.
func playedSwiss(t *testing.T) st.Tournament {
	t.Helper()
	tourn := st.NewTournament()
	for _, name := range []string{"Alice", "Bob", "Carol", "Dave"} {
		if err := tourn.AddPlayer(name); err != nil {
			t.Fatalf("AddPlayer %s: %v", name, err)
		}
	}
	tourn.SetMaxRounds(2)
	if err := tourn.StartTournament(); err != nil {
		t.Fatalf("StartTournament: %v", err)
	}
	for round := 1; round <= 2; round++ {
		for _, p := range tourn.GetRound() {
			if p.PlayerB() == st.BYE_OPPONENT_ID {
				continue
			}
			if err := tourn.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
				t.Fatalf("AddResult round %d: %v", round, err)
			}
		}
		if err := tourn.NextRound(); err != nil {
			t.Fatalf("NextRound %d: %v", round, err)
		}
		if round == 1 {
			if err := tourn.Pair(false); err != nil {
				t.Fatalf("Pair round 2: %v", err)
			}
		}
	}
	if tourn.GetStatus() != "finished" {
		t.Fatalf("fixture should be finished, got %q", tourn.GetStatus())
	}
	return tourn
}

func snapshotRound(t *testing.T, tourn *st.Tournament, round int) []st.Pairing {
	t.Helper()
	pairings, err := tourn.GetRoundByNumber(round)
	if err != nil {
		t.Fatalf("GetRoundByNumber(%d): %v", round, err)
	}
	return append([]st.Pairing(nil), pairings...)
}

func TestAmendSwissRound_FlipsResultAndStandings(t *testing.T) {
	tourn := playedSwiss(t)

	round1 := snapshotRound(t, &tourn, 1)
	round2Before := snapshotRound(t, &tourn, 2)

	// Alice's round-1 match, whoever she was paired against.
	var match st.Pairing
	for _, p := range round1 {
		if p.PlayerB() != st.BYE_OPPONENT_ID {
			match = p
			break
		}
	}
	winnerID, loserID := match.PlayerA(), match.PlayerB()

	winnerBefore, _ := tourn.GetPlayerById(winnerID)
	loserBefore, _ := tourn.GetPlayerById(loserID)

	// Flip it: the recorded 2-0 win becomes a 0-2 loss.
	err := AmendSwissRound(&tourn, Correction{TournamentID: 1, Round: 1},
		[]Amendment{{PlayerID: winnerID, Wins: 0, Losses: 2, Draws: 0}})
	if err != nil {
		t.Fatalf("AmendSwissRound: %v", err)
	}

	winnerAfter, _ := tourn.GetPlayerById(winnerID)
	loserAfter, _ := tourn.GetPlayerById(loserID)

	if got, want := winnerAfter.Points, winnerBefore.Points-3; got != want {
		t.Errorf("former winner points = %d, want %d", got, want)
	}
	if got, want := loserAfter.Points, loserBefore.Points+3; got != want {
		t.Errorf("former loser points = %d, want %d", got, want)
	}
	if got, want := winnerAfter.Wins, winnerBefore.Wins-1; got != want {
		t.Errorf("former winner wins = %d, want %d", got, want)
	}
	if got, want := loserAfter.Wins, loserBefore.Wins+1; got != want {
		t.Errorf("former loser wins = %d, want %d", got, want)
	}
	// Game records follow too: the 2-0 became 0-2 for each side.
	if got, want := winnerAfter.GameWins, winnerBefore.GameWins-2; got != want {
		t.Errorf("former winner game wins = %d, want %d", got, want)
	}
	if got, want := loserAfter.GameWins, loserBefore.GameWins+2; got != want {
		t.Errorf("former loser game wins = %d, want %d", got, want)
	}

	// The whole point: later rounds were played as paired, so they stand.
	round2After := snapshotRound(t, &tourn, 2)
	if len(round2After) != len(round2Before) {
		t.Fatalf("round 2 pairing count changed: %d -> %d", len(round2Before), len(round2After))
	}
	for i := range round2Before {
		if round2After[i] != round2Before[i] {
			t.Errorf("round 2 pairing %d changed: %+v -> %+v", i, round2Before[i], round2After[i])
		}
	}

	// And the stored round-1 result is the corrected one.
	corrected := snapshotRound(t, &tourn, 1)
	for _, p := range corrected {
		if p.PlayerA() == winnerID && p.PlayerB() == loserID {
			if p.PlayerAWins() != 0 || p.PlayerBWins() != 2 {
				t.Errorf("stored result = %d-%d, want 0-2", p.PlayerAWins(), p.PlayerBWins())
			}
		}
	}
}

func TestAmendSwissRound_SameValuesChangeNothing(t *testing.T) {
	tourn := playedSwiss(t)

	before := tourn.GetPlayers()
	match := snapshotRound(t, &tourn, 1)[0]
	if match.PlayerB() == st.BYE_OPPONENT_ID {
		t.Skip("first pairing is a bye")
	}

	// Re-applying what is already stored must be a no-op, which is what makes
	// submitting an untouched form safe.
	err := AmendSwissRound(&tourn, Correction{TournamentID: 1, Round: 1},
		[]Amendment{{PlayerID: match.PlayerA(), Wins: match.PlayerAWins(), Losses: match.PlayerBWins(), Draws: match.Draws()}})
	if err != nil {
		t.Fatalf("AmendSwissRound: %v", err)
	}

	for id, after := range tourn.GetPlayers() {
		if before[id].Points != after.Points || before[id].Wins != after.Wins ||
			before[id].Losses != after.Losses || before[id].Draws != after.Draws ||
			before[id].GameWins != after.GameWins || before[id].GameLosses != after.GameLosses {
			t.Errorf("player %d totals changed: %+v -> %+v", id, before[id], after)
		}
	}
}

func TestAmendSwissRound_NoAmendmentsIsNoOp(t *testing.T) {
	tourn := playedSwiss(t)
	before := tourn.GetPlayers()

	if err := AmendSwissRound(&tourn, Correction{TournamentID: 1, Round: 1}, nil); err != nil {
		t.Fatalf("AmendSwissRound with no amendments: %v", err)
	}
	for id, after := range tourn.GetPlayers() {
		if before[id].Points != after.Points {
			t.Errorf("player %d points changed with no amendments", id)
		}
	}
}

func TestAmendSwissRound_RoundOutOfRange(t *testing.T) {
	tourn := playedSwiss(t)
	err := AmendSwissRound(&tourn, Correction{TournamentID: 1, Round: 99},
		[]Amendment{{PlayerID: 1, Wins: 2, Losses: 0, Draws: 0}})
	if err == nil {
		t.Fatal("expected an error for a round that does not exist")
	}
}

// playedPlayoff finishes the Swiss rounds, runs a full top-4 bracket, and
// returns the tournament with the playoff finished.
func playedPlayoff(t *testing.T) st.Tournament {
	t.Helper()
	tourn := playedSwiss(t)
	if err := tourn.StartPlayoff(4); err != nil {
		t.Fatalf("StartPlayoff: %v", err)
	}
	for {
		for _, p := range tourn.GetPlayoffRound() {
			if err := tourn.AddPlayoffResult(p.PlayerA(), 2, 0, 0); err != nil {
				t.Fatalf("AddPlayoffResult: %v", err)
			}
		}
		if err := tourn.NextPlayoffRound(); err != nil {
			t.Fatalf("NextPlayoffRound: %v", err)
		}
		if tourn.GetPlayoffStatus() == "finished" {
			return tourn
		}
	}
}

func TestAmendPlayoffRound_LeavesBracketIntact(t *testing.T) {
	tourn := playedPlayoff(t)

	pl := tourn.GetPlayoff()
	roundCount := len(pl.Rounds)
	currentRound := pl.CurrentRound
	finished := pl.Finished
	finalBefore := append([]st.Pairing(nil), pl.Rounds[len(pl.Rounds)-1]...)
	semisBefore := append([]st.Pairing(nil), pl.Rounds[0]...)
	playersBefore := tourn.GetPlayers()

	// Flip a semifinal. Round is 1-based here; the engine's 0-based index is
	// AmendPlayoffRound's business.
	semi := semisBefore[0]
	err := AmendPlayoffRound(&tourn, Correction{TournamentID: 1, Round: 1},
		[]Amendment{{PlayerID: semi.PlayerA(), Wins: 0, Losses: 2, Draws: 0}})
	if err != nil {
		t.Fatalf("AmendPlayoffRound: %v", err)
	}

	pl = tourn.GetPlayoff()
	if len(pl.Rounds) != roundCount {
		t.Errorf("bracket round count changed: %d -> %d", roundCount, len(pl.Rounds))
	}
	if pl.CurrentRound != currentRound {
		t.Errorf("CurrentRound changed: %d -> %d", currentRound, pl.CurrentRound)
	}
	if pl.Finished != finished {
		t.Errorf("Finished changed: %v -> %v", finished, pl.Finished)
	}
	// The final keeps the two players who actually played it, even though the
	// engine now says the other player won the semifinal.
	finalAfter := pl.Rounds[len(pl.Rounds)-1]
	for i := range finalBefore {
		if finalAfter[i] != finalBefore[i] {
			t.Errorf("final pairing %d changed: %+v -> %+v", i, finalBefore[i], finalAfter[i])
		}
	}
	// The corrected semifinal result is stored.
	if got := pl.Rounds[0][0]; got.PlayerAWins() != 0 || got.PlayerBWins() != 2 {
		t.Errorf("corrected semifinal = %d-%d, want 0-2", got.PlayerAWins(), got.PlayerBWins())
	}
	// Playoff results never reach cumulative player stats, so nothing moved.
	for id, after := range tourn.GetPlayers() {
		if playersBefore[id].Points != after.Points {
			t.Errorf("player %d points changed from a playoff correction", id)
		}
	}
}

func TestAmendPlayoffRound_RejectsDraw(t *testing.T) {
	tourn := playedPlayoff(t)
	semi := tourn.GetPlayoff().Rounds[0][0]

	err := AmendPlayoffRound(&tourn, Correction{TournamentID: 1, Round: 1},
		[]Amendment{{PlayerID: semi.PlayerA(), Wins: 1, Losses: 1, Draws: 1}})
	if err == nil {
		t.Fatal("expected a drawn playoff result to be rejected")
	}
}

func TestAmendPlayoffRound_RejectsDrawBeforeWritingAnything(t *testing.T) {
	tourn := playedPlayoff(t)
	semisBefore := append([]st.Pairing(nil), tourn.GetPlayoff().Rounds[0]...)

	// A valid correction followed by a drawn one: neither may be written.
	err := AmendPlayoffRound(&tourn, Correction{TournamentID: 1, Round: 1}, []Amendment{
		{PlayerID: semisBefore[0].PlayerA(), Wins: 0, Losses: 2, Draws: 0},
		{PlayerID: semisBefore[1].PlayerA(), Wins: 1, Losses: 1, Draws: 0},
	})
	if err == nil {
		t.Fatal("expected the batch to be rejected")
	}
	for i, p := range tourn.GetPlayoff().Rounds[0] {
		if p != semisBefore[i] {
			t.Errorf("semifinal %d was written despite the batch failing: %+v -> %+v", i, semisBefore[i], p)
		}
	}
}

// repairingsFrom turns a round into the Repairing rows a caller would submit,
// so a test can edit one or two of them rather than hand-building a whole round.
func repairingsFrom(t *testing.T, tourn *st.Tournament, round int) []Repairing {
	t.Helper()
	pairings, err := tourn.GetRoundPairings(round)
	if err != nil {
		t.Fatalf("GetRoundPairings(%d): %v", round, err)
	}
	rows := make([]Repairing, len(pairings))
	for i, p := range pairings {
		rows[i] = Repairing{
			PlayerAID: p.PlayerA,
			PlayerBID: p.PlayerB,
			Wins:      p.PlayerAWins,
			Losses:    p.PlayerBWins,
			Draws:     p.Draws,
		}
	}
	return rows
}

// A transposition changes who faced whom without touching anyone's record, so
// points stay put and only the tiebreakers move -- and they only move when the
// exchanged opponents have different records, which is what this fixture sets up.
func TestRepairSwissRound_TranspositionMovesTiebreakersNotPoints(t *testing.T) {
	tourn := playedSwiss(t)

	round1 := repairingsFrom(t, &tourn, 1)
	if len(round1) != 2 {
		t.Fatalf("expected 2 pairings in round 1, got %d", len(round1))
	}
	round2Before := snapshotRound(t, &tourn, 2)

	// Swap the two player Bs. Each A still beats its B 2-0, so every player's
	// win/loss record is identical afterwards -- only their opponent changed.
	a0, b0 := round1[0].PlayerAID, round1[0].PlayerBID
	a1, b1 := round1[1].PlayerAID, round1[1].PlayerBID
	if b0 == st.BYE_OPPONENT_ID || b1 == st.BYE_OPPONENT_ID {
		t.Skip("fixture produced a bye; this test needs two real matches")
	}
	round1[0].PlayerBID = b1
	round1[1].PlayerBID = b0

	before := tourn.GetPlayers()
	beforeTB := map[int]st.TiebreakerData{}
	for _, s := range tourn.GetFinalStandings() {
		beforeTB[s.PlayerID] = s.Tiebreakers
	}

	if err := RepairSwissRound(&tourn, Correction{TournamentID: 1, Round: 1}, round1); err != nil {
		t.Fatalf("RepairSwissRound: %v", err)
	}

	// Records are untouched: the same players won and lost the same matches.
	for id, after := range tourn.GetPlayers() {
		if before[id].Points != after.Points || before[id].Wins != after.Wins || before[id].Losses != after.Losses {
			t.Errorf("player %d record changed by a record-preserving transposition: %+v -> %+v",
				id, before[id], after)
		}
	}

	// The stored pairing is the new one.
	got := repairingsFrom(t, &tourn, 1)
	if got[0].PlayerAID != a0 || got[0].PlayerBID != b1 {
		t.Errorf("pairing 0 = %d vs %d, want %d vs %d", got[0].PlayerAID, got[0].PlayerBID, a0, b1)
	}
	if got[1].PlayerAID != a1 || got[1].PlayerBID != b0 {
		t.Errorf("pairing 1 = %d vs %d, want %d vs %d", got[1].PlayerAID, got[1].PlayerBID, a1, b0)
	}

	// Later rounds stand.
	round2After := snapshotRound(t, &tourn, 2)
	for i := range round2Before {
		if round2After[i] != round2Before[i] {
			t.Errorf("round 2 pairing %d changed: %+v -> %+v", i, round2Before[i], round2After[i])
		}
	}

	// Tiebreakers are re-derived from the new opponents. With four players over
	// two rounds the exchanged opponents have different records, so at least one
	// player's OMW% must move -- that is the whole reason this feature exists.
	moved := false
	for _, s := range tourn.GetFinalStandings() {
		if s.Tiebreakers.OpponentMatchWinPct != beforeTB[s.PlayerID].OpponentMatchWinPct ||
			s.Tiebreakers.OpponentGameWinPct != beforeTB[s.PlayerID].OpponentGameWinPct {
			moved = true
			break
		}
	}
	if !moved {
		t.Error("expected a transposition to move at least one player's opponent-derived tiebreakers")
	}
}

// Moving the bye to a different player moves the free win with it.
func TestRepairSwissRound_MovesTheBye(t *testing.T) {
	tourn := st.NewTournament()
	for _, name := range []string{"Alice", "Bob", "Carol"} {
		if err := tourn.AddPlayer(name); err != nil {
			t.Fatalf("AddPlayer: %v", err)
		}
	}
	tourn.SetMaxRounds(1)
	if err := tourn.StartTournament(); err != nil {
		t.Fatalf("StartTournament: %v", err)
	}
	for _, p := range tourn.GetRound() {
		if p.PlayerB() != st.BYE_OPPONENT_ID {
			if err := tourn.AddResult(p.PlayerA(), 2, 0, 0); err != nil {
				t.Fatalf("AddResult: %v", err)
			}
		}
	}
	if err := tourn.NextRound(); err != nil {
		t.Fatalf("NextRound: %v", err)
	}

	rows := repairingsFrom(t, &tourn, 1)
	var byeIdx, matchIdx int
	for i, r := range rows {
		if r.PlayerBID == st.BYE_OPPONENT_ID {
			byeIdx = i
		} else {
			matchIdx = i
		}
	}
	hadBye := rows[byeIdx].PlayerAID
	takesBye := rows[matchIdx].PlayerBID

	// Give the bye to the other match's player B, and put the old bye-holder in
	// their place. Participants and bye count are unchanged.
	rows[byeIdx].PlayerAID = takesBye
	rows[matchIdx].PlayerBID = hadBye

	if err := RepairSwissRound(&tourn, Correction{TournamentID: 1, Round: 1}, rows); err != nil {
		t.Fatalf("RepairSwissRound: %v", err)
	}

	newHolder, _ := tourn.GetPlayerById(takesBye)
	oldHolder, _ := tourn.GetPlayerById(hadBye)
	if newHolder.Wins != 1 {
		t.Errorf("the player who now has the bye should have a win, got %d", newHolder.Wins)
	}
	if oldHolder.Wins != 0 {
		t.Errorf("the player who lost the bye should no longer have a free win, got %d wins", oldHolder.Wins)
	}
}

// The engine owns the re-partition rules; openswiss must surface its refusals
// rather than silently applying something else.
func TestRepairSwissRound_SurfacesEngineRejections(t *testing.T) {
	cases := []struct {
		name string
		edit func(rows []Repairing) []Repairing
	}{
		{"player named twice", func(rows []Repairing) []Repairing {
			rows[1].PlayerAID = rows[0].PlayerAID
			return rows
		}},
		{"participant dropped", func(rows []Repairing) []Repairing {
			return rows[:1]
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tourn := playedSwiss(t)
			before := snapshotRound(t, &tourn, 1)

			err := RepairSwissRound(&tourn, Correction{TournamentID: 1, Round: 1},
				tc.edit(repairingsFrom(t, &tourn, 1)))
			if err == nil {
				t.Fatal("expected the engine to reject this proposal")
			}
			after := snapshotRound(t, &tourn, 1)
			for i := range before {
				if after[i] != before[i] {
					t.Errorf("round was modified despite the rejection: %+v -> %+v", before[i], after[i])
				}
			}
		})
	}
}

func TestRepairSwissRound_NoRowsIsNoOp(t *testing.T) {
	tourn := playedSwiss(t)
	before := tourn.GetPlayers()
	if err := RepairSwissRound(&tourn, Correction{TournamentID: 1, Round: 1}, nil); err != nil {
		t.Fatalf("RepairSwissRound with no rows: %v", err)
	}
	for id, after := range tourn.GetPlayers() {
		if before[id].Points != after.Points {
			t.Errorf("player %d points changed with no rows supplied", id)
		}
	}
}

// Re-partitioning a semifinal must not rebuild the final: those two people
// played it, whoever the engine now says won the round before.
func TestRepairPlayoffRound_LeavesBracketIntact(t *testing.T) {
	tourn := playedPlayoff(t)

	pl := tourn.GetPlayoff()
	roundCount := len(pl.Rounds)
	currentRound := pl.CurrentRound
	finalBefore := append([]st.Pairing(nil), pl.Rounds[roundCount-1]...)
	playersBefore := tourn.GetPlayers()

	semis, err := tourn.GetPlayoffRoundPairings(0)
	if err != nil {
		t.Fatalf("GetPlayoffRoundPairings: %v", err)
	}
	rows := []Repairing{
		{PlayerAID: semis[0].PlayerA, PlayerBID: semis[1].PlayerA, Wins: 2, Losses: 0, Draws: 0},
		{PlayerAID: semis[0].PlayerB, PlayerBID: semis[1].PlayerB, Wins: 2, Losses: 0, Draws: 0},
	}

	if err := RepairPlayoffRound(&tourn, Correction{TournamentID: 1, Round: 1}, rows); err != nil {
		t.Fatalf("RepairPlayoffRound: %v", err)
	}

	pl = tourn.GetPlayoff()
	if len(pl.Rounds) != roundCount {
		t.Errorf("bracket round count changed: %d -> %d", roundCount, len(pl.Rounds))
	}
	if pl.CurrentRound != currentRound {
		t.Errorf("CurrentRound changed: %d -> %d", currentRound, pl.CurrentRound)
	}
	if !pl.Finished {
		t.Error("playoff should still be finished")
	}
	finalAfter := pl.Rounds[len(pl.Rounds)-1]
	for i := range finalBefore {
		if finalAfter[i] != finalBefore[i] {
			t.Errorf("final pairing %d changed: %+v -> %+v", i, finalBefore[i], finalAfter[i])
		}
	}
	// Bracket results never reach cumulative stats.
	for id, after := range tourn.GetPlayers() {
		if playersBefore[id].Points != after.Points {
			t.Errorf("player %d points changed from a bracket re-partition", id)
		}
	}
}

func TestRepairPlayoffRound_RejectsDrawBeforeWriting(t *testing.T) {
	tourn := playedPlayoff(t)
	semisBefore := append([]st.Pairing(nil), tourn.GetPlayoff().Rounds[0]...)

	semis, _ := tourn.GetPlayoffRoundPairings(0)
	rows := []Repairing{
		{PlayerAID: semis[0].PlayerA, PlayerBID: semis[1].PlayerA, Wins: 2, Losses: 0, Draws: 0},
		{PlayerAID: semis[0].PlayerB, PlayerBID: semis[1].PlayerB, Wins: 1, Losses: 1, Draws: 0},
	}
	if err := RepairPlayoffRound(&tourn, Correction{TournamentID: 1, Round: 1}, rows); err == nil {
		t.Fatal("expected a drawn bracket match to be rejected")
	}
	for i, p := range tourn.GetPlayoff().Rounds[0] {
		if p != semisBefore[i] {
			t.Errorf("semifinal %d written despite the batch failing: %+v -> %+v", i, semisBefore[i], p)
		}
	}
}
