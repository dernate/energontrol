package live

import (
	"testing"
	"time"
)

func TestFailureLatch(t *testing.T) {
	var l failureLatch
	l.record("TestA", false)
	if err := l.check(); err != nil {
		t.Errorf("a test that passed blocks the next: %v", err)
	}
	l.record("TestB", true)
	l.record("TestC", true)
	l.record("TestD", false)
	wantError(t, l.check(), "TestB failed earlier")
}

func TestCheckTime(t *testing.T) {
	now := time.Now()
	const need = 20 * time.Minute
	if err := checkTime(time.Time{}, false, now, need, 2); err != nil {
		t.Errorf("no deadline refused: %v", err)
	}
	if err := checkTime(now.Add(need), true, now, need, 2); err != nil {
		t.Errorf("exactly enough time refused: %v", err)
	}
	wantError(t, checkTime(now.Add(need-time.Second), true, now, need, 2), "19m59s", "20m0s", "2 plant(s)", "-timeout ")
	wantError(t, checkTime(now.Add(-time.Second), true, now, need, 2), "-timeout ")
}

// The documented default of go test is too short to clean up even one plant,
// and the suggested value is long enough for each test after all the others.
func TestBudgets(t *testing.T) {
	for n := 1; n <= 255; n++ {
		stop, heating, reset := stopBudget(n), heatingBudget(n), resetBudget(n)
		if stop <= 10*time.Minute || heating <= 10*time.Minute {
			t.Errorf("%d plant(s): %s and %s fit into the default timeout", n, stop, heating)
		}
		if got := runTimeout(n); got < stop+heating+reset || got%time.Minute != 0 {
			t.Errorf("%d plant(s): suggested timeout %s for %s, %s and %s", n, got, stop, heating, reset)
		}
		if n > 1 && (stop-stopBudget(n-1) < 2*settleTime+commandTime ||
			heating-heatingBudget(n-1) < 2*settleTime+restoreTime+commandTime) {
			t.Errorf("%d plants: the cleanup of the last one is not budgeted for", n)
		}
	}
	// The value in the header of live_test.go, for the two plants shown there.
	if got := runTimeout(2); got > 60*time.Minute {
		t.Errorf("two plants need %s, more than the documented 60m", got)
	}
}
