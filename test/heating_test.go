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
	ctrlState(ctx context.Context, plant uint8) energontrol.PlantState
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

// mayRestoreHeating reports whether the restore may be written, given what the
// most recent read of the heating returned, or nil if that read failed.
//
// The heating has to show this test's own setting. Whatever else it shows was
// set by somebody or something else, and writing the setting found before the
// test would undo that: it could hand a heating back to the automatic system
// right after an operator has suppressed it. A fault or an additional source of
// heat does not matter, the setting is still this test's.
//
// An earlier read does not help if the most recent one failed. The library reads
// the plant itself before it writes. If that read fails too, nothing is written
// anyway; if it succeeds, the library writes over a setting nobody here has seen.
//
// What remains is the time between the read this decision rests on and the
// library's own: a change in between is overwritten, and the suite cannot
// prevent that.
func mayRestoreHeating(latest *energontrol.RbhState) bool {
	return latest != nil && energontrol.RbhIsInstalled(latest.Status) &&
		latest.Status&heatingCommand == heatingCommand
}

// readHeating reads the heating of one plant. A status word without the
// "installed" bit is an error: every plant had a heating when the test began, so
// such a word says nothing about its setting.
func readHeating(ctx context.Context, ops heatingOps, plant uint8) (*energontrol.RbhState, error) {
	s := ops.heatingState(ctx, plant)
	if s.Err != nil {
		return nil, s.Err
	}
	if !energontrol.RbhIsInstalled(s.Status) {
		return nil, fmt.Errorf("%w (status word %d)", energontrol.ErrRbhUnavailable, s.Status)
	}
	return &s, nil
}

// cleanUpHeating restores the heating of one plant if the test switched it on,
// and then reads the plant once more, whatever happened before. It returns what
// to tell the operator: a note if the heating is as it was found and the plant is
// running, an error if either is not established. sawOn says whether the body
// of the test saw the heating switched on.
func cleanUpHeating(ctx context.Context, ops heatingOps, plant uint8, on command, sawOn bool,
	found heatingBaseline) (string, error) {

	note, err := restoreHeating(ctx, ops, plant, on, sawOn, found)

	switch now, unread := readHeating(ctx, ops, plant); {
	case err != nil && unread != nil:
		err = fmt.Errorf("%w; now its heating cannot be read: %w", err, unread)
	case err != nil:
		err = fmt.Errorf("%w; now it reports %s", err, describeHeating(now.Status))
	case unread != nil:
		err = fmt.Errorf("HEATING OF PLANT %d UNKNOWN: %s, but the final state could not be read: %w", plant, note, unread)
	default:
		if changed := found.restored(now.Status); changed != nil {
			err = fmt.Errorf("HEATING OF PLANT %d NOT AS IT WAS FOUND: %s, but %w", plant, note, changed)
		}
	}
	if stopped := stillRunning(plant, ops.ctrlState(ctx, plant)); stopped != nil {
		err = errors.Join(err, stopped)
	}
	if err != nil {
		return "", err
	}
	return note + "; reports the heating as it was found, and running", nil
}

// restoreHeating is the part of cleanUpHeating that may write.
func restoreHeating(ctx context.Context, ops heatingOps, plant uint8, on command, sawOn bool,
	found heatingBaseline) (string, error) {

	onFate, onErr := on.fate(plant)
	switch onFate {
	case fateNotSent, fateRefused, fateNotReserved:
		return "this test did not change the heating", nil
	case fateNotNeeded:
		return "", fmt.Errorf("HEATING OF PLANT %d SWITCHED ON BY SOMEBODY OR SOMETHING ELSE:"+
			" it was off before this test and on when it was to be switched on, so nothing was sent", plant)
	case fateUnconfirmed:
		return "", fmt.Errorf("HEATING OF PLANT %d NOT RESTORED, IT MAY BE ON OR COME ON:"+
			" switching it on was not confirmed, so nothing more was sent: %w", plant, onErr)
	case fateConfirmed:
	}

	var (
		// latest is what the most recent read returned, nil if it failed.
		latest *energontrol.RbhState
		// changed is set once two reads in a row show the same setting, and not
		// this test's own, although that had been seen before.
		changed bool
		// written is set once the restore is confirmed. From then on the plant is
		// expected to show another setting.
		written bool
	)
	// watch reads the heating until check accepts it, somebody or something else
	// is found to have changed it, or the bound has passed. It describes the last
	// read if check did not accept that.
	watch := func(bound time.Duration, check func(uint64) error) error {
		var problem error
		reads, elapsed, _ := poll(ctx, ops, bound, func() bool {
			previous := latest
			if latest, problem = readHeating(ctx, ops, plant); problem != nil {
				return false
			}
			own := mayRestoreHeating(latest)
			changed = !written && sawOn && !own && previous != nil && previous.Status == latest.Status
			sawOn = sawOn || own
			problem = check(latest.Status)
			return problem == nil || changed
		})
		if problem == nil {
			return nil
		}
		return fmt.Errorf("%w; that is the last of %d read(s) over %s", problem, reads, elapsed.Round(time.Second))
	}
	notRestored := func(why string, cause error) (string, error) {
		return "", fmt.Errorf("HEATING OF PLANT %d NOT RESTORED, IT MAY BE ON OR COME ON: it was set to %s before"+
			" this test; %s: %w", plant, found.restore, why, cause)
	}
	// notOwn explains why the restore was not written.
	notOwn := func(problem error) (string, error) {
		switch {
		case changed:
			return "", fmt.Errorf("HEATING OF PLANT %d NOT RESTORED, IT SHOWS A SETTING THIS TEST DID NOT MAKE:"+
				" it was seen switched on, then two reads in a row reported another setting, so somebody or something"+
				" else changed it and nothing was sent to undo that; it was set to %s before this test: %w",
				plant, found.restore, problem)
		case sawOn:
			return notRestored("the last read does not show the setting this test made, so nothing was sent", problem)
		default:
			return notRestored("switching it on was confirmed, but neither the test nor the cleanup saw the heating"+
				" switched on, so nothing was sent", problem)
		}
	}

	// Until the plant shows the command, the library would find the old setting
	// "already in state" and write nothing, and the heating would come on later.
	shown := watch(settleTime, found.switchedOn)
	if !mayRestoreHeating(latest) {
		return notOwn(shown)
	}

	begin := ops.now()
	for attempt := 1; ; attempt++ {
		c := ops.setHeating(ctx, plant, found.restore)
		f, err := c.fate(plant)
		if f == fateConfirmed {
			break
		}
		if shown != nil {
			err = fmt.Errorf("%w; before the restore: %w", err, shown)
		}
		tried := fmt.Sprintf(" (attempt %d, %s after the first)", attempt, ops.now().Sub(begin).Round(time.Second))
		switch {
		case f == fateNotNeeded:
			return notRestored("nothing was written, because the plant reports that setting although it was changed"+
				tried, err)
		case f != fateNotReserved:
			return notRestored("the restore failed and must not be repeated"+tried, err)
		case ops.now().Sub(begin) >= restoreTime:
			return notRestored("the session did not become free in time"+tried, err)
		case ops.sleep(ctx, restoreEvery) != nil:
			return notRestored("the time for the cleanup ran out"+tried, err)
		}
		// Whoever held the session may have changed the heating.
		problem := watch(restoreTime-ops.now().Sub(begin), func(status uint64) error {
			if status&heatingCommand != heatingCommand {
				return fmt.Errorf("the heating does not report the setting this test made (%s)", describeHeating(status))
			}
			return nil
		})
		if !mayRestoreHeating(latest) {
			return notOwn(problem)
		}
	}
	written = true
	if err := watch(settleTime, found.restored); err != nil {
		return "", fmt.Errorf("HEATING OF PLANT %d RESTORED TO %s, BUT NOT REPORTED AS IT WAS FOUND: %w",
			plant, found.restore, err)
	}
	if shown != nil {
		return "", fmt.Errorf("HEATING OF PLANT %d RESTORED TO %s, BUT BEFORE THAT IT WAS NOT AS THIS TEST LEFT IT: %w",
			plant, found.restore, shown)
	}
	return fmt.Sprintf("heating switched on and set back to %s by this test", found.restore), nil
}
