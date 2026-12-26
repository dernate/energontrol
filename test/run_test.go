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
	// sessionInterval, sessionPoll and sessionLifetime are the timing of the
	// control session. The live client is built with them, so that commandLimit
	// follows from what the client does. They are the library's defaults.
	sessionInterval = 100 * time.Millisecond
	sessionPoll     = 5 * time.Second
	sessionLifetime = 60 * time.Second
	// sessionMinPolls is how often the library looks for a free session at
	// least, however slow the server is. It cannot be configured or read from
	// here: it has to be kept in step with minPollAttempts in client.go.
	sessionMinPolls = 4
	// commandLimit bounds one command. It is longer than the library can need:
	// the server status and the state of the plants, the wait for a free session,
	// the lifetime of the session and a request that is under way when it ends.
	// A shorter limit would cut a command off in the middle of its session and
	// leave its outcome uncertain.
	commandLimit = 2*requestTime +
		sessionPoll + sessionMinPolls*requestTime +
		sessionLifetime + requestTime +
		15*time.Second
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
	return 3*requestTime + commandTime + time.Duration(plants)*(resetSettle()+requestTime) + timeMargin
}

// runTimeout is the -timeout that is enough for the whole suite.
func runTimeout(plants int) time.Duration {
	total := readOnlyTime + stopBudget(plants) + heatingBudget(plants) + resetBudget(plants)
	return (total + time.Minute - 1).Truncate(time.Minute)
}

// testTimeout is the -timeout that is enough for a single test. A margin covers
// what happens before the deadline is checked, which is the check of the park.
func testTimeout(budget time.Duration) time.Duration {
	return (budget + 2*time.Minute - 1).Truncate(time.Minute)
}

// stateAge is how old a value may be before a live test refuses it as
// unreadable. Every read of a commanding test may decide about a command: a plant
// that read "stopped" a minute ago may have been stopped again since, by
// somebody working on it. The library's own reads within a command are held to
// the same limit. A test that only reads and prints is more lenient.
//
// The age is the difference between the server's clock and this one, so it is
// only right if the two agree. If the server's clock is behind, states look too
// old, and a commanding test finds its plants unreadable before it has sent
// anything. If it is ahead, states look newer than they are: with a server five
// minutes ahead, a state that is five minutes old passes. Nothing here notices
// that, so somebody has to compare the clocks before a commanding run.
func stateAge(commanding bool) time.Duration {
	if commanding {
		return 10 * time.Second
	}
	return 60 * time.Second
}

// checkTime returns an error if the test process could be killed before a test
// has cleaned up. hasDeadline is false for -timeout 0.
func checkTime(deadline time.Time, hasDeadline bool, now time.Time, need time.Duration, plants int) error {
	if !hasDeadline {
		return nil
	}
	if left := deadline.Sub(now); left < need {
		return fmt.Errorf("go test ends this process in %s, but the test and its cleanup can take %s for %d plant(s):"+
			" command one plant and one test per run; this selection needs -timeout %dm for this test alone, or"+
			" -timeout %dm for the whole suite", left.Round(time.Second), need, plants,
			int(testTimeout(need)/time.Minute), int(runTimeout(plants)/time.Minute))
	}
	return nil
}
