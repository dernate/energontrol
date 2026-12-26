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

func TestCheckResetPlants(t *testing.T) {
	for p := range 256 {
		err := checkResetPlants([]uint8{200, uint8(p)})
		if p >= 1 && p <= 3 {
			wantError(t, err, fmt.Sprintf("plant %d", p), "the reset value for plant numbers 1–3 is under review; not sent")
		} else if err != nil {
			t.Errorf("plant %d refused: %v", p, err)
		}
	}
	wantError(t, checkResetPlants([]uint8{1, 9, 3}), "plant 1", "plant 3")
}

func TestParseServerURL(t *testing.T) {
	for _, raw := range []string{
		"http://user:s3cret@scada.example:port/DA",
		"http://user:s3cret%zz@scada.example/DA",
		"http://us er:s3cret@scada.example/DA",
		"user:s3cret@scada.example/DA\x7f",
		":s3cret",
	} {
		_, err := parseServerURL(raw)
		wantError(t, err, "OPC_URL")
		if err != nil && (strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "user")) {
			t.Errorf("the error shows the credentials: %v", err)
		}
	}
	if u, err := parseServerURL("http://scada.example:8080/DA"); err != nil || u.Host != "scada.example:8080" {
		t.Errorf("a valid address is refused: %v, %v", u, err)
	}
}
