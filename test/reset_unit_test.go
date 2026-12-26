package live

import (
	"io"
	"strings"
	"testing"

	"github.com/dernate/energontrol/v2"
)

func TestConcludeReset(t *testing.T) {
	const notConfirmed = "RESET OF PLANT 4 NOT CONFIRMED, IT MAY HAVE TAKEN EFFECT OR STILL DO SO"
	unreadable := []energontrol.PlantState{{PlantNo: 4, Err: energontrol.ErrBadQuality}}

	for _, tc := range []struct {
		name    string
		reset   command
		ctrl    []energontrol.PlantState
		note    string
		problem []string
	}{
		{name: "confirmed", reset: sent(resCommanded), ctrl: reads(running), note: "reset by this test; reports running"},
		{name: "confirmed, stopped", reset: sent(resCommanded), ctrl: reads(stop90),
			problem: []string{"PLANT 4 IS NOT RUNNING ANY MORE", "Stop90"}},
		{name: "confirmed, unreadable", reset: sent(resCommanded), ctrl: unreadable,
			problem: []string{"PLANT 4 STATE UNKNOWN", "quality"}},
		{name: "failed", reset: sent(resFailed), ctrl: reads(running), problem: []string{notConfirmed, "occupied"}},
		{name: "uncertain, stopped", reset: sent(resUncertain), ctrl: reads(stop90),
			problem: []string{notConfirmed, uncertainText, "PLANT 4 IS NOT RUNNING ANY MORE"}},
		{name: "left open", reset: sent(resLeftOpen), ctrl: reads(running), problem: []string{notConfirmed, uncertainText}},
		{name: "call failed", reset: command{attempted: true, err: io.ErrUnexpectedEOF}, ctrl: reads(running),
			problem: []string{notConfirmed, "unexpected EOF"}},
		{name: "no result", reset: command{attempted: true}, ctrl: reads(running), problem: []string{notConfirmed, "no result"}},
		{name: "session not free", reset: sent(notFree(energontrol.SessionOccupied)), ctrl: reads(running),
			note: "this test did not reset it"},
		{name: "refused, stopped", reset: sent(resRefused), ctrl: reads(stop90),
			problem: []string{"PLANT 4 IS NOT RUNNING ANY MORE"}},
		{name: "never sent", ctrl: reads(running), note: "this test did not reset it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakePlant{t: t, ctrl: tc.ctrl}
			note, err := concludeReset(t.Context(), f, 4, tc.reset)
			if len(f.calls) != 1 || !strings.HasPrefix(f.calls[0], "read ") {
				t.Errorf("operations %q, want exactly one read", f.calls)
			}
			if tc.problem != nil {
				wantError(t, err, tc.problem...)
				return
			}
			if err != nil {
				t.Errorf("unexpected problem: %v", err)
			}
			if !strings.Contains(note, tc.note) {
				t.Errorf("note %q does not mention %q", note, tc.note)
			}
		})
	}
}
