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
	wantError(t, checkTime(now.Add(need-time.Second), true, now, need, 2), "19m59s", "20m0s", "2 plant(s)",
		"one plant and one test per run", "-timeout 21m", "-timeout 52m for the whole suite")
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
		if n > 1 && reset-resetBudget(n-1) < resetSettle()+requestTime {
			t.Errorf("%d plants: the wait and the read after the reset of the last one are not budgeted for", n)
		}
	}
	// The header of live_test.go documents 60m for one plant and one test.
	for name, budget := range map[string]time.Duration{
		"stop": stopBudget(1), "heating": heatingBudget(1), "reset": resetBudget(1)} {
		if got := testTimeout(budget); got > 60*time.Minute || got < budget+3*requestTime {
			t.Errorf("%s: one plant needs -timeout %s for %s", name, got, budget)
		}
	}
}

// Every read of a commanding test may decide about a command, so none of them
// may be answered with a value from before the last few seconds.
func TestStateAge(t *testing.T) {
	if got := stateAge(true); got > 10*time.Second || got <= 0 {
		t.Errorf("a commanding test accepts states %s old", got)
	}
	if stateAge(true) >= settleTime {
		t.Error("a cleanup gives up before a value read can be newer than the command")
	}
}
