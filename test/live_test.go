//go:build opc_integration

// These tests send real control commands to real wind turbines. They are behind
// a build tag and an explicit environment guard, because in v1 they ran on a
// plain `go test ./...` — a CI job, or the "run all tests" button of an IDE, was
// enough to start, stop and reset turbines with hard-coded plant numbers.
//
// To run them:
//
//	export OPC_URL=http://scada.example:8080/DA
//	export USERID=1234
//	export PARKNO=5678                       # the park these tests may command
//	export ENERGONTROL_TEST_PLANTS=2,4       # the plants these tests may command
//	export ENERGONTROL_ALLOW_LIVE_CONTROL=yes-i-know
//	go test -tags opc_integration -run TestLive -v ./...
//
// Every test verifies the park number before it sends anything, so a set of
// credentials pointed at the wrong park stops the run instead of commanding
// somebody else's turbines. Then it verifies that every selected plant is
// running, and fails without sending anything if one is not.
//
// Watch the end of the output: a plant a test could not put back the way it was
// found is reported in capitals, as "PLANT 4 LEFT STOPPED" for example. The
// cleanup does not run if the test process is killed, by Ctrl-C or by the
// -timeout of go test, so check the plants yourself in that case.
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
	"net/url"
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
	rawURL := os.Getenv("OPC_URL")
	if rawURL == "" {
		t.Skip("OPC_URL is not set")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("OPC_URL: %v", err)
	}
	server := &gopcxmlda.Server{Url: parsed, LocaleID: "en-us", Timeout: 10 * time.Second}

	env := liveEnv{
		client: energontrol.New(opcxmlda.New(server),
			energontrol.WithLogger(testLogger(t)),
			energontrol.WithMaxStateAge(60*time.Second)),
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
	if err := checkCtrlStates(env.plants, states, energontrol.CtrlStart); err != nil {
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
	requireRunning(t, env)

	var stopped, started energontrol.Results
	t.Cleanup(func() {
		// Every plant was found running. Start those this test stopped and did
		// not start again, and report every plant that cannot be accounted for.
		for _, p := range env.plants {
			restart(t, env, p, stopped, started)
		}
	})

	stopped, err := env.client.Stop(ctx, env.userID, true, true, env.plants...)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	logResults(t, "stop", stopped)
	// Every plant was running a moment ago, so one that is already stopped was
	// stopped by somebody else and is not this test's to start again.
	if err := checkResults(env.plants, stopped, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every plant was stopped by this test:\n%v", err)
	}
	// Nothing is started unless every plant reports exactly the stop commanded
	// here: any other state is somebody else's, or not known.
	if err := waitCtrlState(t, env, energontrol.CtrlStop90, env.plants...); err != nil {
		t.Fatalf("not every plant reports the stop:\n%v", err)
	}

	started, err = env.client.Start(ctx, env.userID, env.plants...)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	logResults(t, "start", started)
	if err := checkResults(env.plants, started, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every plant was started by this test:\n%v", err)
	}
	if err := waitCtrlState(t, env, energontrol.CtrlStart, env.plants...); err != nil {
		t.Fatalf("not every plant reports the start:\n%v", err)
	}
}

// restart puts one plant that TestLiveStopThenStart found running back into
// operation if that test stopped it. Whatever it cannot restore fails the test
// with a message naming the plant and the state it is left in.
func restart(t *testing.T, env liveEnv, plant uint8, stopped, started energontrol.Results) {
	t.Helper()
	now := energontrol.PlantState{PlantNo: plant}
	now.Err = eventually(t, func() error {
		states, err := env.client.PlantCtrlState(context.Background(), plant)
		if err != nil {
			return err
		}
		s, ok := states.Get(plant)
		if !ok {
			return energontrol.ErrItemMissing
		}
		now.Ctrl = s.Ctrl
		return s.Err
	})
	start, err := decideRestart(plant, stopped, started, now)
	if err != nil {
		t.Error(err)
	}
	if !start {
		return
	}
	res, err := env.client.Start(context.Background(), env.userID, plant)
	if err == nil {
		logResults(t, "cleanup start", res)
		err = checkResults([]uint8{plant}, res, energontrol.OutcomeCommanded, energontrol.OutcomeAlreadyInState)
	}
	if err == nil {
		err = waitCtrlState(t, env, energontrol.CtrlStart, plant)
	}
	if err != nil {
		t.Errorf("PLANT %d LEFT STOPPED: this test stopped it and could not start it again: %v", plant, err)
	}
}

func TestLiveRbhCycle(t *testing.T) {
	env := requireLive(t, true)
	ctx := context.Background()

	requireRunning(t, env)
	before, err := env.client.PlantRbhState(ctx, env.plants...)
	if err != nil {
		t.Fatalf("reading the heating state: %v — no command was sent", err)
	}
	for _, s := range before {
		t.Logf("heating before: %s", s)
	}
	restore, err := checkHeatingBaseline(env.plants, before)
	if err != nil {
		t.Fatalf("this test only commands a heating it can restore — no command was sent:\n%v", err)
	}

	var on energontrol.Results
	t.Cleanup(func() {
		for _, p := range env.plants {
			restoreHeating(t, env, p, on, restore[p])
		}
	})
	on, err = env.client.RbhOn(ctx, env.userID, env.plants...)
	if err != nil {
		t.Fatalf("RbhOn: %v", err)
	}
	logResults(t, "rbh on", on)
	if err := checkResults(env.plants, on, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every heating was switched on by this test:\n%v", err)
	}
	if err := waitHeating(t, env, energontrol.RbhSetManualOn, env.plants...); err != nil {
		t.Fatalf("not every plant reports the heating as switched on:\n%v", err)
	}
}

// restoreHeating writes back the heating setting TestLiveRbhCycle found on one
// plant, if that test changed it. Whatever it cannot restore fails the test with
// a message naming the plant.
func restoreHeating(t *testing.T, env liveEnv, plant uint8, on energontrol.Results, want energontrol.RbhValue) {
	t.Helper()
	restore, err := decideHeatingRestore(plant, on)
	if err != nil {
		t.Error(err)
	}
	if !restore {
		return
	}
	res, err := env.client.SetRbh(context.Background(), env.userID, want, plant)
	if err == nil {
		logResults(t, "cleanup rbh", res)
		// "Already in state" is not enough here. The heating was switched on, so
		// a plant that reports the old setting either lags behind, and heats once
		// it has caught up, or was changed by somebody else.
		err = checkResults([]uint8{plant}, res, energontrol.OutcomeCommanded)
	}
	if err == nil {
		err = waitHeating(t, env, want, plant)
	}
	if err != nil {
		t.Errorf("HEATING OF PLANT %d NOT RESTORED: it was set to %s before this test: %v", plant, want, err)
	}
}

func TestLiveReset(t *testing.T) {
	env := requireLive(t, true)
	requireRunning(t, env)
	res, err := env.client.Reset(context.Background(), env.userID, env.plants...)
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	logResults(t, "reset", res)
	if err := checkResults(env.plants, res, energontrol.OutcomeCommanded); err != nil {
		t.Fatalf("not every plant was reset:\n%v", err)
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

// waitHeating is waitCtrlState for the heating.
func waitHeating(t *testing.T, env liveEnv, want energontrol.RbhValue, plants ...uint8) error {
	t.Helper()
	return eventually(t, func() error {
		states, err := env.client.PlantRbhState(context.Background(), plants...)
		if err != nil {
			return err
		}
		return checkHeating(plants, states, want)
	})
}

// eventually repeats a check, which must only read, until it succeeds. It
// returns the last error if that does not happen in time.
func eventually(t *testing.T, check func() error) error {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := check()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		t.Logf("waiting: %v", err)
		time.Sleep(2 * time.Second)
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
