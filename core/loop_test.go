package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// catch runs f and returns the LoopPanic it panicked with, nil for none.
func catch(t *testing.T, f func()) (p *LoopPanic) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			lp, ok := r.(*LoopPanic)
			require.True(t, ok, "a call re-raises a *LoopPanic, got %T", r)
			p = lp
		}
	}()
	f()
	return nil
}

// waitWake waits for l's wake.
func waitWake(t *testing.T, l *Loop) {
	t.Helper()
	select {
	case <-l.Wakes():
	case <-time.After(5 * time.Second):
		t.Fatal("no wake")
	}
}

// recordDeliveries replaces l's delivery with a recorder and returns a
// reader of what it delivered, in order (each read is a call).
func recordDeliveries(l *Loop) func() []any {
	var got []any
	l.do(func(*Model) { l.deliver = func(r any) { got = append(got, r) } })
	return func() []any {
		return get(l, func(*Model) []any { return append([]any(nil), got...) })
	}
}

// TestLoop_SerializesCalls: calls from many goroutines run one at a time
// on the loop. The race detector is the check that matters here.
func TestLoop_SerializesCalls(t *testing.T) {
	l := StartForTest(NewForTest(Options{}))
	t.Cleanup(l.Stop)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.do(func(m *Model) { m.program += "x" })
		}()
	}
	wg.Wait()
	assert.Len(t, get(l, func(m *Model) string { return m.program }), 50)
}

// TestLoop_RunsJobsAndDeliversTheirResults: a job runs off the loop (the
// call that queued it returns while it still runs), and its result is
// delivered on the loop, then a wake.
func TestLoop_RunsJobsAndDeliversTheirResults(t *testing.T) {
	l := startLoop(NewForTest(Options{}), false, 0)
	t.Cleanup(l.Stop)
	delivered := recordDeliveries(l)
	release := make(chan struct{})
	l.do(func(m *Model) { m.spawn(func() any { <-release; return "done" }) })
	assert.Empty(t, delivered(), "the call returned while its job still ran")
	close(release)
	waitWake(t, l)
	assert.Equal(t, []any{"done"}, delivered())
}

// TestLoop_WakesCoalesce: however many results land before the client
// drains, one wake waits.
func TestLoop_WakesCoalesce(t *testing.T) {
	l := startLoop(NewForTest(Options{}), false, 0)
	t.Cleanup(l.Stop)
	delivered := recordDeliveries(l)
	l.do(func(m *Model) {
		for i := 0; i < 3; i++ {
			m.spawn(func() any { return i })
		}
	})
	require.Eventually(t, func() bool { return len(delivered()) == 3 }, 5*time.Second, time.Millisecond)
	waitWake(t, l)
	select {
	case <-l.Wakes():
		t.Fatal("a second wake for one drain")
	default:
	}
}

// TestLoop_SyncReturnsEventsAndTheJobsRun: Sync returns the events, not
// the jobs, which went to the runner.
func TestLoop_SyncReturnsEventsAndTheJobsRun(t *testing.T) {
	l := StartForTest(NewForTest(Options{}))
	t.Cleanup(l.Stop)
	l.do(func(m *Model) {
		m.notifyInfo("hello")
		m.spawn(func() any { return nil })
	})
	assert.Contains(t, l.Sync(), Event(Notice{Info: "hello"}))
	assert.Len(t, l.JobsForTest(), 1, "the job went to the runner, not to Sync")
	assert.NotContains(t, l.Sync(), Event(Notice{Info: "hello"}), "Sync forgets what it returned")
}

// TestLoop_SyncAndSnapshotIsOneCall: the first result is what a Sync would
// have published (a pending change), the second the whole state after it,
// and the baseline moves with them, so a Sync after finds nothing new.
func TestLoop_SyncAndSnapshotIsOneCall(t *testing.T) {
	l := StartForTest(NewForTest(Options{}))
	t.Cleanup(l.Stop)
	l.do(func(m *Model) { m.SetRCAuth(session.RemoteControlAuth{Reason: "a"}) })
	l.Sync() // the baseline
	l.do(func(m *Model) { m.SetRCAuth(session.RemoteControlAuth{Reason: "b"}) })

	reasonsOf := func(events []Event) []string {
		var out []string
		for _, ev := range events {
			if m, ok := ev.(ModelChanged); ok {
				out = append(out, m.View.RCAuth.Reason)
			}
		}
		return out
	}
	published, snapshot := l.SyncAndSnapshot()
	assert.Equal(t, []string{"b"}, reasonsOf(published), "the pending change, as Sync would have published it")
	var kinds []string
	for _, ev := range snapshot {
		kinds = append(kinds, reflect.TypeOf(ev).Name())
	}
	assert.Equal(t, []string{"WorkspacesChanged", "ModelChanged", "AccountsChanged", "GitHubChanged", "QueueChanged", "FeedbackChanged"}, kinds, "the whole state")
	assert.Equal(t, []string{"b"}, reasonsOf(snapshot), "as it stands after the change")
	assert.Empty(t, reasonsOf(l.Sync()), "the baseline moved with the snapshot")
}

// TestLoop_PanicInACallReachesItsCaller: the caller panics with the
// loop's stack, and every later call re-raises it.
func TestLoop_PanicInACallReachesItsCaller(t *testing.T) {
	l := StartForTest(NewForTest(Options{}))
	t.Cleanup(l.Stop)
	p := catch(t, func() { l.do(func(*Model) { panic("boom") }) })
	require.NotNil(t, p, "the caller panics")
	assert.Equal(t, "boom", p.Value)
	assert.Contains(t, p.Stack, "loop_test.go", "the stack is where it panicked")
	assert.Same(t, p, catch(t, func() { _ = l.RCAuth() }), "every later call re-raises it")
}

// TestLoop_PanicInAJobReachesTheNextCall: a job's panic wakes the client,
// whose next call re-raises it.
func TestLoop_PanicInAJobReachesTheNextCall(t *testing.T) {
	l := startLoop(NewForTest(Options{}), false, 0)
	t.Cleanup(l.Stop)
	l.do(func(m *Model) { m.spawn(func() any { panic("job boom") }) })
	waitWake(t, l)
	p := catch(t, func() { _ = l.Sync() })
	require.NotNil(t, p)
	assert.Equal(t, "job boom", p.Value)
}

// TestLoop_PanicInADeliveryReachesTheNextCall: a delivery's panic wakes
// the client, whose next call re-raises it.
func TestLoop_PanicInADeliveryReachesTheNextCall(t *testing.T) {
	l := startLoop(NewForTest(Options{}), false, 0)
	t.Cleanup(l.Stop)
	l.do(func(m *Model) {
		l.deliver = func(any) { panic("deliver boom") }
		m.spawn(func() any { return "result" })
	})
	waitWake(t, l)
	p := catch(t, func() { _ = l.Sync() })
	require.NotNil(t, p)
	assert.Equal(t, "deliver boom", p.Value)
}

// TestLoop_StopEndsCallsAndDropsLateResults: after Stop a call runs
// nothing, a late result never blocks its goroutine, and Wakes is closed.
func TestLoop_StopEndsCallsAndDropsLateResults(t *testing.T) {
	l := startLoop(NewForTest(Options{}), false, 0)
	l.do(func(m *Model) { m.SetRCAuth(session.RemoteControlAuth{Reason: "p"}) })
	l.Stop()
	l.Stop() // idempotent
	assert.Zero(t, l.RCAuth(), "a call after Stop runs nothing")
	returned := make(chan struct{})
	go func() {
		l.post(jobDone{result: "late"})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("a result posted after Stop blocked its goroutine")
	}
	for range l.Wakes() { // ends: Stop closed it
	}
}

// TestLoop_WaitJobsForTestWaitsForABackgroundJobPastStop: Stop does not
// wait for a background job (its result is dropped), and WaitJobsForTest
// returns only once that job's goroutine has.
func TestLoop_WaitJobsForTestWaitsForABackgroundJobPastStop(t *testing.T) {
	l := startLoop(NewForTest(Options{}), false, 0)
	release, started := make(chan struct{}), make(chan struct{})
	l.do(func(m *Model) {
		m.spawnBackground(func() any {
			close(started)
			<-release
			return nil
		})
	})
	<-started
	l.Stop()

	assert.False(t, l.WaitJobsForTest(20*time.Millisecond), "the job still runs after Stop")
	close(release)
	assert.True(t, l.WaitJobsForTest(5*time.Second), "and is waited for once it ends")
}

// TestLoop_BeginArmsTheTickOnce: Begin starts the tick; a second Begin
// does not start another.
func TestLoop_BeginArmsTheTickOnce(t *testing.T) {
	l := startLoop(NewForTest(Options{}), true, time.Hour)
	t.Cleanup(l.Stop)
	l.Begin()
	l.Begin()
	assert.Equal(t, 1, get(l, func(*Model) int { return l.armed }))
}

// TestLoop_TickRearmsOnlyAfterItsProbeLands: the timer fires the model's
// tick, whose probe must land before the next tick is armed, so probes
// never overlap.
func TestLoop_TickRearmsOnlyAfterItsProbeLands(t *testing.T) {
	m := NewForTest(Options{})
	// An empty model still polls GitHub for the cwd's repository: hold that
	// poll in flight, so the probe is the tick's only job and nothing runs
	// git or gh.
	m.SetGateForTest("github", true, time.Now())
	l := startLoop(m, true, 5*time.Millisecond)
	t.Cleanup(l.Stop)
	l.do(func(*Model) { l.armTick() })
	var jobs []Job
	require.Eventually(t, func() bool {
		jobs = append(jobs, l.JobsForTest()...)
		return len(jobs) > 0
	}, 5*time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond) // ten periods
	jobs = append(jobs, l.JobsForTest()...)
	require.Len(t, jobs, 1, "no second tick while the probe is out")
	probe := jobs[0]()
	require.IsType(t, HealthResult{}, probe)
	l.DeliverForTest(probe)
	require.Eventually(t, func() bool { return len(l.JobsForTest()) > 0 }, 5*time.Second, time.Millisecond,
		"the probe's landing armed the next tick")
}

// TestLoop_TickProbesTheSelection: the loop's tick passes the selection
// SetSelected stored.
func TestLoop_TickProbesTheSelection(t *testing.T) {
	l := StartForTest(NewForTest(Options{}))
	t.Cleanup(l.Stop)
	l.SetSelected(7)
	assert.Equal(t, []InstanceID{7}, get(l, (*Model).SelectedForTest))
}

// TestLoop_WebRequestsRunOnTheModel: the web query and requests reach the
// model through the loop, and a pending pairing code is no device.
func TestLoop_WebRequestsRunOnTheModel(t *testing.T) {
	l := StartForTest(webModel(t, ""))
	t.Cleanup(l.Stop)

	require.NoError(t, l.ConfigureWeb("127.0.0.1:7420", "https://loom.example.com"))
	assert.Equal(t, "127.0.0.1:7420", l.Web().Listen)
	assert.EqualValues(t, 1, l.Web().Rev, "the enable bumped the revision")
	p, err := l.PairDevice("Pixel")
	require.NoError(t, err)
	assert.Len(t, p.Code, PairingCodeLen)
	assert.ErrorIs(t, l.RevokeDevice("Pixel"), ErrNoDevice)
	require.NoError(t, l.ConfigureWeb("", ""))
	_, err = l.PairDevice("Pixel")
	assert.ErrorIs(t, err, ErrWebOff)
}

// TestLoopForwardsEachMethodToItsNamesake: every method in loop_core.go
// runs its namesake on the model and nothing else (Sync runs syncEvents),
// so a copied forwarder can't call the wrong one.
func TestLoopForwardsEachMethodToItsNamesake(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "loop_core.go", nil, 0)
	require.NoError(t, err)
	pkgs := map[string]bool{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		require.NoError(t, err)
		pkgs[path[strings.LastIndex(path, "/")+1:]] = true
	}
	n := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil {
			continue
		}
		n++
		want := fn.Name.Name
		if want == "Sync" {
			want = "syncEvents"
		}
		called := map[string]bool{}
		ast.Inspect(fn.Body, func(x ast.Node) bool {
			sel, ok := x.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name == "do" {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && pkgs[id.Name] {
				return true // a type: config.Workspace, session.RemoteControlAuth, …
			}
			called[sel.Sel.Name] = true
			return true
		})
		assert.Equal(t, map[string]bool{want: true}, called, "%s forwards to its namesake only", fn.Name.Name)
	}
	assert.Equal(t, reflect.TypeOf((*Core)(nil)).Elem().NumMethod(), n,
		"every Core method is a forwarder in loop_core.go")
}

// TestLoop_QuiesceWaitsForForegroundJobs: a loop stopping must not cut a
// lifecycle operation off mid-step (a pause between its kill and its
// archive, say). Quiesce waits for every foreground job to land,
// the jobs their results start included; background work does not hold it.
func TestLoop_QuiesceWaitsForForegroundJobs(t *testing.T) {
	t.Run("a foreground job, and the job its result starts", func(t *testing.T) {
		l := startLoop(NewForTest(Options{}), false, 0)
		t.Cleanup(l.Stop)
		release := make(chan struct{})
		var landed []any
		l.do(func(m *Model) {
			l.deliver = func(r any) {
				landed = append(landed, r)
				if r == "first" {
					m.spawn(func() any { <-release; return "second" })
				}
			}
			m.spawn(func() any { <-release; return "first" })
		})
		done := make(chan bool)
		go func() { done <- l.Quiesce(5 * time.Second) }()
		select {
		case <-done:
			t.Fatal("Quiesce returned with a foreground job in flight")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		require.True(t, <-done)
		assert.Equal(t, []any{"first", "second"}, get(l, func(*Model) []any { return landed }))
	})

	t.Run("background work does not hold it", func(t *testing.T) {
		l := startLoop(NewForTest(Options{}), false, 0)
		t.Cleanup(l.Stop)
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })
		l.do(func(m *Model) { m.spawnBackground(func() any { <-block; return nil }) })
		assert.True(t, l.Quiesce(time.Second))
	})

	t.Run("a job that never lands times out", func(t *testing.T) {
		l := startLoop(NewForTest(Options{}), false, 0)
		t.Cleanup(l.Stop)
		block := make(chan struct{})
		t.Cleanup(func() { close(block) })
		l.do(func(m *Model) { m.spawn(func() any { <-block; return nil }) })
		assert.False(t, l.Quiesce(50*time.Millisecond))
	})

	t.Run("no tick fires after it", func(t *testing.T) {
		l := startLoop(NewForTest(Options{}), false, time.Millisecond)
		t.Cleanup(l.Stop)
		require.True(t, l.Quiesce(time.Second))
		l.Begin()
		time.Sleep(20 * time.Millisecond)
		assert.Zero(t, get(l, func(*Model) int { return l.armed }), "Begin arms no tick on a quiet loop")
	})

	t.Run("a tick armed before it does not fire", func(t *testing.T) {
		l := startLoop(NewForTest(Options{}), false, 30*time.Millisecond)
		t.Cleanup(l.Stop)
		probes := 0
		l.do(func(*Model) {
			l.deliver = func(r any) {
				if _, ok := r.(HealthResult); ok {
					probes++
				}
			}
		})
		l.Begin()
		require.True(t, l.Quiesce(time.Second))
		time.Sleep(150 * time.Millisecond)
		assert.Zero(t, get(l, func(*Model) int { return probes }), "the tick armed by Begin ran no probe")
	})

	t.Run("a foreground job with no result lands", func(t *testing.T) {
		l := startLoop(NewForTest(Options{}), false, 0)
		t.Cleanup(l.Stop)
		l.do(func(m *Model) { m.spawn(func() any { return nil }) })
		assert.True(t, l.Quiesce(time.Second), "a nil result counts as landed")
	})
}

// TestLoop_HookTimer: the hook timer asks for a hook scan on its own, a
// few times a second, never two at once; it wakes no client for a tick
// that queued nothing; and a loop for tests (StartForTest) or one quiesced
// never fires it.
func TestLoop_HookTimer(t *testing.T) {
	t.Run("it scans on its own, one scan at a time", func(t *testing.T) {
		m := NewForTest(Options{})
		hold(m, startedInst(t, "c", "claude"))
		l := startLoopTimed(m, true, 0, 5*time.Millisecond)
		t.Cleanup(l.Stop)
		l.do(func(*Model) { l.armHookTick() })

		var jobs []Job
		require.Eventually(t, func() bool {
			jobs = append(jobs, l.JobsForTest()...)
			return len(jobs) > 0
		}, 5*time.Second, time.Millisecond)
		require.Eventually(t, func() bool { return get(l, func(*Model) int { return l.hookArmed }) > 5 },
			5*time.Second, time.Millisecond, "the timer keeps firing")
		jobs = append(jobs, l.JobsForTest()...)
		require.Len(t, jobs, 1, "no second scan while the first is out")
		r, ok := jobs[0]().(gatedResult)
		require.True(t, ok)
		assert.Equal(t, gateHookScan, r.kind)

		l.DeliverForTest(r)
		require.Eventually(t, func() bool { return len(l.JobsForTest()) > 0 }, 5*time.Second, time.Millisecond,
			"the scan's landing lets the next tick dispatch")
	})

	t.Run("a tick that queued nothing wakes no client", func(t *testing.T) {
		m := NewForTest(Options{})
		hold(m, startedInst(t, "a", "aider"))
		l := startLoopTimed(m, false, 0, time.Millisecond)
		t.Cleanup(l.Stop)
		l.do(func(*Model) { l.armHookTick() })

		require.Eventually(t, func() bool { return get(l, func(*Model) int { return l.hookArmed }) > 20 },
			5*time.Second, time.Millisecond)
		select {
		case <-l.Wakes():
			t.Fatal("a hook tick with no Claude instance woke the client")
		default:
		}
	})

	t.Run("a loop for tests never fires it", func(t *testing.T) {
		l := StartForTest(NewForTest(Options{}))
		t.Cleanup(l.Stop)
		l.Begin()
		assert.Zero(t, get(l, func(*Model) int { return l.hookArmed }))
	})

	t.Run("Begin arms it once", func(t *testing.T) {
		l := startLoopTimed(NewForTest(Options{}), true, 0, time.Hour)
		t.Cleanup(l.Stop)
		l.Begin()
		l.Begin()
		assert.Equal(t, 1, get(l, func(*Model) int { return l.hookArmed }))
	})

	t.Run("no hook tick fires after Quiesce", func(t *testing.T) {
		m := NewForTest(Options{})
		hold(m, startedInst(t, "c", "claude"))
		l := startLoopTimed(m, true, 0, 30*time.Millisecond)
		t.Cleanup(l.Stop)
		l.Begin()
		require.True(t, l.Quiesce(time.Second))
		time.Sleep(150 * time.Millisecond)
		assert.Empty(t, l.JobsForTest(), "the hook timer armed by Begin dispatched no scan")
		assert.Equal(t, 1, get(l, func(*Model) int { return l.hookArmed }), "nor re-armed")
	})
}

// TestLoop_AnIdleHookScanWakesNoClient: the hook timer scans an idle
// Claude four times a second, and a wake has the server build and diff
// every view, so a scan that moved nothing wakes no client; one that
// moved something does.
func TestLoop_AnIdleHookScanWakesNoClient(t *testing.T) {
	m := NewForTest(Options{})
	inst := activeInst(t, m, "idle")
	l := startLoop(m, true, 0)
	t.Cleanup(l.Stop)
	l.DeliverForTest(hookScanResults{results: []hookScanResult{{instance: inst, result: explorerResult("L1", true)}}})
	land := func(r session.HookScanResult) bool {
		l.post(jobDone{result: gatedResult{kind: gateHookScan, result: hookScanResults{results: []hookScanResult{{instance: inst, result: r}}}}})
		l.do(func(*Model) {}) // the step that handled it has run
		select {
		case <-l.Wakes():
			return true
		default:
			return false
		}
	}

	assert.False(t, land(session.HookScanResult{LaunchID: "L1"}), "an idle scan woke the client")
	assert.True(t, land(session.HookScanResult{LaunchID: "L1",
		Events: []hooks.Event{{Name: hooks.EventSubagentStart, AgentID: "a2", AgentType: "Plan", TranscriptPath: "/p/s.jsonl"}},
		Meta:   map[string]subagent.Meta{"a2": {AgentType: "Plan", Description: "plan it"}},
	}), "a new subagent row woke no client")
}
