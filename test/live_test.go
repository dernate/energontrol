//go:build opc_integration

// These tests send real control commands to real wind turbines. They are behind
// a build tag and an explicit environment guard, because in v1 they ran on a
// plain `go test ./...` — a CI job, or the "run all tests" button of an IDE, was
// enough to start, stop and reset turbines with hard-coded plant numbers.
//
// Before a run, make sure of all of this. The suite cannot check any of it:
//
//   - Nobody else commands the plant during the run, neither another client nor
//     a person. The suite cannot tell somebody else's stop from its own, and
//     would start the plant again.
//   - Nobody is in or at the turbine.
//   - The plant has no fault and no local stop. That the control state reads
//     "running", which is all the suite looks at, does not prove it.
//   - The clocks of this machine and of the server agree; see below.
//
// Command one plant and run one test at a time, with somebody ready to operate
// that plant by hand:
//
//	export OPC_URL=http://scada.example:8080/DA
//	export USERID=1234
//	export PARKNO=5678                       # the park these tests may command
//	export ENERGONTROL_TEST_PLANTS=4         # the plant this test may command
//	export ENERGONTROL_ALLOW_LIVE_CONTROL=yes-i-know
//	go test -tags opc_integration -run '^TestLiveRbhCycle$' -v -count=1 -timeout 60m ./test
//
// The tests that command something are TestLiveStopThenStart, TestLiveRbhCycle
// and TestLiveReset. The reset test currently refuses plant numbers 1 to 3. That
// is an interim restriction.
//
// Expect TestLiveStopThenStart to leave the plant stopped on a server that keeps
// a plant's session closed for a while after a stop. The start it sends right
// after the stop is then not accepted, the test fails, and its cleanup does not
// send a second one. Start the plant by hand once you have checked it.
//
// -count=1 is not optional: without it go test may answer a repeated run from
// its cache, printing the old PASS without having sent or read anything.
//
// -timeout has to cover the cleanup as well. If it runs out, the process is
// killed and the plant stays as it is at that moment. A test that could run into
// it therefore sends nothing and prints the value your selection needs. 60m is
// enough for one plant and one test.
//
// A commanding test treats a state that is more than 10 seconds old as
// unreadable, and sends nothing on the strength of it. It can only tell the age
// by comparing the server's clock with the one of this machine. If the server's
// clock is behind, states look too old and the test refuses to command the
// plant. If it is ahead, older states get through unnoticed: five minutes ahead
// means that a state may be five minutes old. Compare the two clocks before
// every commanding run.
//
// Every test verifies the park number before it sends anything, so a set of
// credentials pointed at the wrong park stops the run instead of commanding
// somebody else's turbines. Then it verifies that every selected plant is
// running, and fails without sending anything if one is not. Once a commanding
// test has failed, the same run commands nothing more, except for that test's own
// cleanup.
//
// Every commanding test that got as far as sending something ends with one line
// per plant that contains "LIVE-SUMMARY". Look for these lines, whether the
// test passed or not. "CHECK THIS PLANT" in one of them means that the plant is
// not known to be the way it was found. "LEFT STOPPED" means that this suite has
// no start pending for it; a plant that "MAY STILL START" can start at any
// moment. Somebody else can start either of them at any time.
//
// If there is no such line although something was sent, the process was killed,
// with Ctrl-C for example, and nothing was cleaned up. Check the plant yourself.
//
// The suite lives in a package of its own, which has two consequences worth
// having. Tests that move real machinery are physically separated from the ones
// that do not. And only the exported API is reachable from here, so the suite
// doubles as a standing check that what the library exports is enough to run a
// park with — the same question doc_test.go asks against a fake, asked against
// real turbines.

package live

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dernate/energontrol/v2"
	"github.com/dernate/energontrol/v2/opcxmlda"
	"github.com/dernate/gopcxmlda"
	"github.com/joho/godotenv"
)

type liveEnv struct {
	client *energontrol.Client
	server *gopcxmlda.Server
	userID uint64
	parkNo uint64
	plants []uint8
}

// earlierFailure stops the run from commanding anything after a commanding test
// has failed, in its body or in its cleanup.
var earlierFailure failureLatch

// requireLive builds the live client, or skips the test.
//
// A commanding test without a usable USERID and PARKNO fails instead of
// skipping: whoever set the environment guard meant to command turbines, and
// has to say as whom and in which park.
func requireLive(t *testing.T, commanding bool) liveEnv {
	t.Helper()
	_ = godotenv.Load()

	if commanding && os.Getenv("ENERGONTROL_ALLOW_LIVE_CONTROL") != "yes-i-know" {
		t.Skip("live control commands require ENERGONTROL_ALLOW_LIVE_CONTROL=yes-i-know")
	}
	if commanding {
		if err := earlierFailure.check(); err != nil {
			t.Fatal(err)
		}
		// Registered before any other cleanup of the test, so it runs last and
		// sees what the others reported.
		t.Cleanup(func() { earlierFailure.record(t.Name(), t.Failed()) })
	}
	rawURL := os.Getenv("OPC_URL")
	if rawURL == "" {
		t.Skip("OPC_URL is not set")
	}
	parsed, err := parseServerURL(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	server := &gopcxmlda.Server{Url: parsed, LocaleID: "en-us", Timeout: requestTime}

	env := liveEnv{
		client: energontrol.New(opcxmlda.New(server),
			energontrol.WithLogger(testLogger(t)),
			energontrol.WithSessionPolling(sessionInterval, sessionPoll),
			energontrol.WithSessionLifetime(sessionLifetime),
			energontrol.WithMaxStateAge(stateAge(commanding))),
		server: server,
	}
	if commanding {
		// Both are checked before the first request: a command must never go out
		// under user id 0, or be cleared by a park number nobody named.
		if env.userID, err = parseUserID(os.Getenv("USERID")); err != nil {
			t.Fatal(err)
		}
		if env.parkNo, err = parseParkNo(os.Getenv("PARKNO")); err != nil {
			t.Fatal(err)
		}
	} else {
		if v := os.Getenv("USERID"); v != "" {
			if env.userID, err = strconv.ParseUint(v, 10, 64); err != nil {
				t.Fatalf("USERID: %v", err)
			}
		}
		if v := os.Getenv("PARKNO"); v != "" {
			if env.parkNo, err = strconv.ParseUint(v, 10, 64); err != nil {
				t.Fatalf("PARKNO: %v", err)
			}
		}
	}
	for field := range strings.SplitSeq(os.Getenv("ENERGONTROL_TEST_PLANTS"), ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		n, err := strconv.ParseUint(field, 10, 8)
		if err != nil {
			t.Fatalf("ENERGONTROL_TEST_PLANTS: %v", err)
		}
		env.plants = append(env.plants, uint8(n))
	}
	if commanding {
		if len(env.plants) == 0 {
			t.Skip("ENERGONTROL_TEST_PLANTS must name the plants these tests may command")
		}
		// Never command a park other than the one the operator named.
		match, err := env.client.ParkNoMatch(context.Background(), env.parkNo, true)
		if err != nil {
			t.Fatalf("verifying the park number: %v", err)
		}
		if !match {
			t.Fatalf("the server does not serve park %d — refusing to send commands", env.parkNo)
		}
	}
	return env
}

// requireTime fails the test if go test could kill the process before the test
// has cleaned up.
func requireTime(t *testing.T, env liveEnv, budget func(plants int) time.Duration) {
	t.Helper()
	deadline, ok := t.Deadline()
	if err := checkTime(deadline, ok, time.Now(), budget(len(env.plants)), len(env.plants)); err != nil {
		t.Fatalf("no command was sent: %v", err)
	}
}

// send runs one command with a bound of its own, so that it cannot use up the
// time budgeted for the cleanup.
func send(ctx context.Context, f func(context.Context) (energontrol.Results, error)) command {
	ctx, cancel := context.WithTimeout(ctx, commandLimit)
	defer cancel()
	res, err := f(ctx)
	return command{attempted: true, results: res, err: err}
}

// requireRunning fails the test unless every selected plant is running. Every
// commanding test calls it before its first command.
//
// A plant that is stopped may be stopped for ice, for species protection or
// because somebody is working on it. Stopping it again would lose that reason,
// and starting, heating or resetting it would be worse.
func requireRunning(t *testing.T, env liveEnv) {
	t.Helper()
	states, err := env.client.PlantCtrlState(context.Background(), env.plants...)
	if err != nil {
		t.Fatalf("reading the state before the test: %v — no command was sent", err)
	}
	for _, s := range states {
		t.Logf("before the test: %s", s)
	}
	if err := checkCtrlStates(env.plants, states, running); err != nil {
		t.Fatalf("these tests only command plants that are running — no command was sent:\n%v", err)
	}
}

func TestLiveServerAvailable(t *testing.T) {
	env := requireLive(t, false)
	if err := env.client.ServerAvailable(context.Background()); err != nil {
		t.Fatalf("ServerAvailable: %v", err)
	}
}

func TestLiveTurbines(t *testing.T) {
	env := requireLive(t, false)
	info, err := env.client.Turbines(context.Background())
	if err != nil {
		t.Fatalf("Turbines: %v", err)
	}
	t.Logf("park %d, %d plants", info.ParkNo, len(info.PlantNo))
	for _, p := range info.PlantNo {
		t.Logf("plant %3d: ctrl=%t rbh=%t reset=%t para=%t icedet=%t",
			p, info.Ctrl[p], info.Rbh[p], info.Reset[p], info.Para[p], info.IceDet[p])
	}
}

func TestLivePlantState(t *testing.T) {
	env := requireLive(t, false)
	if len(env.plants) == 0 {
		t.Skip("ENERGONTROL_TEST_PLANTS is not set")
	}
	ctx := context.Background()
	states, err := env.client.PlantCtrlState(ctx, env.plants...)
	if err != nil {
		t.Fatalf("PlantCtrlState: %v", err)
	}
	// A reading call reports one entry per plant and puts the reason in Err for
	// a plant whose state could not be established. Ctrl is meaningless then.
	for _, s := range states {
		t.Logf("%s", s)
	}
	if err := states.Err(); err != nil {
		t.Errorf("some plant states could not be read: %v", err)
	}
	rbh, err := env.client.PlantRbhState(ctx, env.plants...)
	if err != nil {
		t.Fatalf("PlantRbhState: %v", err)
	}
	for _, s := range rbh {
		t.Logf("heating: %s", s)
	}
	if err := rbh.Err(); err != nil {
		t.Errorf("some heating states could not be read: %v", err)
	}
	ice, err := env.client.PlantIceDetState(ctx, env.plants...)
	if err != nil {
		t.Fatalf("PlantIceDetState: %v", err)
	}
	for _, s := range ice {
		t.Logf("ice detection: %s", s)
	}
	if err := ice.Err(); err != nil {
		t.Errorf("some ice detection states could not be read: %v", err)
	}
}

func TestLiveStopThenStart(t *testing.T) {
	env := requireLive(t, true)
	ctx := context.Background()
	requireTime(t, env, stopBudget)
	requireRunning(t, env)

	var stop, start command
	t.Cleanup(func() {
		// Every plant was found running. Start those this test stopped and never
		// tried to start again, and report every plant that is not running.
		for _, p := range env.plants {
			note, err := cleanUpStop(context.Background(), liveOps{t, env}, p, stop, start)
			if err != nil {
				t.Error(err)
			}
			t.Log(summaryLine("stop", p, note, err))
		}
	})

	stop.attempted = true
	stop = send(ctx, func(ctx context.Context) (energontrol.Results, error) {
		return env.client.Stop(ctx, env.userID, true, true, env.plants...)
	})
	if stop.err != nil {
		t.Fatalf("Stop: %v", stop.err)
	}
	logResults(t, "stop", stop.results)
	// Every plant was running a moment ago, so one that is already stopped was
	// stopped by somebody else and is not this test's to start again.
	if err := checkResults(env.plants, stop.results, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every plant was stopped by this test:\n%v", err)
	}
	// Nothing is started unless every plant reports exactly the stop commanded
	// here: any other state is somebody else's, or not known.
	if err := waitCtrlState(t, env, stop90, env.plants...); err != nil {
		t.Fatalf("not every plant reports the stop:\n%v", err)
	}

	start.attempted = true
	start = send(ctx, func(ctx context.Context) (energontrol.Results, error) {
		return env.client.Start(ctx, env.userID, env.plants...)
	})
	if start.err != nil {
		t.Fatalf("Start: %v", start.err)
	}
	logResults(t, "start", start.results)
	if err := checkResults(env.plants, start.results, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every plant was started by this test:\n%v", err)
	}
	if err := waitCtrlState(t, env, running, env.plants...); err != nil {
		t.Fatalf("not every plant reports the start:\n%v", err)
	}
}

// liveOps is turbineOps, heatingOps and resetOps against the real park.
type liveOps struct {
	t   *testing.T
	env liveEnv
}

func (o liveOps) ctrlState(ctx context.Context, plant uint8) energontrol.PlantState {
	states, err := o.env.client.PlantCtrlState(ctx, plant)
	if err != nil {
		return energontrol.PlantState{PlantNo: plant, Err: err}
	}
	s, ok := states.Get(plant)
	if !ok {
		return energontrol.PlantState{PlantNo: plant, Err: energontrol.ErrItemMissing}
	}
	return s
}

func (o liveOps) start(ctx context.Context, plant uint8) command {
	c := send(ctx, func(ctx context.Context) (energontrol.Results, error) {
		return o.env.client.Start(ctx, o.env.userID, plant)
	})
	logResults(o.t, "cleanup start", c.results)
	return c
}

func (o liveOps) heatingState(ctx context.Context, plant uint8) energontrol.RbhState {
	states, err := o.env.client.PlantRbhState(ctx, plant)
	if err != nil {
		return energontrol.RbhState{PlantNo: plant, Err: err}
	}
	s, ok := states.Get(plant)
	if !ok {
		return energontrol.RbhState{PlantNo: plant, Err: energontrol.ErrItemMissing}
	}
	return s
}

func (o liveOps) setHeating(ctx context.Context, plant uint8, value energontrol.RbhValue) command {
	c := send(ctx, func(ctx context.Context) (energontrol.Results, error) {
		return o.env.client.SetRbh(ctx, o.env.userID, value, plant)
	})
	logResults(o.t, "cleanup heating", c.results)
	return c
}

func (liveOps) sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (liveOps) now() time.Time { return time.Now() }

func TestLiveRbhCycle(t *testing.T) {
	env := requireLive(t, true)
	ctx := context.Background()
	requireTime(t, env, heatingBudget)
	requireRunning(t, env)
	before, err := env.client.PlantRbhState(ctx, env.plants...)
	if err != nil {
		t.Fatalf("reading the heating state: %v — no command was sent", err)
	}
	for _, s := range before {
		t.Logf("heating before: %s", s)
	}
	found, err := checkHeatingBaseline(env.plants, before)
	if err != nil {
		t.Fatalf("this test only commands a heating it can restore — no command was sent:\n%v", err)
	}

	var on command
	sawOn := make(map[uint8]bool, len(env.plants))
	t.Cleanup(func() {
		for _, p := range env.plants {
			note, err := cleanUpHeating(context.Background(), liveOps{t, env}, p, on, sawOn[p], found[p])
			if err != nil {
				t.Error(err)
			}
			t.Log(summaryLine("heating", p, note, err))
		}
	})
	on.attempted = true
	on = send(ctx, func(ctx context.Context) (energontrol.Results, error) {
		return env.client.RbhOn(ctx, env.userID, env.plants...)
	})
	if on.err != nil {
		t.Fatalf("RbhOn: %v", on.err)
	}
	logResults(t, "rbh on", on.results)
	if err := checkResults(env.plants, on.results, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every heating was switched on by this test:\n%v", err)
	}
	err = eventually(t, func() error {
		states, err := env.client.PlantRbhState(ctx, env.plants...)
		if err != nil {
			return err
		}
		return checkHeating(env.plants, states, func(plant uint8, status uint64) error {
			err := found[plant].switchedOn(status)
			sawOn[plant] = sawOn[plant] || err == nil
			return err
		})
	})
	if err != nil {
		t.Fatalf("not every plant reports the heating as switched on:\n%v", err)
	}
}

func TestLiveReset(t *testing.T) {
	env := requireLive(t, true)
	if err := checkResetPlants(env.plants); err != nil {
		t.Fatalf("no command was sent:\n%v", err)
	}
	requireTime(t, env, resetBudget)
	requireRunning(t, env)
	logBeforeReset(t, env)

	var reset command
	t.Cleanup(func() {
		for _, p := range env.plants {
			note, err := concludeReset(context.Background(), liveOps{t, env}, p, reset)
			if err != nil {
				t.Error(err)
			}
			t.Log(summaryLine("reset", p, note, err))
		}
	})
	reset.attempted = true
	reset = send(context.Background(), func(ctx context.Context) (energontrol.Results, error) {
		return env.client.Reset(ctx, env.userID, env.plants...)
	})
	if reset.err != nil {
		t.Fatalf("Reset: %v", reset.err)
	}
	logResults(t, "reset", reset.results)
	if err := checkResults(env.plants, reset.results, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every plant was reset:\n%v", err)
	}
}

// logBeforeReset records what the library can read about the plants before their
// faults are acknowledged, on top of the control state requireRunning has
// logged. It cannot read the faults themselves: the heating word has a fault
// bit, for the heating only. An unreadable state is logged and does not stop the
// test, which has established that every plant is running.
func logBeforeReset(t *testing.T, env liveEnv) {
	t.Helper()
	ctx := context.Background()
	rbh, err := env.client.PlantRbhState(ctx, env.plants...)
	if err != nil {
		t.Logf("before the reset: the heating could not be read: %v", err)
	}
	for _, s := range rbh {
		t.Logf("before the reset: heating: %s", s)
	}
	ice, err := env.client.PlantIceDetState(ctx, env.plants...)
	if err != nil {
		t.Logf("before the reset: the ice detection could not be read: %v", err)
	}
	for _, s := range ice {
		t.Logf("before the reset: ice detection: %s", s)
	}
}

func logResults(t *testing.T, what string, results energontrol.Results) {
	t.Helper()
	for _, r := range results {
		t.Logf("%s: %s", what, r)
	}
}

// waitCtrlState waits for the SCADA to reflect a commanded state.
//
// This is the monitoring loop the package documentation prescribes: reaching
// the end of a session is not evidence that the turbine moved, so the state has
// to be polled until it reports what was asked for.
func waitCtrlState(t *testing.T, env liveEnv, want energontrol.CtrlValue, plants ...uint8) error {
	t.Helper()
	return eventually(t, func() error {
		states, err := env.client.PlantCtrlState(context.Background(), plants...)
		if err != nil {
			return err
		}
		return checkCtrlStates(plants, states, want)
	})
}

// eventually repeats a check, which must only read, until it succeeds. It
// returns the last error if that does not happen in time.
func eventually(t *testing.T, check func() error) error {
	t.Helper()
	deadline := time.Now().Add(showTime)
	for {
		err := check()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		t.Logf("waiting: %v", err)
		time.Sleep(pollEvery)
	}
}

// testLogger routes the package's log output into the test log.
func testLogger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("%s", p)
	return len(p), nil
}
