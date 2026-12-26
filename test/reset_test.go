package live

import (
	"context"
	"errors"
	"fmt"

	"github.com/dernate/energontrol/v2"
)

// resetOps is everything the end of the reset test may do to one plant. It
// cannot write: there is nothing to put back after a reset.
type resetOps interface {
	ctrlState(ctx context.Context, plant uint8) energontrol.PlantState
}

// concludeReset reads one plant after the reset test and returns what to tell
// the operator: a note if it is known what happened and the plant is running, an
// error if not.
func concludeReset(ctx context.Context, ops resetOps, plant uint8, reset command) (string, error) {
	stopped := stillRunning(plant, ops.ctrlState(ctx, plant))

	note := "reset by this test"
	switch f, why := reset.fate(plant); f {
	case fateConfirmed:
	case fateUnconfirmed:
		return "", errors.Join(fmt.Errorf(
			"RESET OF PLANT %d NOT CONFIRMED, IT MAY HAVE TAKEN EFFECT OR STILL DO SO: %w", plant, why), stopped)
	case fateNotSent, fateNotNeeded, fateRefused, fateNotReserved:
		note = fmt.Sprintf("this test did not reset it: %v", why)
	}
	if stopped != nil {
		return "", stopped
	}
	return note + "; reports running", nil
}
