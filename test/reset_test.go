package live

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dernate/energontrol/v2"
)

// resetOps is everything the end of the reset test may do to one plant. It
// cannot write: there is nothing to put back after a reset.
type resetOps interface {
	ctrlState(ctx context.Context, plant uint8) energontrol.PlantState
	sleep(ctx context.Context, d time.Duration) error
	now() time.Time
}

// resetSettle is how long the test waits after a reset before it reads the
// plant. It is longer than a state may be old, so that what is read cannot date
// from before the reset.
func resetSettle() time.Duration { return stateAge(true) + pollEvery }

// concludeReset waits for resetSettle and then reads one plant after the reset test and returns what to tell
// the operator: a note if it is known what happened and the plant is running, an
// error if not.
func concludeReset(ctx context.Context, ops resetOps, plant uint8, reset command) (string, error) {
	begin := ops.now()
	waited := ops.sleep(ctx, resetSettle())
	after := ops.now().Sub(begin).Round(time.Second)
	stopped := stillRunning(plant, ops.ctrlState(ctx, plant))
	if stopped == nil && waited != nil {
		stopped = fmt.Errorf("PLANT %d STATE UNKNOWN: it reports running, but that may date from before the reset: %w",
			plant, waited)
	}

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
	return fmt.Sprintf("%s; reports running, read %s after the command returned", note, after), nil
}
