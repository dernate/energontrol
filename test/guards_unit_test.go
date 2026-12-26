package live

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dernate/energontrol/v2"
)

// wantError fails unless err is set and mentions every given fragment.
func wantError(t *testing.T, err error, fragments ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("accepted, want an error mentioning %q", fragments)
		return
	}
	for _, f := range fragments {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("error %q does not mention %q", err, f)
		}
	}
}

func TestParseUserID(t *testing.T) {
	for name, v := range map[string]string{
		"unset or empty": "",
		"blank":          " ",
		"zero":           "0",
		"zeros":          "000",
		"not a number":   "abc",
		"negative":       "-1",
		"too large":      "4294967296",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseUserID(v)
			wantError(t, err, "USERID")
		})
	}
	for v, want := range map[string]uint64{"1": 1, "4294967295": 4294967295} {
		if got, err := parseUserID(v); err != nil || got != want {
			t.Errorf("parseUserID(%q) = %d, %v, want %d", v, got, err, want)
		}
	}
}

func TestParseParkNo(t *testing.T) {
	for name, v := range map[string]string{
		"unset or empty": "",
		"blank":          " ",
		"zero":           "0",
		"not a number":   "abc",
		"negative":       "-1",
		"too large":      "18446744073709551616",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseParkNo(v)
			wantError(t, err, "PARKNO")
		})
	}
	if got, err := parseParkNo("5678"); err != nil || got != 5678 {
		t.Errorf("parseParkNo(5678) = %d, %v", got, err)
	}
}

func TestCheckCtrlStates(t *testing.T) {
	const running = energontrol.CtrlStart
	ok := energontrol.PlantState{PlantNo: 2, Ctrl: running}

	if err := checkCtrlStates([]uint8{2, 4},
		energontrol.PlantStates{ok, {PlantNo: 4, Ctrl: running}}, running); err != nil {
		t.Errorf("running plants refused: %v", err)
	}
	wantError(t, checkCtrlStates(nil, nil, running), "no plant numbers")
	wantError(t, checkCtrlStates([]uint8{2, 4}, energontrol.PlantStates{ok}, running), "plant 4", "no state")
	// Ctrl is zero, which is "running", when a plant could not be read.
	wantError(t, checkCtrlStates([]uint8{2, 4}, energontrol.PlantStates{ok,
		{PlantNo: 4, Err: energontrol.ErrBadQuality}}, running), "plant 4", "unknown", "quality")

	// Everything that is not running, including values the package does not know.
	for v := energontrol.CtrlValue(1); v <= 256; v++ {
		err := checkCtrlStates([]uint8{2, 4}, energontrol.PlantStates{ok, {PlantNo: 4, Ctrl: v}}, running)
		wantError(t, err, "plant 4", v.String())
	}
	// Every offending plant is named, not only the first.
	wantError(t, checkCtrlStates([]uint8{4, 5}, energontrol.PlantStates{
		{PlantNo: 4, Ctrl: energontrol.CtrlStopIceDetection},
		{PlantNo: 5, Ctrl: energontrol.CtrlStopEnercon}}, running),
		"plant 4", "StopIceDetection", "plant 5", "StopEnercon")
}

// Results as the library reports them, for plant 4.
var (
	resCommanded = energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeCommanded}
	resAlready   = energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeAlreadyInState}
	resRefused   = energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeNotPermitted,
		Err: energontrol.ErrPlantUnderEnerconControl}
	resFailed = energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeFailed,
		Err: energontrol.ErrSessionOccupied}
	resUncertain = energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeFailed,
		Err: errors.Join(energontrol.ErrSessionState, energontrol.ErrOutcomeUncertain)}
	resLeftOpen = energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeFailed,
		Err: fmt.Errorf("%w: release failed", energontrol.ErrSessionLeftOpen)}
)

const uncertainText = "state of plant 4 is uncertain — check it before doing anything else"

func TestCheckResults(t *testing.T) {
	plants := []uint8{2, 4}
	check := func(r energontrol.PlantResult, outcomes ...energontrol.Outcome) error {
		return checkResults(plants, energontrol.Results{
			{PlantNo: 2, Outcome: energontrol.OutcomeCommanded}, r}, outcomes...)
	}
	const commanded, already = energontrol.OutcomeCommanded, energontrol.OutcomeAlreadyInState

	if err := check(resCommanded, commanded); err != nil {
		t.Errorf("commanded plants refused: %v", err)
	}
	if err := check(resAlready, commanded, already); err != nil {
		t.Errorf("a plant already in state refused although allowed: %v", err)
	}
	wantError(t, check(resAlready, commanded), "plant 4", "already in state")
	for _, allowed := range [][]energontrol.Outcome{
		{commanded}, {commanded, already},
		// Allowing an outcome never excuses a result that is not in the state.
		{commanded, already, energontrol.OutcomeFailed, energontrol.OutcomeNotPermitted},
	} {
		wantError(t, check(resRefused, allowed...), "plant 4", "not permitted", "higher rights")
		wantError(t, check(resFailed, allowed...), "plant 4", "failed", "occupied")
		wantError(t, check(resUncertain, allowed...), "plant 4", "failed", uncertainText)
		wantError(t, check(resLeftOpen, allowed...), "plant 4", "failed", "left open", uncertainText)
	}
	wantError(t, check(energontrol.PlantResult{PlantNo: 4, Err: energontrol.ErrBadQuality}, commanded), "plant 4")
	wantError(t, checkResults(plants, energontrol.Results{resCommanded}, commanded), "plant 2", "no result")
	wantError(t, checkResults(plants, nil, commanded), "plant 2", "plant 4")
	wantError(t, checkResults(nil, nil, commanded), "no plant numbers")
	// A plain failure must not cry wolf.
	if err := check(resFailed, commanded); err != nil && strings.Contains(err.Error(), "uncertain") {
		t.Errorf("a plain failure is called uncertain: %v", err)
	}
}

func TestDecideRestart(t *testing.T) {
	list := func(r energontrol.PlantResult) energontrol.Results { return energontrol.Results{r} }
	reads := func(v energontrol.CtrlValue) energontrol.PlantState {
		return energontrol.PlantState{PlantNo: 4, Ctrl: v}
	}
	const running, stopped = energontrol.CtrlStart, energontrol.CtrlStop90
	badID := energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeFailed,
		Err: energontrol.ErrIncorrectUserID}
	noRights := energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeFailed,
		Err: energontrol.ErrInsufficientRights}
	unread := energontrol.PlantState{PlantNo: 4, Err: energontrol.ErrBadQuality}

	for _, tc := range []struct {
		name        string
		stop, start energontrol.Results
		now         energontrol.PlantState
		restart     bool
		problem     []string // nil: nothing to report
	}{
		{"stopped by the test", list(resCommanded), nil, reads(stopped), true, nil},
		{"start failed cleanly", list(resCommanded), list(resFailed), reads(stopped), true, nil},
		{"started again", list(resCommanded), list(resCommanded), reads(running), false, nil},
		{"somebody else started it", list(resCommanded), list(resAlready), reads(running), false, nil},
		{"never commanded, running", nil, nil, reads(running), false, nil},
		{"stop refused, running", list(resRefused), nil, reads(running), false, nil},

		{"stop confirmed, still running", list(resCommanded), nil, reads(running), false,
			[]string{"PLANT 4 MAY STILL STOP"}},
		{"start confirmed, still stopped", list(resCommanded), list(resCommanded), reads(stopped), false,
			[]string{"PLANT 4 LEFT STOPPED", "Stop90"}},
		{"stopped for another reason since", list(resCommanded), nil,
			reads(energontrol.CtrlStopIceDetection), false, []string{"PLANT 4 LEFT STOPPED", "StopIceDetection"}},
		{"taken over by Enercon", list(resCommanded), nil,
			reads(energontrol.CtrlStopEnercon), false, []string{"PLANT 4 LEFT STOPPED", "StopEnercon"}},
		{"stopped by somebody else first", list(resAlready), nil, reads(stopped), false,
			[]string{"PLANT 4 LEFT STOPPED", "Stop90"}},
		{"never commanded, stopped", nil, nil, reads(stopped), false, []string{"PLANT 4 LEFT STOPPED"}},
		{"stop refused, stopped", list(resRefused), nil, reads(energontrol.CtrlStopEnercon), false,
			[]string{"PLANT 4 LEFT STOPPED"}},
		{"stop failed, stopped", list(resFailed), nil, reads(stopped), false, []string{"PLANT 4 LEFT STOPPED"}},
		{"stop failed, running", list(resFailed), nil, reads(running), false,
			[]string{"PLANT 4 MAY STILL STOP"}},
		{"stop uncertain, running", list(resUncertain), nil, reads(running), false, []string{uncertainText}},
		{"stop uncertain, stopped", list(resUncertain), nil, reads(stopped), false, []string{uncertainText}},
		{"stop left open", list(resLeftOpen), nil, reads(stopped), false, []string{uncertainText}},
		{"start uncertain", list(resCommanded), list(resUncertain), reads(stopped), false,
			[]string{"PLANT 4 LEFT STOPPED", uncertainText}},
		{"start left open", list(resCommanded), list(resLeftOpen), reads(stopped), false,
			[]string{"PLANT 4 LEFT STOPPED", uncertainText}},
		{"start uncertain, running", list(resCommanded), list(resUncertain), reads(running), false,
			[]string{"PLANT 4 MAY STILL STOP", uncertainText}},
		{"user id rejected", list(resCommanded), list(badID), reads(stopped), false,
			[]string{"PLANT 4 LEFT STOPPED", "incorrect user id"}},
		{"rights missing", list(resCommanded), list(noRights), reads(stopped), false,
			[]string{"PLANT 4 LEFT STOPPED", "insufficient rights"}},
		{"unreadable", list(resCommanded), nil, unread, false, []string{"PLANT 4 MAY BE LEFT STOPPED", "quality"}},
		{"communication error", list(resCommanded), nil, reads(energontrol.CtrlCommError), false,
			[]string{"PLANT 4 MAY BE LEFT STOPPED", "CommunicationError"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restart, err := decideRestart(4, tc.stop, tc.start, tc.now)
			if restart != tc.restart {
				t.Errorf("restart = %t, want %t", restart, tc.restart)
			}
			if tc.problem != nil {
				wantError(t, err, tc.problem...)
			} else if err != nil {
				t.Errorf("unexpected problem: %v", err)
			}
		})
	}
}

func TestHeatingRestoreValue(t *testing.T) {
	const installed = energontrol.RbhInstalled
	const allowed = energontrol.RbhAutoDeicingAllowed | energontrol.RbhDeicingAllowedInOperation |
		energontrol.RbhPreventiveHeaterAllowed
	for status, want := range map[uint64]energontrol.RbhValue{
		installed:                             energontrol.RbhSetStandard,
		installed | allowed:                   energontrol.RbhSetStandard,
		installed | energontrol.RbhAutoOffWEA: energontrol.RbhSetAutoOff,
		installed | allowed | energontrol.RbhAutoOffWEA: energontrol.RbhSetAutoOff,
	} {
		if got, err := heatingRestoreValue(status); err != nil || got != want {
			t.Errorf("heatingRestoreValue(%#x) = %s, %v, want %s", status, got, err, want)
		}
	}
	for name, status := range map[string]uint64{
		"zero":                     0,
		"no heating":               energontrol.RbhNotInstalledValue,
		"no heating, 1<<16":        1 << 16,
		"no supply power":          installed | energontrol.RbhNoSupplyPowerAvailable,
		"fault":                    installed | energontrol.RbhFault,
		"on inside the plant":      installed | energontrol.RbhManualOnWEA,
		"on from SCADA":            installed | energontrol.RbhManualOnSCADA | energontrol.RbhAutoOffWEA,
		"on from SCADA, automatic": installed | energontrol.RbhManualOnSCADA,
		"automatic, stopped":       installed | energontrol.RbhAutoDeicingWhenStopped,
		"automatic, in operation":  installed | energontrol.RbhAutoDeicingInOperation,
		"preventive":               installed | energontrol.RbhHeatingPreventiveAuto,
		"SCADA, stopped":           installed | energontrol.RbhHeatingWhenStoppedSCADA,
		"SCADA, in operation":      installed | energontrol.RbhHeatingInOperationSCADA,
		"undocumented bit 9":       installed | 1<<9,
		"undocumented bit 14":      installed | 1<<14,
		"beyond 16 bits":           installed | 1<<16,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := heatingRestoreValue(status)
			wantError(t, err, "status word")
		})
	}
}

func TestCheckHeatingBaseline(t *testing.T) {
	const installed = energontrol.RbhInstalled
	good := energontrol.RbhState{PlantNo: 2, Status: installed}

	got, err := checkHeatingBaseline([]uint8{2, 4}, energontrol.RbhStates{good,
		{PlantNo: 4, Status: installed | energontrol.RbhAutoOffWEA}})
	if err != nil || got[2] != energontrol.RbhSetStandard || got[4] != energontrol.RbhSetAutoOff {
		t.Errorf("restore values = %v, %v", got, err)
	}
	for _, tc := range []struct {
		states    energontrol.RbhStates
		fragments []string
	}{
		{energontrol.RbhStates{good}, []string{"plant 4", "no heating state"}},
		{energontrol.RbhStates{good, {PlantNo: 4, Status: installed, Err: energontrol.ErrStaleValue}},
			[]string{"plant 4", "stale"}},
		{energontrol.RbhStates{good, {PlantNo: 4, Status: installed | energontrol.RbhManualOnWEA}},
			[]string{"plant 4", "inside the plant"}},
	} {
		got, err := checkHeatingBaseline([]uint8{2, 4}, tc.states)
		wantError(t, err, tc.fragments...)
		if got != nil {
			t.Errorf("restore values %v returned next to an error", got)
		}
	}
	_, err = checkHeatingBaseline(nil, nil)
	wantError(t, err, "no plant numbers")
}

func TestCheckHeating(t *testing.T) {
	const (
		installed = energontrol.RbhInstalled
		autoOff   = installed | energontrol.RbhAutoOffWEA
		manualOn  = autoOff | energontrol.RbhManualOnSCADA
	)
	for _, tc := range []struct {
		status uint64
		want   energontrol.RbhValue
		ok     bool
	}{
		{manualOn, energontrol.RbhSetManualOn, true},
		{autoOff, energontrol.RbhSetManualOn, false},
		{installed, energontrol.RbhSetManualOn, false},
		{installed | energontrol.RbhManualOnSCADA, energontrol.RbhSetManualOn, false},
		{installed, energontrol.RbhSetStandard, true},
		// Handed back to the automatic system, which may well heat.
		{installed | energontrol.RbhAutoDeicingInOperation, energontrol.RbhSetStandard, true},
		{manualOn, energontrol.RbhSetStandard, false},
		{autoOff, energontrol.RbhSetStandard, false},
		{autoOff, energontrol.RbhSetAutoOff, true},
		{manualOn, energontrol.RbhSetAutoOff, false},
		{installed, energontrol.RbhSetAutoOff, false},
		{0, energontrol.RbhSetStandard, false},
		{manualOn, energontrol.RbhSetPresetDuration, false},
	} {
		err := checkHeating([]uint8{4}, energontrol.RbhStates{{PlantNo: 4, Status: tc.status}}, tc.want)
		if (err == nil) != tc.ok {
			t.Errorf("checkHeating(%#x, %s) = %v, want ok %t", tc.status, tc.want, err, tc.ok)
		}
	}
	wantError(t, checkHeating([]uint8{4}, nil, energontrol.RbhSetStandard), "plant 4")
	wantError(t, checkHeating([]uint8{4}, energontrol.RbhStates{{PlantNo: 4, Status: installed,
		Err: energontrol.ErrBadQuality}}, energontrol.RbhSetStandard), "plant 4", "quality")
	wantError(t, checkHeating(nil, nil, energontrol.RbhSetStandard), "no plant numbers")
}

func TestDecideHeatingRestore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		on      energontrol.Results
		restore bool
		problem []string
	}{
		{"commanded", energontrol.Results{resCommanded}, true, nil},
		{"nothing sent", nil, false, nil},
		{"already heating", energontrol.Results{resAlready}, false, nil},
		{"refused", energontrol.Results{resRefused}, false, nil},
		{"failed", energontrol.Results{resFailed}, false, []string{"HEATING OF PLANT 4 NOT RESTORED", "occupied"}},
		{"uncertain", energontrol.Results{resUncertain}, false,
			[]string{"HEATING OF PLANT 4 NOT RESTORED", uncertainText}},
		{"left open", energontrol.Results{resLeftOpen}, false,
			[]string{"HEATING OF PLANT 4 NOT RESTORED", uncertainText}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore, err := decideHeatingRestore(4, tc.on)
			if restore != tc.restore {
				t.Errorf("restore = %t, want %t", restore, tc.restore)
			}
			if tc.problem != nil {
				wantError(t, err, tc.problem...)
			} else if err != nil {
				t.Errorf("unexpected problem: %v", err)
			}
		})
	}
}
