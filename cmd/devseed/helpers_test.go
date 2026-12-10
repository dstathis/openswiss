package main

import "testing"

func TestLower(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Dylan", "dylan"},
		{"ALICE", "alice"},
		{"already", "already"},
		{"", ""},
		// Only A-Z shift; digits, punctuation and spaces pass through, which
		// matters because the result is used to build email addresses.
		{"Walk In 2", "walk in 2"},
		{"O'Brien-Smith", "o'brien-smith"},
	} {
		if got := lower(tc.in); got != tc.want {
			t.Errorf("lower(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A tournament's round length is optional, and "no limit" has to reach the
// database as NULL rather than as zero.
func TestRoundMinutesOrNil(t *testing.T) {
	for _, in := range []int{0, -1, -50} {
		if got := roundMinutesOrNil(in); got != nil {
			t.Errorf("roundMinutesOrNil(%d) = %v, want nil", in, *got)
		}
	}
	for _, in := range []int{1, 50} {
		got := roundMinutesOrNil(in)
		if got == nil {
			t.Fatalf("roundMinutesOrNil(%d) = nil, want a pointer", in)
		}
		if *got != in {
			t.Errorf("roundMinutesOrNil(%d) points at %d", in, *got)
		}
	}
}

// Every generated score has to be a legal best-of-three, or the engine rejects
// it and the demo seed dies half way through.
func TestRandomGameScore_AlwaysALegalBestOfThree(t *testing.T) {
	sawDraw := false
	sawDecisive := false

	for i := 0; i < 500; i++ {
		wins, losses, draws := randomGameScore()

		if wins < 0 || losses < 0 || draws < 0 {
			t.Fatalf("negative component: %d/%d/%d", wins, losses, draws)
		}
		if total := wins + losses + draws; total < 1 || total > 3 {
			t.Fatalf("%d games played in a best-of-three: %d/%d/%d", total, wins, losses, draws)
		}
		if wins > 2 || losses > 2 {
			t.Fatalf("more than two game wins in a best-of-three: %d/%d/%d", wins, losses, draws)
		}
		if draws > 0 {
			sawDraw = true
			if wins != losses {
				t.Fatalf("a drawn match must be level on games, got %d/%d/%d", wins, losses, draws)
			}
		} else {
			sawDecisive = true
			if wins == losses {
				t.Fatalf("a decisive match cannot be level on games: %d/%d/%d", wins, losses, draws)
			}
		}
	}

	// The spread is the point of the helper: a seed of all-identical results
	// would make the demo standings meaningless.
	if !sawDraw {
		t.Error("no drawn match in 500 draws; the distribution should include them")
	}
	if !sawDecisive {
		t.Error("no decisive match in 500 draws")
	}
}
