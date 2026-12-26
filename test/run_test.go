package live

// What has to hold for the whole run before a live test commands anything: no
// earlier commanding test failed, and there is time to clean up.

import (
	"fmt"
	"time"
)

// failureLatch remembers the first commanding test that failed.
//
// A failed test may leave a plant that still reports running but is about to
// stop, or one that is about to start. Both can pass the next test's baseline
// check, so nothing else is commanded in the same run.
type failureLatch struct{ test string }

// record remembers a failed test. The first one is kept.
func (l *failureLatch) record(test string, failed bool) {
	if failed && l.test == "" {
		l.test = test
	}
}

// check returns an error once a test has failed.
func (l *failureLatch) check() error {
	if l.test == "" {
		return nil
	}
	return fmt.Errorf("%s failed earlier in this run, so nothing more is commanded:"+
		" look at its output and check the plants first", l.test)
}

const (
	// requestTime is the longest a single request may take.
	requestTime = 10 * time.Second
	// commandLimit bounds one command. It is longer than the library can need:
	// two requests, four polls for a free session, the session's lifetime of a
	// minute and a request that is under way when it ends.
	commandLimit = 150 * time.Second
	// releaseTime is what the library may use on top to look at a session it
	// could not complete; that is not subject to the caller's context.
	releaseTime = 5 * time.Second
	commandTime = commandLimit + releaseTime
	// showTime is how long the body of a test waits for a command to show.
	showTime = 30 * time.Second
	// timeMargin is kept free for everything that is not counted.
	timeMargin = time.Minute
	// readOnlyTime is allowed for the tests that do not command anything.
	readOnlyTime = 5 * time.Minute
)

// pollTime is the longest a poll with the given bound takes: the last read may
// begin just after a pause that began just before the bound.
func pollTime(bound time.Duration) time.Duration { return bound + pollEvery + requestTime }

// The worst case of each commanding test from the check of the deadline to the
// end of its cleanup. The cleanups work on one plant after the other.

func stopBudget(plants int) time.Duration {
	body := requestTime + 2*(commandTime+pollTime(showTime))
	cleanup := pollTime(settleTime) + commandTime + pollTime(settleTime)
	return body + time.Duration(plants)*cleanup + timeMargin
}

func heatingBudget(plants int) time.Duration {
	body := 2*requestTime + commandTime + pollTime(showTime)
	restore := restoreTime + restoreEvery + requestTime + commandTime
	cleanup := pollTime(settleTime) + restore + pollTime(settleTime) + 2*requestTime
	return body + time.Duration(plants)*cleanup + timeMargin
}

func resetBudget(plants int) time.Duration {
	return 3*requestTime + commandTime + time.Duration(plants)*requestTime + timeMargin
}

// runTimeout is the -timeout that is enough for the whole suite.
func runTimeout(plants int) time.Duration {
	total := readOnlyTime + stopBudget(plants) + heatingBudget(plants) + resetBudget(plants)
	return (total + time.Minute - 1).Truncate(time.Minute)
}

// checkTime returns an error if the test process could be killed before a test
// has cleaned up. hasDeadline is false for -timeout 0.
func checkTime(deadline time.Time, hasDeadline bool, now time.Time, need time.Duration, plants int) error {
	if !hasDeadline {
		return nil
	}
	if left := deadline.Sub(now); left < need {
		return fmt.Errorf("go test ends this process in %s, but the test and its cleanup can take %s for %d plant(s):"+
			" run it with -timeout %dm", left.Round(time.Second), need, plants, int(runTimeout(plants)/time.Minute))
	}
	return nil
}
