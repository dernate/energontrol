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

// The rule for every write of the restore, the first as well as a repeated one.
func TestMayRestoreHeating(t *testing.T) {
	for name, tc := range map[string]struct {
		status uint64
		want   bool
	}{
		"switched on":                    {hOn, true},
		"switched on and active":         {hOnActive, true},
		"switched on, but faulted":       {hOn | energontrol.RbhFault, true},
		"switched on, no supply":         {hOn | energontrol.RbhNoSupplyPowerAvailable, true},
		"standard":                       {hOff, false},
		"automatic suppressed only":      {hAutoOff, false},
		"manually on only":               {hOff | energontrol.RbhManualOnSCADA, false},
		"on inside the plant":            {hOff | energontrol.RbhManualOnWEA, false},
		"automatic heating in operation": {hOff | energontrol.RbhAutoDeicingInOperation, false},
		"not installed, bits set":        {heatingCommand, false},
	} {
		if got := mayRestoreHeating(&energontrol.RbhState{Status: tc.status}); got != tc.want {
			t.Errorf("%s: mayRestoreHeating = %t, want %t", name, got, tc.want)
		}
	}
	if mayRestoreHeating(nil) {
		t.Error("the restore may be written although the most recent read failed")
	}
}

func TestCleanUpHeating(t *testing.T) {
	const (
		notRestored = "HEATING OF PLANT 4 NOT RESTORED, IT MAY BE ON OR COME ON"
		changed     = "HEATING OF PLANT 4 NOT RESTORED, IT SHOWS A SETTING THIS TEST DID NOT MAKE"
	)
	off, autoOff := heatingBaseline{hOff, energontrol.RbhSetStandard}, heatingBaseline{hAutoOff, energontrol.RbhSetAutoOff}
	ok, busy := sent(resCommanded), sent(notFree(energontrol.SessionWaitEnd))
	unreadable := energontrol.RbhState{PlantNo: 4, Err: energontrol.ErrBadQuality}
	unread := slices.Repeat([]energontrol.RbhState{unreadable}, 46)
	faulted := slices.Repeat([]uint64{hOn | energontrol.RbhFault}, 46)

	for _, tc := range []struct {
		name    string
		on      command
		sawOn   bool
		found   heatingBaseline
		states  []energontrol.RbhState
		ctrl    []energontrol.PlantState // nil: running
		sets    []command
		calls   []string
		note    string
		problem []string
	}{
		{name: "restored to standard", on: ok, sawOn: true, found: off, states: words(hOn, hOff), sets: []command{ok},
			calls: []string{"read 0x900a", "SET Standard", "read 0x9000 x2", "read Start"},
			note:  "set back to Standard by this test"},
		{name: "restored to automatic off", on: ok, sawOn: true, found: autoOff,
			states: words(hOnActive, hOnActive, hAutoOff), sets: []command{ok},
			calls: []string{"read 0x910a", "SET AutoOff", "read 0x910a", "read 0x9002 x2", "read Start"},
			note:  "set back to AutoOff by this test"},
		{name: "waits for the heating to show", on: ok, found: off, states: words(hOff, hOff, hOn, hOff),
			sets: []command{ok}, note: "set back",
			calls: []string{"read 0x9000 x2", "read 0x900a", "SET Standard", "read 0x9000 x2", "read Start"}},
		{name: "waits through unreadable states", on: ok, sawOn: true, found: off,
			states: append([]energontrol.RbhState{unreadable}, words(hOn, hOff)...), sets: []command{ok}, note: "set back",
			calls: []string{"read error", "read 0x900a", "SET Standard", "read 0x9000 x2", "read Start"}},
		{name: "waits for the session", on: ok, sawOn: true, found: off, states: words(hOn, hOn, hOn, hOff),
			sets: []command{busy, busy, ok}, note: "set back",
			calls: []string{"read 0x900a", "SET Standard", "read 0x900a", "SET Standard", "read 0x900a",
				"SET Standard", "read 0x9000 x2", "read Start"}},

		// An operator has suppressed the automatic system since. Writing
		// Standard would hand the heating back to it.
		{name: "changed by an operator", on: ok, sawOn: true, found: off, states: words(hAutoOff),
			calls:   []string{"read 0x9002 x3", "read Start"},
			problem: []string{changed, "it was seen switched on", "so somebody or something else changed it and nothing was sent"}},
		{name: "changed back by an operator", on: ok, sawOn: true, found: off, states: words(hOff),
			calls: []string{"read 0x9000 x3", "read Start"}, problem: []string{changed}},
		// One read is not enough to say that somebody or something else changed it.
		{name: "one read shows another setting", on: ok, sawOn: true, found: off, states: words(hAutoOff, hOn, hOff),
			sets: []command{ok}, note: "set back",
			calls: []string{"read 0x9002", "read 0x900a", "SET Standard", "read 0x9000 x2", "read Start"}},
		{name: "two reads that do not match", on: ok, sawOn: true, found: off, states: words(hAutoOff, hOff, hOn, hOff),
			sets: []command{ok}, note: "set back",
			calls: []string{"read 0x9002", "read 0x9000", "read 0x900a", "SET Standard", "read 0x9000 x2", "read Start"}},
		{name: "another setting between read errors", on: ok, sawOn: true, found: off,
			states:  append(append([]energontrol.RbhState{unreadable}, words(hAutoOff)...), unreadable),
			calls:   []string{"read error", "read 0x9002", "read error x45", "read Start"},
			problem: []string{notRestored, "nothing was sent"}},
		// A word without the "installed" bit says nothing about the setting.
		{name: "a moment without the installed bit", on: ok, sawOn: true, found: off, states: words(0, 0, hOn, hOff),
			sets: []command{ok}, note: "set back",
			calls: []string{"read 0x0 x2", "read 0x900a", "SET Standard", "read 0x9000 x2", "read Start"}},
		{name: "stays without the installed bit", on: ok, sawOn: true, found: off, states: words(0),
			calls: []string{"read 0x0 x47", "read Start"}, problem: []string{notRestored, "not available"}},
		{name: "never shows", on: ok, found: off, states: words(hOff),
			calls: []string{"read 0x9000 x47", "read Start"},
			problem: []string{notRestored, "neither the test nor the cleanup saw the heating switched on",
				"nothing was sent", "46 read(s) over 1m30s"}},
		{name: "shows half of the setting", on: ok, found: off, states: words(hAutoOff),
			calls: []string{"read 0x9002 x47", "read Start"}, problem: []string{notRestored, "nothing was sent"}},
		{name: "last readable state is somebody else's", on: ok, found: off,
			states:  append(words(hAutoOff), unreadable),
			calls:   []string{"read 0x9002", "read error x46", "read Start"},
			problem: []string{notRestored, "nothing was sent"}},

		// Next to a fault the setting is still this test's own.
		{name: "heating fault", on: ok, sawOn: true, found: off, states: words(append(faulted, hOff)...),
			sets: []command{ok}, calls: []string{"read 0x980a x46", "SET Standard", "read 0x9000 x2", "read Start"},
			problem: []string{"HEATING OF PLANT 4 RESTORED TO Standard, BUT", "Heating fault"}},
		{name: "heating fault, then changed by an operator", on: ok, found: off,
			states: words(hOn|energontrol.RbhFault, hAutoOff),
			calls:  []string{"read 0x980a", "read 0x9002 x3", "read Start"}, problem: []string{changed}},

		// If the most recent read failed, the setting is not known to be this
		// test's own, whatever was read earlier. The library reads the plant again
		// before it writes, and would act on whatever it finds.
		{name: "unreadable while an operator changes it", on: ok, sawOn: true, found: off,
			states:  append(slices.Clone(unread), words(hAutoOff)...),
			calls:   []string{"read error x46", "read 0x9002", "read Start"},
			problem: []string{notRestored, "nothing was sent", "quality"}},
		{name: "own setting, then unreadable", on: ok, sawOn: true, found: off,
			states:  append(words(hOn|energontrol.RbhFault), unreadable),
			calls:   []string{"read 0x980a", "read error x46", "read Start"},
			problem: []string{notRestored, "the last read does not show the setting this test made, so nothing was sent", "quality"}},
		{name: "unreadable while waiting for the session", on: ok, sawOn: true, found: off,
			states: append(words(hOn), unreadable), sets: []command{busy},
			calls:   []string{"read 0x900a", "SET Standard", "read error x57", "read Start"},
			problem: []string{notRestored, "quality"}},
		{name: "readable again while waiting for the session", on: ok, sawOn: true, found: off,
			states: append(append(words(hOn), unreadable, unreadable), words(hOn, hOff)...), sets: []command{busy, ok},
			calls: []string{"read 0x900a", "SET Standard", "read error x2", "read 0x900a", "SET Standard",
				"read 0x9000 x2", "read Start"}, note: "set back"},

		{name: "still active after the restore", on: ok, sawOn: true, found: off,
			states:  words(hOnActive, hOff|energontrol.RbhHeatingInOperationSCADA),
			sets:    []command{ok},
			calls:   []string{"read 0x910a", "SET Standard", "read 0x9100 x47", "read Start"},
			problem: []string{"RESTORED TO Standard, BUT NOT REPORTED AS IT WAS FOUND", "over 1m30s"}},
		{name: "the restore shows late, over another setting", on: ok, sawOn: true, found: off,
			states: words(hOn, hOn, hAutoOff, hAutoOff, hAutoOff, hOff), sets: []command{ok}, note: "set back",
			calls: []string{"read 0x900a", "SET Standard", "read 0x900a", "read 0x9002 x3", "read 0x9000 x2", "read Start"}},
		{name: "changes right after the restore", on: ok, sawOn: true, found: off, states: words(hOn, hOff, hAutoOff),
			sets: []command{ok}, calls: []string{"read 0x900a", "SET Standard", "read 0x9000", "read 0x9002", "read Start"},
			problem: []string{"HEATING OF PLANT 4 NOT AS IT WAS FOUND"}},
		{name: "unreadable right after the restore", on: ok, sawOn: true, found: off,
			states: append(words(hOn, hOff), unreadable), sets: []command{ok},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x9000", "read error", "read Start"},
			problem: []string{"HEATING OF PLANT 4 UNKNOWN", "quality"}},

		{name: "changed by somebody else while waiting", on: ok, sawOn: true, found: off, states: words(hOn, hAutoOff),
			sets:    []command{busy},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x9002 x3", "read Start"},
			problem: []string{changed}},
		{name: "seen by the cleanup only, then changed", on: ok, found: off, states: words(hOn, hAutoOff),
			sets:    []command{busy},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x9002 x3", "read Start"},
			problem: []string{changed}},
		{name: "already restored when it was sent", on: ok, sawOn: true, found: off, states: words(hOn),
			sets: []command{sent(resAlready)}, calls: []string{"read 0x900a", "SET Standard", "read 0x900a", "read Start"},
			problem: []string{notRestored, "nothing was written, because the plant reports that setting"}},
		{name: "restore uncertain", on: ok, sawOn: true, found: off, states: words(hOn), sets: []command{sent(resUncertain)},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x900a", "read Start"},
			problem: []string{notRestored, "must not be repeated", uncertainText}},
		{name: "restore left open", on: ok, sawOn: true, found: off, states: words(hOn), sets: []command{sent(resLeftOpen)},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x900a", "read Start"},
			problem: []string{notRestored, uncertainText}},
		{name: "restore refused", on: ok, sawOn: true, found: off, states: words(hOn), sets: []command{sent(resRefused)},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x900a", "read Start"},
			problem: []string{notRestored, "not permitted"}},
		{name: "restore call failed", on: ok, sawOn: true, found: off, states: words(hOn),
			sets:    []command{{attempted: true, err: io.ErrUnexpectedEOF}},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x900a", "read Start"},
			problem: []string{notRestored, "unexpected EOF"}},
		{name: "restore lost the reservation", on: ok, sawOn: true, found: off, states: words(hOn),
			sets: []command{sent(failedWith(&energontrol.SessionStateError{PlantNo: 4,
				Want: energontrol.SessionReserved, Got: energontrol.SessionOccupied}))},
			calls:   []string{"read 0x900a", "SET Standard", "read 0x900a", "read Start"},
			problem: []string{notRestored, "must not be repeated"}},

		// Nothing was sent. The line still comes from a read.
		{name: "never sent", found: off, states: words(hOff), calls: []string{"read 0x9000", "read Start"},
			note: "this test did not change the heating"},
		{name: "refused", on: sent(resRefused), found: off, states: words(hOff),
			calls: []string{"read 0x9000", "read Start"}, note: "this test did not change the heating"},
		{name: "session not free", on: busy, found: off, states: words(hOff),
			calls: []string{"read 0x9000", "read Start"}, note: "this test did not change the heating"},
		{name: "session not free, changed since", on: busy, found: off, states: words(hAutoOff),
			calls: []string{"read 0x9002", "read Start"}, problem: []string{"HEATING OF PLANT 4 NOT AS IT WAS FOUND"}},
		{name: "never sent, no installed bit now", found: off, states: words(0),
			calls: []string{"read 0x0", "read Start"}, problem: []string{"HEATING OF PLANT 4 UNKNOWN", "not available"}},
		{name: "already heating", on: sent(resAlready), found: off, states: words(hOn),
			calls:   []string{"read 0x900a", "read Start"},
			problem: []string{"HEATING OF PLANT 4 SWITCHED ON BY SOMEBODY OR SOMETHING ELSE", "Heating manually on (SCADA)"}},
		{name: "already heating, off again", on: sent(resAlready), found: off, states: words(hOff),
			calls:   []string{"read 0x9000", "read Start"},
			problem: []string{"HEATING OF PLANT 4 SWITCHED ON BY SOMEBODY OR SOMETHING ELSE"}},

		{name: "failed", on: sent(resFailed), found: off, states: words(hOff), calls: []string{"read 0x9000", "read Start"},
			problem: []string{notRestored, "occupied", "status word 36864"}},
		{name: "uncertain", on: sent(resUncertain), found: off, states: words(hOn),
			calls: []string{"read 0x900a", "read Start"}, problem: []string{notRestored, uncertainText}},
		{name: "call failed", on: command{attempted: true, err: errors.New("no answer")}, found: off,
			states: words(hOn), calls: []string{"read 0x900a", "read Start"}, problem: []string{notRestored, "no answer"}},

		// The heating is fine, the plant is not.
		{name: "restored, but the plant stopped", on: ok, sawOn: true, found: off, states: words(hOn, hOff),
			ctrl: reads(stop90), sets: []command{ok}, calls: []string{"read 0x900a", "SET Standard", "read 0x9000 x2", "read Stop90"},
			problem: []string{"PLANT 4 IS NOT RUNNING ANY MORE", "Stop90"}},
		{name: "not changed, but the plant is unreadable", found: off, states: words(hOff),
			ctrl:    []energontrol.PlantState{{PlantNo: 4, Err: energontrol.ErrStaleValue}},
			calls:   []string{"read 0x9000", "read error"},
			problem: []string{"PLANT 4 STATE UNKNOWN", "stale"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ctrl == nil {
				tc.ctrl = reads(running)
			}
			f := &fakeHeating{fakePlant: fakePlant{t: t, ctrl: tc.ctrl}, states: tc.states, sets: tc.sets}
			note, err := cleanUpHeating(t.Context(), f, 4, tc.on, tc.sawOn, tc.found)
			f.wantCalls(tc.calls...)
			if tc.problem != nil {
				wantError(t, err, tc.problem...)
				return
			}
			if err != nil {
				t.Errorf("unexpected problem: %v", err)
			}
			if tc.note == "" || !strings.Contains(note, tc.note) {
				t.Errorf("note %q does not mention %q", note, tc.note)
			}
		})
	}
}

// A session that never becomes free ends the attempts within restoreTime.
func TestCleanUpHeatingGivesUp(t *testing.T) {
	off := heatingBaseline{hOff, energontrol.RbhSetStandard}
	blocked := func() *fakeHeating {
		return &fakeHeating{fakePlant: fakePlant{t: t, ctrl: reads(running)}, states: words(hOn),
			sets: []command{sent(notFree(energontrol.SessionBlocked))}}
	}
	f := blocked()
	_, err := cleanUpHeating(t.Context(), f, 4, sent(resCommanded), true, off)
	wantError(t, err, "NOT RESTORED", "did not become free in time", "attempt 13, 2m0s", "blocked")
	if n := strings.Count(strings.Join(f.calls, ","), "SET Standard"); n != 13 {
		t.Errorf("%d attempts, want 13", n)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f = blocked()
	_, err = cleanUpHeating(ctx, f, 4, sent(resCommanded), true, off)
	f.wantCalls("read 0x900a", "SET Standard", "read 0x900a", "read Start")
	wantError(t, err, "NOT RESTORED", "ran out")
}
