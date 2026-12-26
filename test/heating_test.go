package live

// The heating test's decisions: which heating it may touch, what its status word
// has to look like at each step, and how the setting that was found is restored.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dernate/energontrol/v2"
)

// heatingOps is everything the heating cleanup may do to one plant.
type heatingOps interface {
	heatingState(ctx context.Context, plant uint8) energontrol.RbhState
	setHeating(ctx context.Context, plant uint8, value energontrol.RbhValue) command
	sleep(ctx context.Context, d time.Duration) error
	now() time.Time
}

const (
	// restoreTime is how long a restore is tried again while the plant's session
	// is not free. The previous command can keep it occupied for a while.
	restoreTime = 2 * time.Minute
	// restoreEvery is the pause between two such attempts.
	restoreEvery = 10 * time.Second
)

// heatingBaseline is the heating of one plant as the test found it.
type heatingBaseline struct {
	status  uint64
	restore energontrol.RbhValue // the command that puts it back
}

// heatingConfig is every status bit a heating may have set while it is off and
// can be switched on: what the plant allows, and whether automatic operation is
// suppressed.
const heatingConfig = energontrol.RbhInstalled |
	energontrol.RbhAutoDeicingAllowed |
	energontrol.RbhDeicingAllowedInOperation |
	energontrol.RbhPreventiveHeaterAllowed |
	energontrol.RbhAutoOffWEA

// heatingCommand is the pair of bits that shows a heating command from SCADA.
const heatingCommand = energontrol.RbhAutoOffWEA | energontrol.RbhManualOnSCADA

// heatingActive is what a heating switched on from SCADA may report on top of
// that once it runs.
const heatingActive = energontrol.RbhHeatingWhenStoppedSCADA | energontrol.RbhHeatingInOperationSCADA

// newHeatingBaseline returns the baseline for a status word, or an error if the
// test must not touch that heating.
//
// Only a heating that is off maps to a command with certainty: automatic
// operation is either suppressed or not. A heating that is running was switched
// on by something the status word does not always identify and a command cannot
// always reproduce, and switching it on again would test nothing. A fault, a
// missing supply or a bit without a documented meaning is refused as well, and
// so is a plant that does not allow heating in operation, because these tests
// only command plants that are running.
func newHeatingBaseline(status uint64) (heatingBaseline, error) {
	if !energontrol.RbhIsInstalled(status) {
		return heatingBaseline{}, fmt.Errorf("%w (status word %d)", energontrol.ErrRbhUnavailable, status)
	}
	if status&^heatingConfig != 0 {
		return heatingBaseline{}, fmt.Errorf(
			"the heating is running, faulted or in a state that cannot be restored with certainty (%s)",
			describeHeating(status))
	}
	if status&energontrol.RbhDeicingAllowedInOperation == 0 {
		return heatingBaseline{}, fmt.Errorf("the plant does not allow heating in operation (%s)",
			describeHeating(status))
	}
	if status&energontrol.RbhAutoOffWEA != 0 {
		return heatingBaseline{status: status, restore: energontrol.RbhSetAutoOff}, nil
	}
	return heatingBaseline{status: status, restore: energontrol.RbhSetStandard}, nil
}

func describeHeating(status uint64) string {
	return fmt.Sprintf("status word %d: %s", status, energontrol.RbhStatusString(status))
}

// switchedOn returns an error unless status is the baseline with the heating
// switched on from SCADA and nothing else changed: a fault, a missing supply or
// another source of heat is not what was commanded.
func (b heatingBaseline) switchedOn(status uint64) error {
	if status&^heatingActive != b.status|heatingCommand {
		return fmt.Errorf("the heating does not report being switched on, and nothing else (%s)", describeHeating(status))
	}
	return nil
}

// restored returns an error unless status is exactly what the test found. That
// includes a heating the automatic system has started in the meantime: it may be
// right, but it is not for this test to decide.
func (b heatingBaseline) restored(status uint64) error {
	if status != b.status {
		return fmt.Errorf("the heating is not as it was found: %s; found: %s",
			describeHeating(status), describeHeating(b.status))
	}
	return nil
}

// checkHeating applies check to the status word of every plant and returns an
// error naming each one that fails or could not be read.
func checkHeating(plants []uint8, states energontrol.RbhStates, check func(plant uint8, status uint64) error) error {
	if len(plants) == 0 {
		return energontrol.ErrNoPlants
	}
	var errs []error
	for _, p := range plants {
		s, ok := states.Get(p)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("plant %d: no heating state was reported", p))
		case s.Err != nil:
			errs = append(errs, fmt.Errorf("plant %d: heating state unknown: %w", p, s.Err))
		default:
			if err := check(p, s.Status); err != nil {
				errs = append(errs, fmt.Errorf("plant %d: %w", p, err))
			}
		}
	}
	return errors.Join(errs...)
}

// checkHeatingBaseline returns the baseline of every plant, or an error naming
// every plant whose heating the test must not touch.
func checkHeatingBaseline(plants []uint8, states energontrol.RbhStates) (map[uint8]heatingBaseline, error) {
	found := make(map[uint8]heatingBaseline, len(plants))
	err := checkHeating(plants, states, func(plant uint8, status uint64) error {
		b, err := newHeatingBaseline(status)
		found[plant] = b
		return err
	})
	if err != nil {
		return nil, err
	}
	return found, nil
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

// cleanUpHeating restores the heating of one plant if the test switched it on.
// It returns what to tell the operator: a note if the heating is as it was
// found, an error if that is not established.
//
// Unlike a start, the restore is sent even if the plant does not show the
// heating as switched on: the command was confirmed, and a heating left on, or
// with its automatic system suppressed, is what has to be avoided.
func cleanUpHeating(ctx context.Context, ops heatingOps, plant uint8, on command, found heatingBaseline) (string, error) {
	// watch waits until the status word passes check, and describes the last one.
	watch := func(check func(uint64) error) error {
		var last error
		reads, elapsed, ok := poll(ctx, ops, settleTime, func() bool {
			s := ops.heatingState(ctx, plant)
			if last = s.Err; last == nil {
				last = check(s.Status)
			}
			return last == nil
		})
		if ok {
			return nil
		}
		return fmt.Errorf("%w; that is the last of %d read(s) over %s", last, reads, elapsed.Round(time.Second))
	}

	onFate, onErr := on.fate(plant)
	switch onFate {
	case fateNotSent, fateNotNeeded, fateRefused:
		return "this test did not change the heating", nil
	case fateUnconfirmed:
		return "", fmt.Errorf("HEATING OF PLANT %d NOT RESTORED, IT MAY BE ON OR COME ON:"+
			" switching it on was not confirmed, so nothing more was sent: %w", plant, onErr)
	case fateConfirmed:
	}

	// Until the plant shows the command, the library would find the old setting
	// "already in state" and write nothing, and the heating would come on later.
	shown := watch(found.switchedOn)
	if shown != nil {
		shown = fmt.Errorf("plant %d: before the restore: %w", plant, shown)
	}

	begin := ops.now()
	for attempt := 1; ; attempt++ {
		c := ops.setHeating(ctx, plant, found.restore)
		f, err := c.fate(plant)
		if f == fateConfirmed {
			break
		}
		notRestored := func(why string) (string, error) {
			return "", errors.Join(shown, fmt.Errorf(
				"HEATING OF PLANT %d NOT RESTORED, IT MAY BE ON OR COME ON: it was set to %s before this test; %s"+
					" (attempt %d, %s after the first): %w",
				plant, found.restore, why, attempt, ops.now().Sub(begin).Round(time.Second), err))
		}
		switch {
		case f == fateNotNeeded:
			return notRestored("nothing was written, because the plant reports that setting although it was changed")
		case !notReserved(c, plant):
			return notRestored("the restore failed and must not be repeated")
		case ops.now().Sub(begin) >= restoreTime:
			return notRestored("the session did not become free in time")
		case ops.sleep(ctx, restoreEvery) != nil:
			return notRestored("the time for the cleanup ran out")
		}
		// Whoever held the session may have changed the heating.
		if s := ops.heatingState(ctx, plant); s.Err == nil && s.Status&heatingCommand != heatingCommand {
			return notRestored("it no longer reports what this test set (" + describeHeating(s.Status) +
				"), so somebody else may have changed it")
		}
	}
	if err := watch(found.restored); err != nil {
		return "", errors.Join(shown, fmt.Errorf(
			"HEATING OF PLANT %d RESTORED TO %s, BUT NOT REPORTED AS IT WAS FOUND: %w", plant, found.restore, err))
	}
	if shown != nil {
		return "", fmt.Errorf("HEATING OF PLANT %d RESTORED TO %s, BUT IT NEVER REPORTED BEING SWITCHED ON: %w",
			plant, found.restore, shown)
	}
	return fmt.Sprintf("heating switched on and set back to %s by this test, reports what was found", found.restore), nil
}
