package live

// The decisions the live tests take before and after they command a turbine.
//
// They are pure functions over values, in a file without the build tag, so that
// every refusal is covered by an ordinary unit test: the live tests themselves
// can only be run against a real park, which is no place to find out that a
// check does not refuse. The file is a _test file so that the directory adds no
// importable package to the module.

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/dernate/energontrol/v2"
)

// parseUserID validates USERID for a test that sends commands. A missing or
// zero id is refused: a wrong user id makes the server lock the plant for
// minutes, so it must not be sent to find out.
func parseUserID(v string) (uint64, error) {
	if v == "" {
		return 0, errors.New("USERID is not set: it must name the user the commands are sent as")
	}
	id, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("USERID: %w", err)
	}
	if id == 0 {
		return 0, errors.New("USERID is 0, which is not a user id")
	}
	return id, nil
}

// parseParkNo validates PARKNO for a test that sends commands. Zero is refused:
// it is what a number nobody filled in looks like, on either side of the
// comparison, so it must not be able to clear a command.
func parseParkNo(v string) (uint64, error) {
	if v == "" {
		return 0, errors.New("PARKNO is not set: it must name the park these tests may command")
	}
	no, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("PARKNO: %w", err)
	}
	if no == 0 {
		return 0, errors.New("PARKNO is 0, which is not a park number")
	}
	return no, nil
}

// checkCtrlStates returns an error naming every plant that does not provably
// report want. A plant that is missing or could not be read does not, and an
// empty plant list proves nothing.
//
// With CtrlStart it is the baseline every commanding test requires: a plant
// that is stopped was stopped by somebody, for a reason the test does not know
// and could not put back.
func checkCtrlStates(plants []uint8, states energontrol.PlantStates, want energontrol.CtrlValue) error {
	if len(plants) == 0 {
		return energontrol.ErrNoPlants
	}
	var errs []error
	for _, p := range plants {
		s, ok := states.Get(p)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("plant %d: no state was reported", p))
		case s.Err != nil:
			errs = append(errs, fmt.Errorf("plant %d: state unknown: %w", p, s.Err))
		case s.Ctrl != want:
			errs = append(errs, fmt.Errorf("plant %d: state is %s, not %s", p, s.Ctrl, want))
		}
	}
	return errors.Join(errs...)
}

// uncertain reports whether a command that failed may have taken effect, or may
// still hold the plant's control session.
func uncertain(err error) bool {
	return errors.Is(err, energontrol.ErrOutcomeUncertain) || errors.Is(err, energontrol.ErrSessionLeftOpen)
}

// describeResult renders a result for the person who has to act on it.
func describeResult(r energontrol.PlantResult) error {
	if r.Err == nil {
		return fmt.Errorf("plant %d: %s", r.PlantNo, r.Outcome)
	}
	if uncertain(r.Err) {
		return fmt.Errorf("plant %d: %s: %w; state of plant %d is uncertain — check it before doing anything else",
			r.PlantNo, r.Outcome, r.Err, r.PlantNo)
	}
	return fmt.Errorf("plant %d: %s: %w", r.PlantNo, r.Outcome, r.Err)
}

// resultFor returns the result of one plant, and whether there is one.
func resultFor(results energontrol.Results, plant uint8) (energontrol.PlantResult, bool) {
	i := slices.IndexFunc(results, func(r energontrol.PlantResult) bool { return r.PlantNo == plant })
	if i < 0 {
		return energontrol.PlantResult{}, false
	}
	return results[i], true
}

// checkResults returns an error naming every plant that is not in the requested
// state with one of the allowed outcomes. The library reports a refused command
// in the plant's result and not as an error of the call, so a test that only
// looks at the error passes without having commanded anything.
func checkResults(plants []uint8, results energontrol.Results, allowed ...energontrol.Outcome) error {
	if len(plants) == 0 {
		return energontrol.ErrNoPlants
	}
	var errs []error
	for _, p := range plants {
		r, ok := resultFor(results, p)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("plant %d: no result was reported", p))
		case !r.InRequestedState() || !slices.Contains(allowed, r.Outcome):
			errs = append(errs, describeResult(r))
		}
	}
	return errors.Join(errs...)
}

// decideRestart decides what the cleanup of the stop test does with one plant
// that was running before it: whether to start it, and what to tell the
// operator. stop and start are the results of the test's own commands, nil if a
// command was never reached; now is the state read just before deciding.
//
// A plant is started only if this test provably stopped it and it still reports
// exactly that stop. Anything else was, or may have been, done by somebody else
// in the meantime, and a plant left stopped is the safe way to be wrong.
func decideRestart(plant uint8, stop, start energontrol.Results, now energontrol.PlantState) (bool, error) {
	if now.Err != nil {
		return false, fmt.Errorf("PLANT %d MAY BE LEFT STOPPED: its state could not be read, it was not started: %w",
			plant, now.Err)
	}
	stopRes, stopSent := resultFor(stop, plant)
	startRes, startSent := resultFor(start, plant)
	stopSent = stopSent && (stopRes.Outcome == energontrol.OutcomeCommanded || stopRes.Outcome == energontrol.OutcomeFailed)
	stoppedByTest := stopSent && stopRes.InRequestedState()
	startedByTest := startSent && startRes.InRequestedState()

	left := func(format string, args ...any) error {
		reason := fmt.Errorf(format, args...)
		if startSent && !startedByTest {
			reason = fmt.Errorf("%w; its start: %w", reason, describeResult(startRes))
		}
		switch {
		case now.Ctrl.Stopped():
			return fmt.Errorf("PLANT %d LEFT STOPPED, it reports %s: %w", plant, now.Ctrl, reason)
		case now.Ctrl == energontrol.CtrlStart:
			return fmt.Errorf("PLANT %d MAY STILL STOP, it reports %s: %w", plant, now.Ctrl, reason)
		default:
			return fmt.Errorf("PLANT %d MAY BE LEFT STOPPED, it reports %s: %w", plant, now.Ctrl, reason)
		}
	}
	switch {
	case stopSent && !stoppedByTest:
		return false, left("the stop was not confirmed: %w", describeResult(stopRes))
	case now.Ctrl == energontrol.CtrlStart && (!stopSent || startedByTest):
		return false, nil
	case !stopSent:
		return false, left("this test did not stop it and does not start it")
	case now.Ctrl == energontrol.CtrlStart:
		return false, left("the stop was confirmed, but the plant never reported it or was started by somebody else")
	case now.Ctrl != energontrol.CtrlStop90:
		return false, left("this is not the stop this test commanded, so it was not started")
	case startedByTest:
		return false, left("the start was confirmed, but the plant does not report it")
	case startSent && mustNotRepeat(startRes.Err):
		return false, left("the start must not simply be repeated")
	}
	return true, nil
}

// mustNotRepeat reports whether sending the same command again could be a
// second command to a plant that took the first one, or could get the user
// locked out.
func mustNotRepeat(err error) bool {
	return uncertain(err) ||
		errors.Is(err, energontrol.ErrIncorrectUserID) ||
		errors.Is(err, energontrol.ErrInsufficientRights) ||
		errors.Is(err, energontrol.ErrAccessDenied)
}

// heatingStatusKnown is every status bit that is compatible with a heating that
// is off and can be switched on: what the plant allows, and whether automatic
// operation is suppressed.
const heatingStatusKnown = energontrol.RbhInstalled |
	energontrol.RbhAutoDeicingAllowed |
	energontrol.RbhDeicingAllowedInOperation |
	energontrol.RbhPreventiveHeaterAllowed |
	energontrol.RbhAutoOffWEA

// heatingRestoreValue returns the command that puts a heating back into the
// state status describes.
//
// Only a heating that is off maps to a command with certainty: automatic
// operation is either suppressed or not. A heating that is running was switched
// on by something the status word does not always identify and a command cannot
// always reproduce, and switching it on again would test nothing. A fault, a
// missing supply or a bit without a documented meaning is refused as well.
func heatingRestoreValue(status uint64) (energontrol.RbhValue, error) {
	if !energontrol.RbhIsInstalled(status) {
		return 0, fmt.Errorf("%w (status word %d)", energontrol.ErrRbhUnavailable, status)
	}
	if status&^heatingStatusKnown != 0 {
		return 0, fmt.Errorf("the heating is running, faulted or in a state that cannot be restored with certainty"+
			" (status word %d: %s)", status, energontrol.RbhStatusString(status))
	}
	if status&energontrol.RbhAutoOffWEA != 0 {
		return energontrol.RbhSetAutoOff, nil
	}
	return energontrol.RbhSetStandard, nil
}

// checkHeatingBaseline returns the command that restores each plant's heating,
// or an error naming every plant for which there is none.
func checkHeatingBaseline(plants []uint8, states energontrol.RbhStates) (map[uint8]energontrol.RbhValue, error) {
	if len(plants) == 0 {
		return nil, energontrol.ErrNoPlants
	}
	restore := make(map[uint8]energontrol.RbhValue, len(plants))
	var errs []error
	for _, p := range plants {
		s, ok := states.Get(p)
		if !ok {
			errs = append(errs, fmt.Errorf("plant %d: no heating state was reported", p))
			continue
		}
		if s.Err != nil {
			errs = append(errs, fmt.Errorf("plant %d: heating state unknown: %w", p, s.Err))
			continue
		}
		v, err := heatingRestoreValue(s.Status)
		if err != nil {
			errs = append(errs, fmt.Errorf("plant %d: %w", p, err))
			continue
		}
		restore[p] = v
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return restore, nil
}

// checkHeating returns an error naming every plant whose status word does not
// show the command want: whether automatic operation is suppressed, and whether
// SCADA has the heating switched on. It says nothing about the automatic system,
// which may start heating the moment it is handed back control.
func checkHeating(plants []uint8, states energontrol.RbhStates, want energontrol.RbhValue) error {
	if len(plants) == 0 {
		return energontrol.ErrNoPlants
	}
	const commandBits = energontrol.RbhAutoOffWEA | energontrol.RbhManualOnSCADA
	var wantBits uint64
	switch want {
	case energontrol.RbhSetStandard:
	case energontrol.RbhSetAutoOff:
		wantBits = energontrol.RbhAutoOffWEA
	case energontrol.RbhSetManualOn:
		wantBits = commandBits
	default:
		return fmt.Errorf("%s has no status bits to check", want)
	}
	var errs []error
	for _, p := range plants {
		s, ok := states.Get(p)
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("plant %d: no heating state was reported", p))
		case s.Err != nil:
			errs = append(errs, fmt.Errorf("plant %d: heating state unknown: %w", p, s.Err))
		case !energontrol.RbhIsInstalled(s.Status) || s.Status&commandBits != wantBits:
			errs = append(errs, fmt.Errorf("plant %d: heating does not report %s (%s)",
				p, want, energontrol.RbhStatusString(s.Status)))
		}
	}
	return errors.Join(errs...)
}

// decideHeatingRestore decides what the cleanup of the heating test does with
// one plant, given the result of switching the heating on: restore it only if
// this test provably switched it on, and report a command that may have taken
// effect without confirming it.
func decideHeatingRestore(plant uint8, on energontrol.Results) (bool, error) {
	r, ok := resultFor(on, plant)
	switch {
	case !ok || r.Outcome == energontrol.OutcomeAlreadyInState || r.Outcome == energontrol.OutcomeNotPermitted:
		return false, nil // nothing was sent
	case !r.InRequestedState():
		return false, fmt.Errorf("HEATING OF PLANT %d NOT RESTORED: switching it on was not confirmed: %w",
			plant, describeResult(r))
	}
	return true, nil
}
