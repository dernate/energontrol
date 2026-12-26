package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/dernate/energontrol/v2"
)

const (
	hInstalled = energontrol.RbhInstalled
	hOff       = hInstalled | energontrol.RbhDeicingAllowedInOperation
	hAutoOff   = hOff | energontrol.RbhAutoOffWEA
	hOn        = hAutoOff | energontrol.RbhManualOnSCADA
	hOnActive  = hOn | energontrol.RbhHeatingInOperationSCADA
)

// fakeHeating is fakePlant for the heating.
type fakeHeating struct {
	fakePlant
	states []energontrol.RbhState
	sets   []command
}

func (f *fakeHeating) heatingState(context.Context, uint8) energontrol.RbhState {
	s := next(&f.states)
	if s.Err != nil {
		f.record("read error")
	} else {
		f.record(fmt.Sprintf("read %#x", s.Status))
	}
	return s
}

func (f *fakeHeating) setHeating(_ context.Context, plant uint8, v energontrol.RbhValue) command {
	f.record("SET " + v.String())
	if plant != 4 {
		f.t.Errorf("the heating of plant %d was set", plant)
	}
	if len(f.sets) == 0 {
		f.t.Error("a heating command was sent that this scenario does not allow")
		return command{attempted: true}
	}
	return next(&f.sets)
}

func words(status ...uint64) []energontrol.RbhState {
	out := make([]energontrol.RbhState, 0, len(status))
	for _, s := range status {
		out = append(out, energontrol.RbhState{PlantNo: 4, Status: s})
	}
	return out
}

// notFree is the result of a command that found the session taken.
func notFree(got energontrol.SessionState) energontrol.PlantResult {
	return failedWith(&energontrol.SessionStateError{PlantNo: 4, Want: energontrol.SessionFree, Got: got})
}

func TestNewHeatingBaseline(t *testing.T) {
	const allowed = energontrol.RbhAutoDeicingAllowed | energontrol.RbhPreventiveHeaterAllowed
	for status, want := range map[uint64]energontrol.RbhValue{
		hOff:               energontrol.RbhSetStandard,
		hOff | allowed:     energontrol.RbhSetStandard,
		hAutoOff:           energontrol.RbhSetAutoOff,
		hAutoOff | allowed: energontrol.RbhSetAutoOff,
	} {
		if got, err := newHeatingBaseline(status); err != nil || got.restore != want || got.status != status {
			t.Errorf("newHeatingBaseline(%#x) = %+v, %v, want %s", status, got, err, want)
		}
	}
	for name, status := range map[string]uint64{
		"zero":                     0,
		"no heating":               energontrol.RbhNotInstalledValue,
		"no heating, 1<<16":        1 << 16,
		"not allowed in operation": hInstalled | allowed,
		"no supply power":          hOff | energontrol.RbhNoSupplyPowerAvailable,
		"fault":                    hOff | energontrol.RbhFault,
		"on inside the plant":      hOff | energontrol.RbhManualOnWEA,
		"on from SCADA":            hOn,
		"on from SCADA, automatic": hOff | energontrol.RbhManualOnSCADA,
		"automatic, stopped":       hOff | energontrol.RbhAutoDeicingWhenStopped,
		"automatic, in operation":  hOff | energontrol.RbhAutoDeicingInOperation,
		"preventive":               hOff | energontrol.RbhHeatingPreventiveAuto,
		"SCADA, stopped":           hOff | energontrol.RbhHeatingWhenStoppedSCADA,
		"SCADA, in operation":      hOff | energontrol.RbhHeatingInOperationSCADA,
		"undocumented bit 9":       hOff | 1<<9,
		"undocumented bit 14":      hOff | 1<<14,
		"beyond 16 bits":           hOff | 1<<16,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := newHeatingBaseline(status)
			wantError(t, err, "status word")
		})
	}
}

func TestCheckHeatingBaseline(t *testing.T) {
	good := energontrol.RbhState{PlantNo: 2, Status: hOff}
	got, err := checkHeatingBaseline([]uint8{2, 4}, energontrol.RbhStates{good, {PlantNo: 4, Status: hAutoOff}})
	if err != nil || got[2].restore != energontrol.RbhSetStandard || got[4].restore != energontrol.RbhSetAutoOff {
		t.Errorf("baselines = %v, %v", got, err)
	}
	for _, tc := range []struct {
		states    energontrol.RbhStates
		fragments []string
	}{
		{energontrol.RbhStates{good}, []string{"plant 4", "no heating state"}},
		{energontrol.RbhStates{good, {PlantNo: 4, Status: hOff, Err: energontrol.ErrStaleValue}},
			[]string{"plant 4", "stale"}},
		{energontrol.RbhStates{good, {PlantNo: 4, Status: hOff | energontrol.RbhManualOnWEA}},
			[]string{"plant 4", "inside the plant"}},
	} {
		got, err := checkHeatingBaseline([]uint8{2, 4}, tc.states)
		wantError(t, err, tc.fragments...)
		if got != nil {
			t.Errorf("baselines %v returned next to an error", got)
		}
	}
	_, err = checkHeatingBaseline(nil, nil)
	wantError(t, err, "no plant numbers")
}

// The whole status word counts: every single bit that differs from what the
// step allows is a failure.
func TestHeatingStatusChecks(t *testing.T) {
	for _, base := range []uint64{hOff, hAutoOff, hOff | energontrol.RbhAutoDeicingAllowed} {
		b, err := newHeatingBaseline(base)
		if err != nil {
			t.Fatal(err)
		}
		on := base | heatingCommand
		if b.restored(base) != nil || b.switchedOn(on) != nil {
			t.Errorf("baseline %#x: the expected status words are refused", base)
		}
		for bit := range 17 {
			mask := uint64(1) << bit
			if b.restored(base^mask) == nil {
				t.Errorf("baseline %#x: restored although bit %d differs", base, bit)
			}
			active := mask&heatingActive != 0
			if (b.switchedOn(on^mask) == nil) != active {
				t.Errorf("baseline %#x: switched on with bit %d changed, want accepted %t", base, bit, active)
			}
		}
	}
}

func TestNotReserved(t *testing.T) {
	if !notReserved(sent(notFree(energontrol.SessionWaitEnd)), 4) {
		t.Error("a session that was not free is not recognised")
	}
	// The library fails a plant before it draws credentials for it, so none of
	// these can carry the marker; if one ever does, it was reserved.
	for name, c := range map[string]command{
		"never sent": {},
		"whole call": {attempted: true, err: &energontrol.SessionStateError{Want: energontrol.SessionFree}},
		"whole call, with a result": {attempted: true, err: io.ErrUnexpectedEOF,
			results: energontrol.Results{notFree(energontrol.SessionWaitEnd)}},
		"refused": sent(energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeNotPermitted,
			Err: notFree(energontrol.SessionWaitEnd).Err}),
		"other plant": sent(energontrol.PlantResult{PlantNo: 2, Outcome: energontrol.OutcomeFailed}),
		"confirmed":   sent(resCommanded),
		"left open": sent(failedWith(&energontrol.SessionStateError{Want: energontrol.SessionFree},
			energontrol.ErrSessionLeftOpen)),
		"uncertain": sent(failedWith(&energontrol.SessionStateError{Want: energontrol.SessionFree},
			energontrol.ErrOutcomeUncertain)),
		"plain occupied": sent(resFailed),
	} {
		if notReserved(c, 4) {
			t.Errorf("%s: taken for a command that wrote nothing", name)
		}
	}
	for _, want := range []energontrol.SessionState{energontrol.SessionReserved,
		energontrol.SessionParameterInput, energontrol.SessionWaitEnd} {
		if notReserved(sent(failedWith(&energontrol.SessionStateError{Want: want})), 4) {
			t.Errorf("a failure while waiting for %s is after the reservation", want)
		}
	}
}

func TestCleanUpHeating(t *testing.T) {
	const notRestored = "HEATING OF PLANT 4 NOT RESTORED, IT MAY BE ON OR COME ON"
	off, autoOff := heatingBaseline{hOff, energontrol.RbhSetStandard}, heatingBaseline{hAutoOff, energontrol.RbhSetAutoOff}
	ok, busy := sent(resCommanded), sent(notFree(energontrol.SessionWaitEnd))
	unreadable := energontrol.RbhState{PlantNo: 4, Err: energontrol.ErrBadQuality}

	for _, tc := range []struct {
		name    string
		on      command
		found   heatingBaseline
		states  []energontrol.RbhState
		sets    []command
		calls   []string
		problem []string
	}{
		{name: "restored to standard", on: ok, found: off, states: words(hOn, hOff), sets: []command{ok},
			calls: []string{"read 0x900a", "SET Standard", "read 0x9000"}},
		{name: "restored to automatic off", on: ok, found: autoOff, states: words(hOnActive, hOnActive, hAutoOff),
			sets: []command{ok}, calls: []string{"read 0x910a", "SET AutoOff", "read 0x910a", "read 0x9002"}},
		{name: "waits for the heating to show", on: ok, found: off, states: words(hOff, hOff, hOn, hOff),
			sets: []command{ok}, calls: []string{"read 0x9000 x2", "read 0x900a", "SET Standard", "read 0x9000"}},
		{name: "waits through unreadable states", on: ok, found: off,
			states: append([]energontrol.RbhState{unreadable}, words(hOn, hOff)...), sets: []command{ok},
			calls: []string{"read error", "read 0x900a", "SET Standard", "read 0x9000"}},
		{name: "waits for the session", on: ok, found: off, states: words(hOn, hOn, hOn, hOff),
			sets: []command{busy, busy, ok},
			calls: []string{"read 0x900a", "SET Standard", "read 0x900a", "SET Standard", "read 0x900a",
				"SET Standard", "read 0x9000"}},

		{name: "never shows, restored anyway", on: ok, found: off,
			states: append(words(slices.Repeat([]uint64{hOff | energontrol.RbhAutoOffWEA}, 46)...), words(hOff)...), sets: []command{ok},
			calls:   []string{"read 0x9002 x46", "SET Standard", "read 0x9000"},
			problem: []string{"HEATING OF PLANT 4 RESTORED TO Standard, BUT IT NEVER REPORTED", "46 read(s) over 1m30s"}},
		{name: "never shows, nothing written", on: ok, found: off, states: words(hOff), sets: []command{sent(resAlready)},
			calls:   []string{"read 0x9000 x46", "SET Standard"},
			problem: []string{notRestored, "nothing was written", "46 read(s)"}},
		{name: "heating fault", on: ok, found: off,
			states: append(words(slices.Repeat([]uint64{hOn | energontrol.RbhFault}, 46)...), words(hOff)...), sets: []command{ok},
			calls: []string{"read 0x980a x46", "SET Standard", "read 0x9000"}, problem: []string{"Heating fault"}},
		{name: "still active after the restore", on: ok, found: off,
			states:  words(hOnActive, hOff|energontrol.RbhHeatingInOperationSCADA),
			sets:    []command{ok},
			calls:   []string{"read 0x910a", "SET Standard", "read 0x9100 x46"},
			problem: []string{"RESTORED TO Standard, BUT NOT REPORTED AS IT WAS FOUND", "over 1m30s"}},

		{name: "changed by somebody else meanwhile", on: ok, found: off, states: words(hOn, hAutoOff), sets: []command{busy},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x9002"},
			problem: []string{notRestored, "somebody else"}},
		{name: "restore uncertain", on: ok, found: off, states: words(hOn), sets: []command{sent(resUncertain)},
			calls: []string{"read 0x900a", "SET Standard"}, problem: []string{notRestored, "must not be repeated", uncertainText}},
		{name: "restore left open", on: ok, found: off, states: words(hOn), sets: []command{sent(resLeftOpen)},
			calls: []string{"read 0x900a", "SET Standard"}, problem: []string{notRestored, uncertainText}},
		{name: "restore refused", on: ok, found: off, states: words(hOn), sets: []command{sent(resRefused)},
			calls: []string{"read 0x900a", "SET Standard"}, problem: []string{notRestored, "not permitted"}},
		{name: "restore call failed", on: ok, found: off, states: words(hOn),
			sets:  []command{{attempted: true, err: io.ErrUnexpectedEOF}},
			calls: []string{"read 0x900a", "SET Standard"}, problem: []string{notRestored, "unexpected EOF"}},
		{name: "restore lost the reservation", on: ok, found: off, states: words(hOn),
			sets: []command{sent(failedWith(&energontrol.SessionStateError{PlantNo: 4,
				Want: energontrol.SessionReserved, Got: energontrol.SessionOccupied}))},
			calls: []string{"read 0x900a", "SET Standard"}, problem: []string{notRestored, "must not be repeated"}},

		{name: "never sent", found: off, states: words(hOff)},
		{name: "already heating", on: sent(resAlready), found: off, states: words(hOn)},
		{name: "refused", on: sent(resRefused), found: off, states: words(hOff)},
		{name: "failed", on: sent(resFailed), found: off, states: words(hOff), problem: []string{notRestored, "occupied"}},
		{name: "uncertain", on: sent(resUncertain), found: off, states: words(hOn), problem: []string{notRestored, uncertainText}},
		{name: "call failed", on: command{attempted: true, err: errors.New("no answer")}, found: off,
			states: words(hOn), problem: []string{notRestored, "no answer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeHeating{fakePlant: fakePlant{t: t}, states: tc.states, sets: tc.sets}
			note, err := cleanUpHeating(t.Context(), f, 4, tc.on, tc.found)
			f.wantCalls(tc.calls...)
			if tc.problem != nil {
				wantError(t, err, tc.problem...)
			} else if err != nil || note == "" {
				t.Errorf("note %q, unexpected problem: %v", note, err)
			}
		})
	}
}

// A session that never becomes free ends the attempts within restoreTime.
func TestCleanUpHeatingGivesUp(t *testing.T) {
	f := &fakeHeating{fakePlant: fakePlant{t: t}, states: words(hOn),
		sets: []command{sent(notFree(energontrol.SessionBlocked))}}
	_, err := cleanUpHeating(t.Context(), f, 4, sent(resCommanded), heatingBaseline{hOff, energontrol.RbhSetStandard})
	wantError(t, err, "NOT RESTORED", "did not become free in time", "attempt 13, 2m0s", "blocked")
	if n := strings.Count(strings.Join(f.calls, ","), "SET Standard"); n != 13 {
		t.Errorf("%d attempts, want 13", n)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f = &fakeHeating{fakePlant: fakePlant{t: t}, states: words(hOn),
		sets: []command{sent(notFree(energontrol.SessionBlocked))}}
	_, err = cleanUpHeating(ctx, f, 4, sent(resCommanded), heatingBaseline{hOff, energontrol.RbhSetStandard})
	f.wantCalls("read 0x900a", "SET Standard")
	wantError(t, err, "NOT RESTORED", "ran out")
}
