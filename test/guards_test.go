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
