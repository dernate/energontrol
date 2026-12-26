package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dernate/energontrol/v2"
)

// fakePlant is plant 4 as a cleanup sees it. States are served in order and the
// last one repeats; every call is recorded, consecutive equal ones as "x3".
type fakePlant struct {
	t      *testing.T
	clock  time.Time
	ctrl   []energontrol.PlantState
	starts []command

	calls []string
	last  string
	count int
}

func (f *fakePlant) record(call string) {
	if call == f.last {
		f.count++
		f.calls[len(f.calls)-1] = fmt.Sprintf("%s x%d", call, f.count)
		return
	}
	f.last, f.count = call, 1
	f.calls = append(f.calls, call)
}

// next serves the first element and keeps the last one.
func next[T any](queue *[]T) T {
	v := (*queue)[0]
	if len(*queue) > 1 {
		*queue = (*queue)[1:]
	}
	return v
}

func (f *fakePlant) ctrlState(context.Context, uint8) energontrol.PlantState {
	s := next(&f.ctrl)
	if s.Err != nil {
		f.record("read error")
	} else {
		f.record("read " + s.Ctrl.String())
	}
	return s
}

func (f *fakePlant) start(_ context.Context, plant uint8) command {
	f.record("START")
	if plant != 4 {
		f.t.Errorf("plant %d was started", plant)
	}
	if len(f.starts) == 0 {
		f.t.Error("a start was sent that this scenario does not allow")
		return command{attempted: true}
	}
	c := f.starts[0]
	f.starts = f.starts[1:]
	return c
}

func (f *fakePlant) sleep(ctx context.Context, d time.Duration) error {
	f.clock = f.clock.Add(d)
	return ctx.Err()
}

func (f *fakePlant) now() time.Time { return f.clock }

func (f *fakePlant) wantCalls(want ...string) {
	f.t.Helper()
	if !slices.Equal(f.calls, want) {
		f.t.Errorf("sequence of operations:\n got %q\nwant %q", f.calls, want)
	}
}

func sent(r energontrol.PlantResult) command {
	return command{attempted: true, results: energontrol.Results{r}}
}

func failedWith(errs ...error) energontrol.PlantResult {
	return energontrol.PlantResult{PlantNo: 4, Outcome: energontrol.OutcomeFailed, Err: errors.Join(errs...)}
}

func reads(values ...energontrol.CtrlValue) []energontrol.PlantState {
	out := make([]energontrol.PlantState, 0, len(values))
	for _, v := range values {
		out = append(out, energontrol.PlantState{PlantNo: 4, Ctrl: v})
	}
	return out
}

const (
	running = energontrol.CtrlStart
	stop90  = energontrol.CtrlStop90
)

// startFailures are the ways the test's own start can fail. None of them allows
// a second one.
var startFailures = map[string]error{
	"session id mismatch": energontrol.ErrSessionIDMismatch,
	"occupied":            energontrol.ErrSessionOccupied,
	"occupied after the reservation": &energontrol.SessionStateError{PlantNo: 4,
		Want: energontrol.SessionReserved, Got: energontrol.SessionOccupied},
	"blocked":             energontrol.ErrSessionBlocked,
	"held by Enercon":     energontrol.ErrPlantUnderEnerconControl,
	"communication error": energontrol.ErrPlantCommunication,
	"session value":       energontrol.ErrSessionValue,
	"parameter refused":   energontrol.ErrParameterNotAccepted,
	"transport":           io.ErrUnexpectedEOF,
	"timeout":             context.DeadlineExceeded,
	"cancelled":           context.Canceled,
	"access denied":       energontrol.ErrAccessDenied,
	"user id":             energontrol.ErrIncorrectUserID,
	"rights":              energontrol.ErrInsufficientRights,
	"uncertain":           energontrol.ErrOutcomeUncertain,
	"left open":           energontrol.ErrSessionLeftOpen,
	"expired":             energontrol.ErrSessionExpired,
	"unverified":          energontrol.ErrSessionUnverified,
	"public key":          energontrol.ErrPublicKey,
	"server not running":  energontrol.ErrServerNotRunning,
	"bad quality":         energontrol.ErrBadQuality,
	"unclassified":        errors.New("something new"),
}

func TestCleanUpStopNeverRepeatsAStart(t *testing.T) {
	check := func(t *testing.T, start command, headline string) {
		t.Helper()
		f := &fakePlant{t: t, ctrl: reads(stop90)}
		_, err := cleanUpStop(t.Context(), f, 4, sent(resCommanded), start)
		f.wantCalls("read Stop90 x46")
		wantError(t, err, headline, "Stop90", "46 read(s) over 1m30s")
	}
	for name, cause := range startFailures {
		t.Run(name, func(t *testing.T) {
			check(t, sent(failedWith(cause)), "PLANT 4 REPORTS STOPPED BUT MAY STILL START")
		})
		t.Run(name+", whole call", func(t *testing.T) {
			check(t, command{attempted: true, err: cause}, "PLANT 4 REPORTS STOPPED BUT MAY STILL START")
		})
	}
	t.Run("no result", func(t *testing.T) {
		check(t, command{attempted: true}, "PLANT 4 REPORTS STOPPED BUT MAY STILL START")
	})
	t.Run("confirmed but not visible", func(t *testing.T) {
		check(t, sent(resCommanded), "PLANT 4 REPORTS STOPPED BUT MAY STILL START: a start was confirmed")
	})
	// These wrote nothing, so no start is pending. That is no reason to send one.
	t.Run("session not free", func(t *testing.T) {
		check(t, sent(notFree(energontrol.SessionWaitEnd)),
			"PLANT 4 LEFT STOPPED: it reports Stop90; the start was not sent: the plant's session was not free")
	})
	t.Run("session not free, whole call", func(t *testing.T) {
		check(t, command{attempted: true, err: notFree(energontrol.SessionWaitEnd).Err},
			"PLANT 4 REPORTS STOPPED BUT MAY STILL START")
	})
	t.Run("session not free, but uncertain", func(t *testing.T) {
		check(t, sent(failedWith(notFree(energontrol.SessionWaitEnd).Err, energontrol.ErrOutcomeUncertain)),
			"PLANT 4 REPORTS STOPPED BUT MAY STILL START")
	})
	t.Run("already running then", func(t *testing.T) {
		check(t, sent(resAlready), "PLANT 4 LEFT STOPPED")
	})
	t.Run("refused", func(t *testing.T) {
		check(t, sent(resRefused), "PLANT 4 LEFT STOPPED")
	})
}

func TestCleanUpStop(t *testing.T) {
	readErr := energontrol.PlantState{PlantNo: 4, Err: energontrol.ErrBadQuality}
	var none command

	for _, tc := range []struct {
		name        string
		stop, start command
		ctrl        []energontrol.PlantState
		starts      []command
		calls       []string
		note        string   // set: no problem
		problem     []string // set: the error
	}{
		{name: "stopped by the test", stop: sent(resCommanded), ctrl: reads(stop90, running),
			starts: []command{sent(resCommanded)},
			calls:  []string{"read Stop90", "START", "read Start"},
			note:   "started again by this test"},
		{name: "waits until the stop shows", stop: sent(resCommanded),
			ctrl:   reads(running, running, running, stop90, stop90, running),
			starts: []command{sent(resCommanded)},
			calls:  []string{"read Start x3", "read Stop90", "START", "read Stop90", "read Start"},
			note:   "started again by this test"},
		{name: "waits through unreadable states", stop: sent(resCommanded),
			ctrl:   append([]energontrol.PlantState{readErr}, reads(energontrol.CtrlCommError, stop90, running)...),
			starts: []command{sent(resCommanded)},
			calls:  []string{"read error", "read CommunicationError", "read Stop90", "START", "read Start"},
			note:   "started again by this test"},
		{name: "the stop never shows", stop: sent(resCommanded), ctrl: reads(running),
			calls:   []string{"read Start x46"},
			problem: []string{"PLANT 4 REPORTS RUNNING BUT MAY STILL STOP", "observed Start in 46 read(s) over 1m30s"}},
		{name: "another stop shows", stop: sent(resCommanded), ctrl: reads(running, energontrol.CtrlStopIceDetection),
			calls: []string{"read Start", "read StopIceDetection"},
			problem: []string{"PLANT 4 LEFT STOPPED", "not the stop this test commanded",
				"observed Start -> StopIceDetection in 2 read(s) over 2s"}},
		{name: "taken over by Enercon", stop: sent(resCommanded), ctrl: reads(energontrol.CtrlStopEnercon),
			calls: []string{"read StopEnercon"}, problem: []string{"PLANT 4 LEFT STOPPED", "StopEnercon"}},
		{name: "stays unreadable", stop: sent(resCommanded), ctrl: []energontrol.PlantState{readErr},
			calls: []string{"read error x46"}, problem: []string{"PLANT 4 STATE UNKNOWN", "quality"}},
		{name: "stays in communication error", stop: sent(resCommanded), ctrl: reads(energontrol.CtrlCommError),
			calls: []string{"read CommunicationError x46"}, problem: []string{"PLANT 4 STATE UNKNOWN", "CommunicationError"}},

		{name: "the cleanup's start is not confirmed", stop: sent(resCommanded), ctrl: reads(stop90),
			starts:  []command{sent(resUncertain)},
			calls:   []string{"read Stop90", "START", "read Stop90 x46"},
			problem: []string{"PLANT 4 REPORTS STOPPED BUT MAY STILL START", uncertainText}},
		{name: "the cleanup's start is not visible", stop: sent(resCommanded), ctrl: reads(stop90),
			starts:  []command{sent(resCommanded)},
			calls:   []string{"read Stop90", "START", "read Stop90 x46"},
			problem: []string{"PLANT 4 REPORTS STOPPED BUT MAY STILL START", "a start was confirmed"}},
		{name: "the cleanup's start fails, the plant runs", stop: sent(resCommanded), ctrl: reads(stop90, running),
			starts:  []command{sent(resFailed)},
			calls:   []string{"read Stop90", "START", "read Start"},
			problem: []string{"PLANT 4 REPORTS RUNNING, BUT NOT BY A CONFIRMED START", "occupied"}},
		{name: "the cleanup's start is refused", stop: sent(resCommanded),
			ctrl:    reads(stop90, energontrol.CtrlStopEnercon),
			starts:  []command{sent(resRefused)},
			calls:   []string{"read Stop90", "START", "read StopEnercon x46"},
			problem: []string{"PLANT 4 LEFT STOPPED", "wrote nothing", "higher rights"}},
		{name: "somebody else started it first", stop: sent(resCommanded), ctrl: reads(stop90, running),
			starts: []command{sent(resAlready)},
			calls:  []string{"read Stop90", "START", "read Start"},
			note:   "somebody else started it"},

		{name: "the test itself succeeded", stop: sent(resCommanded), start: sent(resCommanded), ctrl: reads(running),
			calls: []string{"read Start"}, note: "started again by this test"},
		{name: "the start shows late", stop: sent(resCommanded), start: sent(resCommanded), ctrl: reads(stop90, running),
			calls: []string{"read Stop90", "read Start"}, note: "started again by this test"},
		{name: "the start found it running", stop: sent(resCommanded), start: sent(resAlready), ctrl: reads(running),
			calls: []string{"read Start"}, note: "wrote nothing, so somebody else started it"},
		{name: "the start was uncertain, it runs", stop: sent(resCommanded), start: sent(resUncertain),
			ctrl: reads(running), calls: []string{"read Start"},
			problem: []string{"PLANT 4 REPORTS RUNNING, BUT NOT BY A CONFIRMED START", uncertainText}},

		{name: "never commanded, running", ctrl: reads(running), calls: []string{"read Start"}, note: "running as found"},
		{name: "never commanded, stopped", ctrl: reads(stop90), calls: []string{"read Stop90"},
			problem: []string{"PLANT 4 LEFT STOPPED", "never sent"}},
		{name: "stop refused, running", stop: sent(resRefused), ctrl: reads(running),
			calls: []string{"read Start"}, note: "running as found"},
		{name: "stop refused, stopped", stop: sent(resRefused), ctrl: reads(energontrol.CtrlStopEnercon),
			calls: []string{"read StopEnercon"}, problem: []string{"PLANT 4 LEFT STOPPED", "higher rights"}},
		{name: "stopped by somebody else first", stop: sent(resAlready), ctrl: reads(stop90),
			calls: []string{"read Stop90"}, problem: []string{"PLANT 4 LEFT STOPPED", "did not stop it"}},
		{name: "stop not sent, session not free, running", stop: sent(notFree(energontrol.SessionOccupied)),
			ctrl: reads(running), calls: []string{"read Start"}, note: "running as found"},
		{name: "stop not sent, session not free, stopped", stop: sent(notFree(energontrol.SessionOccupied)),
			ctrl: reads(stop90), calls: []string{"read Stop90"},
			problem: []string{"PLANT 4 LEFT STOPPED", "did not stop it", "session was not free"}},
		{name: "stop failed, running", stop: sent(resFailed), ctrl: reads(running),
			calls: []string{"read Start"}, problem: []string{"PLANT 4 REPORTS RUNNING BUT MAY STILL STOP", "occupied"}},
		{name: "stop failed, stopped", stop: sent(resFailed), ctrl: reads(stop90),
			calls: []string{"read Stop90"}, problem: []string{"PLANT 4 LEFT STOPPED", "somebody else's"}},
		{name: "stop uncertain, stopped", stop: sent(resUncertain), ctrl: reads(stop90),
			calls: []string{"read Stop90"}, problem: []string{"PLANT 4 LEFT STOPPED", uncertainText}},
		{name: "stop left open, running", stop: sent(resLeftOpen), ctrl: reads(running),
			calls: []string{"read Start"}, problem: []string{"MAY STILL STOP", uncertainText}},
		{name: "stop call failed", stop: command{attempted: true, err: io.ErrUnexpectedEOF}, ctrl: reads(stop90),
			calls: []string{"read Stop90"}, problem: []string{"PLANT 4 LEFT STOPPED", "unexpected EOF"}},
		{name: "a momentary read error", start: none, ctrl: append([]energontrol.PlantState{readErr}, reads(running)...),
			calls: []string{"read error", "read Start"}, note: "running as found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakePlant{t: t, ctrl: tc.ctrl, starts: tc.starts}
			note, err := cleanUpStop(t.Context(), f, 4, tc.stop, tc.start)
			f.wantCalls(tc.calls...)
			if len(f.starts) != 0 {
				t.Errorf("%d start(s) were expected and not sent", len(f.starts))
			}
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

// A context that is done ends the wait; it does not turn into permission.
func TestCleanUpStopHonoursTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := &fakePlant{t: t, ctrl: reads(running)}
	_, err := cleanUpStop(ctx, f, 4, sent(resCommanded), command{})
	f.wantCalls("read Start")
	wantError(t, err, "MAY STILL STOP", "1 read(s)")
}

// Every combination that is not the one allowed one is refused.
func TestMayStart(t *testing.T) {
	for stop := fateUnconfirmed; stop <= fateConfirmed; stop++ {
		for start := fateUnconfirmed; start <= fateConfirmed; start++ {
			for v := energontrol.CtrlValue(0); v <= 256; v++ {
				want := stop == fateConfirmed && start == fateNotSent && v == stop90
				if got := mayStart(stop, start, energontrol.PlantState{PlantNo: 4, Ctrl: v}); got != want {
					t.Errorf("mayStart(%d, %d, %s) = %t", stop, start, v, got)
				}
			}
		}
	}
	if mayStart(fateConfirmed, fateNotSent,
		energontrol.PlantState{PlantNo: 4, Ctrl: stop90, Err: energontrol.ErrStaleValue}) {
		t.Error("a plant whose state could not be read may be started")
	}
}

func TestSummaryLine(t *testing.T) {
	if got := summaryLine("stop", 4, "fine", nil); got != "LIVE-SUMMARY stop plant 4: ok: fine" {
		t.Errorf("got %q", got)
	}
	got := summaryLine("stop", 4, "", errors.Join(errors.New("one"), errors.New("two")))
	if got != "LIVE-SUMMARY stop plant 4: CHECK THIS PLANT: one two" {
		t.Errorf("got %q", got)
	}
}
