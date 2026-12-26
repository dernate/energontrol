package live

// What the live tests do after they commanded a turbine: observe it, put it
// back where that is safe, and say what is left. The sequence runs against
// turbineOps, so that a unit test can drive every path of it with a fake.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dernate/energontrol/v2"
)

// turbineOps is everything a cleanup may do to one plant. The commands are the
// ones it can send, so a fake that records the calls records every write.
type turbineOps interface {
	ctrlState(ctx context.Context, plant uint8) energontrol.PlantState
	start(ctx context.Context, plant uint8) command
	sleep(ctx context.Context, d time.Duration) error
	now() time.Time
}

const (
	// pollEvery is the pause between two reads of a poll.
	pollEvery = 2 * time.Second
	// settleTime is how long a cleanup waits for the SCADA to show a confirmed
	// command. It is well above the age of a state a commanding test accepts:
	// until that has passed, a value read may be older than the command.
	settleTime = 90 * time.Second
)

// command is one command a test sent, or did not get to. The zero value is a
// command that was never sent.
type command struct {
	// attempted is set before the library is called.
	attempted bool
	results   energontrol.Results
	err       error
}

// fate is what is known about a command for one plant.
type fate int

const (
	// fateUnconfirmed: it may or may not have taken effect. It is the zero
	// value, so that whatever is not classified ends up here.
	fateUnconfirmed fate = iota
	// fateNotSent: the test never got to this command.
	fateNotSent
	// fateNotNeeded: the library found the plant already in the requested state
	// and wrote nothing.
	fateNotNeeded
	// fateRefused: the library refused to command the plant and wrote nothing.
	fateRefused
	// fateNotReserved: the plant's session was not free, so the library never
	// tried to reserve it and wrote nothing. Another client may be using it.
	fateNotReserved
	// fateConfirmed: the value was written and the session confirmed it.
	fateConfirmed
)

// fate classifies the command for one plant and describes anything that is not
// a confirmation.
func (c command) fate(plant uint8) (fate, error) {
	if !c.attempted {
		return fateNotSent, errors.New("it was never sent")
	}
	if c.err != nil {
		return fateUnconfirmed, c.err
	}
	r, ok := resultFor(c.results, plant)
	switch {
	case !ok:
		return fateUnconfirmed, errors.New("no result was reported")
	case r.InRequestedState() && r.Outcome == energontrol.OutcomeCommanded:
		return fateConfirmed, nil
	case r.InRequestedState():
		return fateNotNeeded, describeResult(r)
	case r.Outcome == energontrol.OutcomeNotPermitted:
		return fateRefused, describeResult(r)
	case notReserved(c, plant):
		return fateNotReserved, fmt.Errorf(
			"not sent: the plant's session was not free: %w", describeResult(r))
	default:
		return fateUnconfirmed, describeResult(r)
	}
}

// notReserved reports whether a command provably failed before the library tried
// to reserve the plant's session, because the session was not free. The wait for
// a free session is the step before the reservation and the only one that wants
// that state, so nothing at all was written and the command may be tried again.
func notReserved(c command, plant uint8) bool {
	if c.err != nil {
		return false
	}
	r, ok := resultFor(c.results, plant)
	if !ok || r.Outcome != energontrol.OutcomeFailed || uncertain(r.Err) {
		return false
	}
	state, ok := errors.AsType[*energontrol.SessionStateError](r.Err)
	return ok && state.Want == energontrol.SessionFree
}

// poll repeats a read-only check until it succeeds, the bound has passed or ctx
// is done. It reports how often and for how long it looked.
func poll(ctx context.Context, ops interface {
	sleep(ctx context.Context, d time.Duration) error
	now() time.Time
}, bound time.Duration, check func() bool) (reads int, elapsed time.Duration, ok bool) {
	begin := ops.now()
	for {
		reads++
		ok = check()
		elapsed = ops.now().Sub(begin)
		if ok || elapsed >= bound || ops.sleep(ctx, pollEvery) != nil {
			return reads, elapsed, ok
		}
	}
}

// observation is what a plant reported while a cleanup watched it.
type observation struct {
	last    energontrol.PlantState
	trace   []string // the states in order, without repetitions
	reads   int
	elapsed time.Duration
}

func (o observation) String() string {
	return fmt.Sprintf("observed %s in %d read(s) over %s",
		strings.Join(o.trace, " -> "), o.reads, o.elapsed.Round(time.Second))
}

// watch reads the control state of a plant until it is readable and satisfies
// until, or settleTime has passed.
func watch(ctx context.Context, ops turbineOps, plant uint8, until func(energontrol.CtrlValue) bool) observation {
	var o observation
	o.reads, o.elapsed, _ = poll(ctx, ops, settleTime, func() bool {
		o.last = ops.ctrlState(ctx, plant)
		seen := o.last.Ctrl.String()
		if o.last.Err != nil {
			seen = "an unreadable state"
		}
		if n := len(o.trace); n == 0 || o.trace[n-1] != seen {
			o.trace = append(o.trace, seen)
		}
		return o.last.Err == nil && until(o.last.Ctrl)
	})
	return o
}

func isRunning(v energontrol.CtrlValue) bool { return v == energontrol.CtrlStart }

// stillRunning returns an error unless a plant that was running before a test,
// and that the test did not stop, is running after it.
func stillRunning(plant uint8, now energontrol.PlantState) error {
	switch {
	case now.Err != nil:
		return fmt.Errorf("PLANT %d STATE UNKNOWN: it was running before this test, and cannot be read now: %w",
			plant, now.Err)
	case now.Ctrl != energontrol.CtrlStart:
		return fmt.Errorf("PLANT %d IS NOT RUNNING ANY MORE: it was running before this test, and reports %s now;"+
			" this test sent neither a stop nor a start", plant, now.Ctrl)
	}
	return nil
}

// mayStart reports whether the cleanup of the stop test may start a plant.
//
// This is the only case: the test's own stop is confirmed, the plant reports
// exactly that stop, and the test has sent no start for it. Once a start was
// tried it is not repeated, whatever became of it. A failed start does not prove
// that nothing was written, and most of the ways it can fail mean that somebody
// else is acting on the plant — who may have stopped it since, in a way that
// reads exactly like the test's own stop.
func mayStart(stop, start fate, now energontrol.PlantState) bool {
	return stop == fateConfirmed && start == fateNotSent &&
		now.Err == nil && now.Ctrl == energontrol.CtrlStop90
}

// cleanUpStop accounts for one plant that was running before the stop test. It
// starts the plant if mayStart allows it, once, and returns what to tell the
// operator: a note if the plant is running as it was found, an error if not.
func cleanUpStop(ctx context.Context, ops turbineOps, plant uint8, stop, start command) (string, error) {
	stopFate, stopErr := stop.fate(plant)
	startFate, startErr := start.fate(plant)

	var seen observation
	switch {
	case stopFate == fateConfirmed && startFate == fateNotSent:
		// The plant may still report running although it is about to stop.
		// Deciding now would abandon it.
		seen = watch(ctx, ops, plant, energontrol.CtrlValue.Stopped)
		if mayStart(stopFate, startFate, seen.last) {
			startFate, startErr = ops.start(ctx, plant).fate(plant)
			seen = watch(ctx, ops, plant, isRunning)
		}
	case startFate == fateNotSent:
		seen = watch(ctx, ops, plant, func(energontrol.CtrlValue) bool { return true })
	default:
		seen = watch(ctx, ops, plant, isRunning)
	}
	return judgeStop(plant, stopFate, stopErr, startFate, startErr, seen)
}

// judgeStop puts into words what the stop test leaves behind on one plant.
//
// The words in capitals are what somebody standing in front of the turbine goes
// by. "Left stopped" is therefore only said if this test has no start pending
// that could still take effect.
func judgeStop(plant uint8, stop fate, stopErr error, start fate, startErr error, seen observation) (string, error) {
	report := func(what, format string, args ...any) error {
		return fmt.Errorf("PLANT %d %s: %w (%s)", plant, what, fmt.Errorf(format, args...), seen)
	}
	startPending := start == fateConfirmed || start == fateUnconfirmed

	switch now := seen.last; {
	case now.Err != nil:
		return "", report("STATE UNKNOWN, IT MAY STOP OR START", "its state could not be read: %w", now.Err)

	case now.Ctrl == energontrol.CtrlStart:
		switch {
		case stop == fateUnconfirmed:
			return "", report("REPORTS RUNNING BUT MAY STILL STOP", "the stop was not confirmed: %w", stopErr)
		case stop != fateConfirmed:
			return "running as found, this test did not stop it", nil
		case start == fateNotSent:
			return "", report("REPORTS RUNNING BUT MAY STILL STOP",
				"the stop was confirmed, but the plant did not report a stop while it was watched, so no start was sent")
		case start == fateConfirmed:
			return "stopped and started again by this test, reports running", nil
		case start == fateNotNeeded:
			return "stopped by this test, reports running; the start found it already running and wrote nothing," +
				" so somebody else started it", nil
		default:
			return "", report("REPORTS RUNNING, BUT NOT BY A CONFIRMED START", "the start: %w", startErr)
		}

	case !now.Ctrl.Stopped():
		return "", report("STATE UNKNOWN, IT MAY STOP OR START", "%s says nothing about whether it runs", now.Ctrl)

	case startPending && start == fateConfirmed:
		return "", report("REPORTS STOPPED BUT MAY STILL START",
			"a start was confirmed, but the plant reports %s", now.Ctrl)
	case startPending:
		return "", report("REPORTS STOPPED BUT MAY STILL START",
			"it reports %s; the start was not confirmed and is not repeated: %w", now.Ctrl, startErr)

	case stop == fateUnconfirmed:
		return "", report("LEFT STOPPED",
			"it reports %s; the stop was not confirmed, so it may be somebody else's and no start was sent: %w",
			now.Ctrl, stopErr)
	case stop != fateConfirmed:
		return "", report("LEFT STOPPED",
			"it reports %s; this test did not stop it and sent no start: the stop: %w", now.Ctrl, stopErr)
	case start == fateNotSent:
		return "", report("LEFT STOPPED",
			"it reports %s, which is not the stop this test commanded, so no start was sent", now.Ctrl)
	case start == fateNotReserved:
		return "", report("LEFT STOPPED",
			"it reports %s; the start was %w. Another client may be using the session, or the server keeps it"+
				" closed for a while after a stop", now.Ctrl, startErr)
	default:
		return "", report("LEFT STOPPED", "it reports %s; the start wrote nothing: %w", now.Ctrl, startErr)
	}
}

// summaryPrefix starts the one line per plant that says how a commanding test
// left it. It is documented in the header of live_test.go.
const summaryPrefix = "LIVE-SUMMARY"

// summaryLine renders the outcome for one plant on a single line.
func summaryLine(test string, plant uint8, note string, err error) string {
	if err != nil {
		note = "CHECK THIS PLANT: " + strings.Join(strings.Fields(err.Error()), " ")
	} else {
		note = "ok: " + note
	}
	return fmt.Sprintf("%s %s plant %d: %s", summaryPrefix, test, plant, note)
}
