package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wqLadder is a contained queue (a fake confiner, a temp cgroup root) whose
// host has availGB of memory available, and jobs running sleep, each in its
// own fake scope under /t.slice, the later one started last.
type wqLadder struct {
	m    *Model
	fake *fakeConfiner
	root string
	ids  []sched.JobID
}

func newWQLadder(t *testing.T, availGB int64, jobs int, argv ...string) *wqLadder {
	t.Helper()
	prev := readMemAvailable
	avail := availGB << 20
	readMemAvailable = func() (int64, error) { return avail, nil }
	t.Cleanup(func() { readMemAvailable = prev })
	l := &wqLadder{m: wqLiveModel(t), fake: &fakeConfiner{}, root: t.TempDir()}
	l.m.queue.escalation = 300 * time.Millisecond
	l.m.SetConfinerForTest(l.fake)
	l.m.SetCgroupRootForTest(l.root)
	wqWriteCgroup(t, l.root, "/t.slice", wqCgroupFiles())
	if len(argv) == 0 {
		argv = []string{"sleep", "30"}
	}
	for i := range jobs {
		id := wqLaunch(t, l.m, argv...)
		rec := &l.m.queue.store.Jobs[l.m.queue.index(id)]
		rec.Unit = fmt.Sprintf("loom-ab-job-%d-1.scope", id)
		rec.Cgroup = "/t.slice/" + rec.Unit
		rec.Started = rec.Started.Add(time.Duration(i) * time.Second)
		wqWriteCgroup(t, l.root, rec.Cgroup, wqCgroupFiles())
		l.ids = append(l.ids, id)
	}
	return l
}

// setAvail changes what the host has available, in GB.
func (l *wqLadder) setAvail(gb int64) {
	readMemAvailable = func() (int64, error) { return gb << 20, nil }
}

// write sets files of job id's cgroup.
func (l *wqLadder) write(t *testing.T, id sched.JobID, files map[string]string) {
	t.Helper()
	wqWriteCgroup(t, l.root, wqRecord(t, l.m, id).Cgroup, files)
}

func (l *wqLadder) rec(t *testing.T, id sched.JobID) *sched.Record {
	t.Helper()
	return &l.m.queue.store.Jobs[l.m.queue.index(id)]
}

// wqWorkingBytes is wqCgroupFiles' working set in bytes.
const wqWorkingBytes = (1073741824 - 268435456)

func TestQueueLadder_SqueezesTheMostRecentlyStartedWhenShort(t *testing.T) {
	l := newWQLadder(t, 2, 2)
	a, b := l.ids[0], l.ids[1]
	wqPass(t, l.m)
	assert.Contains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s %d", l.rec(t, b).Unit, wqWorkingBytes))
	assert.Equal(t, sched.RungSqueezed, l.rec(t, b).Rung)
	assert.True(t, l.rec(t, b).Laddered)
	assert.Empty(t, l.rec(t, a).Rung, "one rung at a time")

	id := wqSubmit(t, l.m, "true")
	assert.Equal(t, fmt.Sprintf("memory is short (job %d squeezed)", b), l.m.queue.waiting[id])
}

// A job with no sample yet (its start landed after the pass now being
// delivered was dispatched) is no victim: squeezed at a working set of 0 it
// would get the 64 MiB floor and be pushed to swap. The sampled job is the
// victim instead.
func TestQueueLadder_AJobWithNoSampleIsNoVictim(t *testing.T) {
	l := newWQLadder(t, 2, 2)
	a, b := l.ids[0], l.ids[1]
	q := l.m.queue
	q.availKB = 2 << 20
	q.usage[a] = jobUsage{RSSKB: wqWorkingBytes >> 10}
	delete(q.usage, b)
	l.m.stepLadder(time.Now())
	wqPump(t, l.m)
	assert.Empty(t, l.rec(t, b).Rung, "the most recently started, but unsampled")
	assert.NotContains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s %d", l.rec(t, b).Unit, 64<<20))
	assert.Contains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s %d", l.rec(t, a).Unit, wqWorkingBytes))
}

// wqFrozen is a frozen scope's cgroup.events, wqThawed a thawed one's.
var (
	wqFrozen = map[string]string{"cgroup.events": "populated 1\nfrozen 1\n"}
	wqThawed = map[string]string{"cgroup.events": "populated 1\nfrozen 0\n", "memory.high": "max"}
)

// Once containment goes (scheduler.contain turned off) neither the ladder
// nor the give-back machine runs, so what they hold (a pause, a lend) is
// restored, one job a pass, through the confiner still connected: a job
// left frozen would hold its claim for good.
func TestQueueLadder_ContainmentOffRestoresWhatTheLadderHeld(t *testing.T) {
	l := newWQLadder(t, 64, 2)
	a, b := l.ids[0], l.ids[1]
	ra := l.rec(t, a)
	ra.Rung, ra.RungAt, ra.Laddered = sched.RungPaused, time.Now().Add(-time.Minute), true
	l.write(t, a, wqFrozen)
	rb := l.rec(t, b)
	rb.Borrower, rb.LentAt, rb.Laddered = true, time.Now().Add(-time.Minute), true
	l.write(t, b, wqFrozen)
	wqConfig(t, l.m, `{"contain": false}`)
	l.m.refreshPolicy()

	wqWait(t, "both thawed", func() bool {
		wqPass(t, l.m)
		for _, id := range l.ids {
			if slices.Contains(l.fake.Calls(), "Thaw "+l.rec(t, id).Unit) {
				l.write(t, id, wqThawed) // the kernel's part
			}
		}
		return l.rec(t, a).Rung == "" && l.rec(t, b).LentAt.IsZero()
	})
	assert.Contains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s 0", l.rec(t, a).Unit))
}

// A confiner dropped after a failed call is probed for again while the
// ladder holds a job, though nothing is queued: only a confiner can thaw it.
func TestQueueLadder_ALostConfinerIsProbedWhileTheLadderHoldsAJob(t *testing.T) {
	l := newWQLadder(t, 64, 1)
	id := l.ids[0]
	rec := l.rec(t, id)
	rec.Rung, rec.RungAt, rec.Laddered = sched.RungPaused, time.Now().Add(-time.Minute), true
	l.write(t, id, wqFrozen)
	l.m.queue.confiner, l.m.queue.confineErr = nil, errNoBusForTest
	prev := newConfiner
	newConfiner = func(context.Context) (sched.Confiner, error) { return l.fake, nil }
	t.Cleanup(func() { newConfiner = prev })
	require.False(t, l.m.queue.hasQueued())
	l.m.queue.lastProbe = time.Time{} // the last probe was longer ago than probeEvery
	wqPass(t, l.m)
	assert.NotNil(t, l.m.queue.confiner, "probed with nothing queued")
}

func TestQueueLadder_PausesThenRequeues(t *testing.T) {
	l := newWQLadder(t, 2, 1)
	id := l.ids[0]
	wqPass(t, l.m)
	require.Equal(t, sched.RungSqueezed, l.rec(t, id).Rung)
	l.write(t, id, map[string]string{"memory.high": fmt.Sprint(wqWorkingBytes)})

	l.rec(t, id).RungAt = time.Now().Add(-16 * time.Second)
	wqPass(t, l.m)
	assert.Contains(t, l.fake.Calls(), "Freeze "+l.rec(t, id).Unit)
	require.Equal(t, sched.RungPaused, l.rec(t, id).Rung)
	l.write(t, id, map[string]string{"cgroup.events": "populated 1\nfrozen 1\n"})

	l.rec(t, id).RungAt = time.Now().Add(-31 * time.Second)
	wqPass(t, l.m)
	require.NotEmpty(t, l.rec(t, id).Requeue)
	kill, err := os.ReadFile(filepath.Join(l.root, l.rec(t, id).Cgroup, "cgroup.kill"))
	require.NoError(t, err)
	assert.Equal(t, "1", string(kill))

	// The kernel's part: the scope's processes die.
	require.NoError(t, sched.SignalGroup(l.rec(t, id).PID, syscall.SIGKILL))
	l.setAvail(64)
	wqWait(t, "the requeue", func() bool { wqPass(t, l.m); return l.rec(t, id).Attempt == 1 })
	rec := l.rec(t, id)
	assert.Equal(t, 1, rec.Requeues)
	assert.Contains(t, rec.LastRequeue, "memory ran short")
	assert.FileExists(t, filepath.Join(l.m.queue.jobDir(id), "attempt-1", sched.LogFile))

	wqWait(t, "the next attempt to start", func() bool {
		wqPump(t, l.m)
		spec, err := sched.ReadSpec(l.m.queue.jobDir(id))
		return err == nil && spec.Scope != nil && spec.Scope.Unit == sched.ScopeName(l.m.queue.dir, id, 1)
	})
}

func TestQueueLadder_NoRequeueStopsAtPause(t *testing.T) {
	l := newWQLadder(t, 2, 1)
	id := l.ids[0]
	rec := l.rec(t, id)
	rec.NoRequeue, rec.Rung, rec.RungAt, rec.Laddered = true, sched.RungPaused, time.Now().Add(-time.Minute), true
	l.write(t, id, map[string]string{"cgroup.events": "populated 1\nfrozen 1\n"})
	wqPass(t, l.m)
	assert.Empty(t, l.rec(t, id).Requeue, "a --no-requeue job stays paused")
	kill, _ := os.ReadFile(filepath.Join(l.root, l.rec(t, id).Cgroup, "cgroup.kill"))
	assert.Empty(t, kill)
}

func TestQueueLadder_RecoveryRestoresOldestFirst(t *testing.T) {
	l := newWQLadder(t, 64, 2)
	a, b := l.ids[0], l.ids[1]
	for _, id := range l.ids {
		rec := l.rec(t, id)
		rec.Rung, rec.RungAt, rec.Laddered = sched.RungSqueezed, time.Now().Add(-time.Minute), true
		l.write(t, id, map[string]string{"memory.high": fmt.Sprint(wqWorkingBytes)})
	}
	wqPass(t, l.m)
	assert.NotContains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s 0", l.rec(t, a).Unit), "calm for 30 s first")
	l.m.queue.ladder.CalmSince = time.Now().Add(-31 * time.Second)
	wqPass(t, l.m)
	assert.Contains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s 0", l.rec(t, a).Unit), "the older job first")
	assert.NotContains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s 0", l.rec(t, b).Unit))
}

func TestQueueLadder_AKernelOOMKillRequeues(t *testing.T) {
	for _, noRequeue := range []bool{false, true} {
		t.Run(fmt.Sprintf("no-requeue %v", noRequeue), func(t *testing.T) {
			l := newWQLadder(t, 64, 1)
			id := l.ids[0]
			l.rec(t, id).NoRequeue = noRequeue
			wqPass(t, l.m)
			require.NotNil(t, l.m.queue.slice)
			l.kill(t, id)
			wqWriteCgroup(t, l.root, "/t.slice", map[string]string{"memory.events": "oom_kill 1\n"})
			// A requeued job may start its next attempt in the same pass.
			wqWait(t, "the settle", func() bool {
				wqPass(t, l.m)
				return l.rec(t, id).Attempt == 1 || l.rec(t, id).State.Finished()
			})
			rec := l.rec(t, id)
			if noRequeue {
				// It ran and was killed, the shim with it: not a job that
				// could not start, and its run teaches a floor.
				assert.Equal(t, sched.Failed, rec.State)
				assert.Equal(t, "the kernel killed it: out of memory", rec.Failure)
				if assert.NotNil(t, rec.Exit) {
					assert.Equal(t, "SIGKILL", rec.Exit.Signal)
				}
				assert.False(t, startFailed(rec.State, rec.Failure, rec.Exit))
				assert.Contains(t, noticeHead(*rec, ""), "was killed by SIGKILL (the kernel killed it: out of memory) after ")
				run, ok := sched.RunOf(*rec)
				assert.True(t, ok, "a kill for memory teaches a floor")
				assert.Equal(t, sched.OutcomeSignal, run.Outcome)
				return
			}
			assert.Equal(t, 1, rec.Attempt)
			assert.Equal(t, "the kernel killed it: out of memory", rec.LastRequeue)
		})
	}
}

// kill ends job id's shim and command at once, as an out-of-memory kill of
// its scope does, and waits for its lock to go.
func (l *wqLadder) kill(t *testing.T, id sched.JobID) {
	t.Helper()
	dir := l.m.queue.jobDir(id)
	require.NoError(t, sched.SignalGroup(l.rec(t, id).PID, syscall.SIGKILL))
	wqWait(t, "the shim to go", func() bool { alive, _ := sched.Probe(dir); return !alive })
}

// wqOOMD is how a scope that systemd-oomd killed ended.
var wqOOMD = sched.ScopeEnd{Failed: true, OOMKiller: "systemd-oomd"}

// systemd-oomd takes a whole scope, its shim included, and the kernel counts
// no oom_kill, so only systemd can say what happened: the job is requeued
// like any other killed for memory, and never called lost.
func TestQueueLadder_ASystemdOOMKillRequeues(t *testing.T) {
	const why = "systemd-oomd killed it: out of memory"
	for _, noRequeue := range []bool{false, true} {
		t.Run(fmt.Sprintf("no-requeue %v", noRequeue), func(t *testing.T) {
			l := newWQLadder(t, 64, 1)
			id := l.ids[0]
			unit := l.rec(t, id).Unit
			l.rec(t, id).NoRequeue = noRequeue
			wqPass(t, l.m)
			l.fake.setEnd(unit, wqOOMD)
			l.kill(t, id)
			wqPass(t, l.m)

			rec := l.rec(t, id)
			if noRequeue {
				assert.Equal(t, sched.Failed, rec.State)
				assert.Equal(t, why, rec.Failure)
				assert.False(t, startFailed(rec.State, rec.Failure, rec.Exit), "it ran and was killed")
			} else {
				assert.Equal(t, 1, rec.Attempt)
				assert.Equal(t, 1, rec.Requeues)
				assert.Equal(t, why, rec.LastRequeue)
			}
			assert.Equal(t, []string{"ForgetScope " + unit}, l.fake.callsOf("ForgetScope"), "systemd keeps a failed scope until it is told to forget it")
		})
	}
}

// A restarted daemon settles what was killed while it was away the same way:
// systemd still holds the answer.
func TestQueueLadder_ASystemdOOMKillWhileTheDaemonWasAwayRequeues(t *testing.T) {
	l := newWQLadder(t, 64, 1)
	id := l.ids[0]
	l.fake.setEnd(l.rec(t, id).Unit, wqOOMD)
	l.kill(t, id)
	l.m.adoptJobs()
	assert.Equal(t, 1, l.rec(t, id).Attempt)
	assert.Equal(t, "systemd-oomd killed it: out of memory", l.rec(t, id).LastRequeue)
}

// A scope that systemd has not settled is no answer yet, and a question that
// failed none either: the job stays running until a later pass is told how it
// ended, for scopeEndLimit at most, and then is lost.
func TestQueueLadder_AGoneJobWaitsForItsScopesEnd(t *testing.T) {
	for name, unanswered := range map[string]func(f *fakeConfiner, unit string){
		"systemd has not settled it": func(f *fakeConfiner, unit string) { f.setEnd(unit, sched.ScopeEnd{Live: true}) },
		"systemd can't be asked":     func(f *fakeConfiner, _ string) { f.setFail("ScopeEnd", errors.New("no reply")) },
	} {
		gone := func(t *testing.T) (l *wqLadder, id sched.JobID, unit string) {
			l = newWQLadder(t, 64, 1)
			id = l.ids[0]
			unit = l.rec(t, id).Unit
			wqPass(t, l.m)
			unanswered(l.fake, unit)
			l.kill(t, id)
			for range 2 {
				wqPass(t, l.m)
				require.Equal(t, sched.Running, l.rec(t, id).State)
			}
			return l, id, unit
		}
		t.Run(name, func(t *testing.T) {
			l, id, unit := gone(t)
			l.fake.setFail("ScopeEnd", nil)
			l.fake.setEnd(unit, wqOOMD)
			wqPass(t, l.m)
			assert.Equal(t, 1, l.rec(t, id).Attempt)
			assert.Empty(t, l.m.queue.scopeWaits)
		})
		t.Run(name+", ever", func(t *testing.T) {
			l, id, _ := gone(t)
			l.m.queue.scopeWaits[id] = time.Now().Add(-scopeEndLimit)
			wqPass(t, l.m)
			assert.Equal(t, sched.Lost, l.rec(t, id).State)
			assert.Equal(t, lostWhy, l.rec(t, id).Failure)
			assert.Empty(t, l.m.queue.scopeWaits)
		})
	}
}

// Nothing waits for systemd when its answer can't change what becomes of the
// job, and a job that ended another way settles as it always has.
func TestQueueLadder_AScopesEndThatDecidesNothing(t *testing.T) {
	live := sched.ScopeEnd{Live: true}
	cases := []struct {
		name  string
		argv  []string
		edit  func(m *Model, rec *sched.Record)
		end   sched.ScopeEnd
		asked bool
		want  sched.State // of the job after one pass; Queued stands for requeued
	}{
		{"cancelled", nil, func(_ *Model, rec *sched.Record) { rec.CancelReason = "by its owner" }, live, true, sched.Cancelled},
		{"cancelled, and killed for memory", nil, func(_ *Model, rec *sched.Record) { rec.CancelReason = "by its owner" }, wqOOMD, true, sched.Cancelled},
		{"stopped for a requeue", nil, func(_ *Model, rec *sched.Record) { rec.Requeue = "memory ran short" }, live, true, sched.Queued},
		{"its scope ended on its own", nil, nil, sched.ScopeEnd{}, true, sched.Lost},
		{"its scope failed another way", nil, nil, sched.ScopeEnd{Failed: true}, true, sched.Lost},
		{"uncontained", nil, func(_ *Model, rec *sched.Record) { rec.Unit, rec.Cgroup = "", "" }, wqOOMD, false, sched.Lost},
		{"nobody to ask", nil, func(m *Model, _ *sched.Record) { m.queue.confiner = nil }, wqOOMD, false, sched.Lost},
		{"its command exited", []string{"sh", "-c", "sleep 0.3; exit 3"}, nil, wqOOMD, false, sched.Failed},
		{"its command was killed", []string{"sh", "-c", "sleep 0.3; kill -9 $$"}, nil, sched.ScopeEnd{}, true, sched.Failed},
		{"its command was killed for memory before its shim", []string{"sh", "-c", "sleep 0.3; kill -9 $$"}, nil, wqOOMD, true, sched.Queued},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newWQLadder(t, 64, 1, c.argv...)
			id := l.ids[0]
			unit := l.rec(t, id).Unit
			wqPass(t, l.m)
			require.Equal(t, sched.Running, l.rec(t, id).State)
			l.fake.setEnd(unit, c.end)
			if c.edit != nil {
				c.edit(l.m, l.rec(t, id))
			}
			if c.argv == nil {
				l.kill(t, id)
			} else {
				dir := l.m.queue.jobDir(id)
				wqWait(t, "the shim to go", func() bool { alive, _ := sched.Probe(dir); return !alive })
			}
			wqPass(t, l.m)

			rec := l.rec(t, id)
			if c.want == sched.Queued {
				assert.Equal(t, 1, rec.Attempt, "requeued")
			} else {
				assert.Equal(t, c.want, rec.State)
				assert.Zero(t, rec.Attempt)
			}
			var asked, forgot []string
			if c.asked {
				asked = []string{"ScopeEnd " + unit}
			}
			if c.asked && c.end.Failed {
				forgot = []string{"ForgetScope " + unit}
			}
			assert.Equal(t, asked, l.fake.callsOf("ScopeEnd"))
			assert.Equal(t, forgot, l.fake.callsOf("ForgetScope"))
		})
	}
}

// A requeue's kill takes the shim with the command, so nothing says how the
// attempt ended: it still teaches its command's belief the memory it reached,
// as a floor, and the next attempt claims at least that.
func TestQueueLadder_ARequeuedAttemptTeachesItsFloor(t *testing.T) {
	for _, giveBack := range []bool{false, true} {
		t.Run(fmt.Sprintf("give-back %v", giveBack), func(t *testing.T) {
			l := newWQLadder(t, 64, 1)
			id := l.ids[0]
			rec := l.rec(t, id)
			sig := sched.NewSignature("/src/x/.git", ".", rec.Argv)
			l.m.queue.beliefs.Ensure(sig, time.Now())
			rec.Signature = sig.ID()
			rec.Sources = sched.ClaimSources{CPUs: sched.SourceDefault, Memory: sched.SourceDefault, IO: sched.SourceDefault}
			l.write(t, id, map[string]string{"memory.current": fmt.Sprint(int64(10<<30) + 268435456)}) // a working set of 10 GB
			wqPass(t, l.m)
			require.Equal(t, int64(10*kbPerGB), l.rec(t, id).PeakRSSKB)

			l.rec(t, id).Requeue, l.rec(t, id).GivingBack = "memory ran short (1.0 GB free)", giveBack
			require.NoError(t, sched.SignalGroup(l.rec(t, id).PID, syscall.SIGKILL))
			wqWait(t, "the requeue", func() bool { wqPass(t, l.m); return l.rec(t, id).Attempt == 1 })

			runs := l.m.queue.beliefs.Find(sig.ID()).Runs
			require.Len(t, runs, 1)
			assert.Equal(t, int64(10*kbPerGB), runs[0].PeakKB)
			assert.Equal(t, sched.OutcomeCancelled, runs[0].Outcome, "loom stopped it: no surprise to look into")
			assert.False(t, runs[0].FullPeak(), "a floor: it raises a claim and never sets one alone")
			assert.Equal(t, 12, l.rec(t, id).Claim.MemoryGB, "the next attempt claims the peak and its margin")
		})
	}
}

// A requeue asked for while the job was ending loses to the exit.json of
// an end of its own: a job that finished before its kill landed is done,
// never run again.
func TestQueueLadder_AnEndOfItsOwnWinsOverARequeue(t *testing.T) {
	l := newWQLadder(t, 64, 1, "sh", "-c", "exit 0")
	id := l.ids[0]
	l.rec(t, id).Requeue = "memory ran short (1.0 GB free)"
	rec := wqSettle(t, l.m, id)
	assert.Equal(t, sched.Done, rec.State)
	assert.Zero(t, rec.Attempt, "not requeued")
}

// A test's requeue whose signal fails did nothing, so the job isn't marked for
// one: here its group is one that no job has.
func TestRequeueJobForTest_AFailedSignalMarksNothing(t *testing.T) {
	m := wqModel(t)
	rec := wqEnded(1, 0)
	rec.State, rec.Exit, rec.Ended, rec.PID = sched.Running, nil, time.Time{}, 1
	require.Error(t, sched.SignalGroup(rec.PID, syscall.SIGKILL))
	wqSeed(t, m, rec)
	l := startLoop(m, false, 0)
	defer l.Stop()

	assert.False(t, l.RequeueJobForTest(1, "memory ran short"))
	assert.Empty(t, get(l, func(m *Model) string { return m.queue.store.Jobs[0].Requeue }))
}

// A requeued job's starvation wait starts at its requeue: counted from its
// submit it would be a starving head at once, holding every other job back
// behind a job that was just put back for want of memory.
func TestQueueLadder_ARequeuedJobIsNoStarvingHeadAtOnce(t *testing.T) {
	m := wqLiveModel(t)
	busy := wqSubmit(t, m, "sleep", "30") // 4 of the 14 cores
	require.Equal(t, sched.Running, wqRecord(t, m, busy).State)
	long := time.Now().Add(-2 * m.queue.policy.StarveAfter)
	rec := wqEnded(50, 0)
	rec.State, rec.Exit, rec.Ended, rec.Notify = sched.Running, nil, time.Time{}, false
	rec.Submitted, rec.Ready, rec.Started = long, long, long.Add(time.Minute)
	rec.Claim = sched.Claim{CPUs: 12, MemoryGB: 4} // no room beside the busy job
	wqSeed(t, m, rec)
	m.requeueJob(m.queue.index(rec.ID), "memory ran short", time.Now())
	require.Equal(t, sched.Queued, wqRecord(t, m, rec.ID).State)

	small := wqJob(t, "sleep", "30")
	small.Claim = sched.Claim{CPUs: 1, MemoryGB: 1}
	id, _, err := m.submitJob(small)
	require.NoError(t, err)
	assert.Equal(t, sched.Running, wqRecord(t, m, id).State, "the requeued job has only begun to wait: %q", m.queue.waiting[id])
}

// requeueKept, requeueSet and requeueReset place every field of
// sched.Record for a requeue (requeueJob): kept for the next attempt, set by
// the requeue, or reset as a new attempt's. A field missing from all three
// fails TestQueueLadder_ARequeueKeepsOrResetsEveryField until it is placed:
// one dropped by mistake loses what the job is (a flow run's mark lets its
// owner's pause cancel it, a lost key lets a resent gate queue twice).
var (
	requeueKept = []string{"ID", "Order", "Owner", "Agent", "Description", "Argv", "Cwd", "Notify", "Notice", "NoticeWhy", "Tail", "Submitted",
		"Asked", "Signature", "Checkout", "Unsized", "Sources", "Learned", "FamilyRuns", "AboveCap", "BelowKB", "AgentWhy",
		"After", "Ready", "NoRequeue", "Kind", "AccountKey", "Run", "Locks", "Key", "Placement", "RemoteNote", "RemoteEnv", "RemoteForced"}
	requeueSet   = []string{"Claim", "State", "Attempt", "Requeues", "LastRequeue", "GaveBack", "NoBorrow", "Requeued"}
	requeueReset = []string{"Started", "Ended", "PID", "Exit", "Failure", "PeakRSSKB", "CancelReason", "SignalledAt",
		"Sizing", "Adopted", "Spare", "Explored", "HoldBroke", "Unit", "Cgroup", "Uncontained", "Rung", "RungAt",
		"Laddered", "Requeue", "Starved", "Borrower", "LentAt", "LentSecs", "GivingBack", "Forced", "Parked", "Unparked",
		"PausedAt", "PausedSecs", "PauseReclaimed", "Control", "ControlErr", "Worker", "RemoteCommit", "RemoteBundle", "RemoteStarted"}
)

// wqFill gives every field of v (a struct, through pointers, slices and
// nested structs) a value of its own that is not zero.
func wqFill(v reflect.Value, n *int) {
	*n++
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 1, 1, 0, 0, *n, 0, time.UTC)))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				wqFill(v.Field(i), n)
			}
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		wqFill(v.Elem(), n)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		wqFill(v.Index(0), n)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		wqFill(k, n)
		wqFill(e, n)
		v.SetMapIndex(k, e)
	case reflect.String:
		v.SetString(fmt.Sprintf("v%d", *n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(int64(*n))
	case reflect.Uint, reflect.Uint64, reflect.Uint32:
		v.SetUint(uint64(*n))
	case reflect.Float64, reflect.Float32:
		v.SetFloat(float64(*n) + 0.5)
	}
}

func TestQueueLadder_ARequeueKeepsOrResetsEveryField(t *testing.T) {
	placed := map[string]string{}
	for list, names := range map[string][]string{"kept": requeueKept, "set": requeueSet, "reset": requeueReset} {
		for _, name := range names {
			require.Empty(t, placed[name], "%s is both %s and %s", name, placed[name], list)
			placed[name] = list
		}
	}
	typ := reflect.TypeFor[sched.Record]()
	for i := range typ.NumField() {
		assert.NotEmpty(t, placed[typ.Field(i).Name], "sched.Record.%s: is it kept, set or reset by a requeue (requeueJob)?", typ.Field(i).Name)
	}
	for name := range placed {
		_, ok := typ.FieldByName(name)
		assert.True(t, ok, "%s is no field of sched.Record", name)
	}

	m := wqModel(t)
	var before sched.Record
	n := 100
	wqFill(reflect.ValueOf(&before).Elem(), &n)
	wqSeed(t, m, before)
	now := time.Now()
	m.requeueJob(m.queue.index(before.ID), "memory ran short", now)
	after := wqRecord(t, m, before.ID)

	b, a := reflect.ValueOf(before), reflect.ValueOf(after)
	for _, name := range requeueKept {
		if f := b.FieldByName(name); f.IsValid() {
			assert.Equal(t, f.Interface(), a.FieldByName(name).Interface(), "%s is kept", name)
		}
	}
	for _, name := range requeueReset {
		if f := a.FieldByName(name); f.IsValid() {
			assert.True(t, f.IsZero(), "%s is reset, not %v", name, f.Interface())
		}
	}
	// A give-back requeue (GivingBack is set): it counts toward GaveBack.
	claim := before.Claim
	claim.CPUs -= before.Spare.CPUs
	claim.MemoryGB -= before.Spare.MemoryGB
	assert.Equal(t, claim, after.Claim, "the claim less its spare cores and GB")
	assert.Equal(t, sched.Queued, after.State)
	assert.Equal(t, before.Attempt+1, after.Attempt)
	assert.Equal(t, before.Requeues, after.Requeues)
	assert.Equal(t, before.GaveBack+1, after.GaveBack)
	assert.Equal(t, "memory ran short", after.LastRequeue)
	assert.True(t, after.NoBorrow)
	assert.Equal(t, now, after.Requeued, "its starvation wait starts again")
}

func TestQueueLadder_ReconcilesFromTheCgroup(t *testing.T) {
	l := newWQLadder(t, 64, 1)
	id := l.ids[0]
	l.write(t, id, map[string]string{"cgroup.events": "populated 1\nfrozen 1\n"})
	wqPass(t, l.m)
	assert.Equal(t, sched.RungPaused, l.rec(t, id).Rung, "frozen is paused, whoever froze it")
	l.write(t, id, map[string]string{"cgroup.events": "populated 1\nfrozen 0\n", "memory.high": "1073741824\n"})
	wqPass(t, l.m)
	assert.Equal(t, sched.RungSqueezed, l.rec(t, id).Rung)
	l.write(t, id, map[string]string{"memory.high": "max\n"})
	wqPass(t, l.m)
	assert.Empty(t, l.rec(t, id).Rung)
}

func TestQueueLadder_ACancelThawsAPausedJob(t *testing.T) {
	l := newWQLadder(t, 64, 1, "sh", "-c", `trap "" TERM; while :; do sleep 0.1; done`)
	id := l.ids[0]
	rec := l.rec(t, id)
	rec.Rung, rec.RungAt, rec.Laddered = sched.RungPaused, time.Now(), true
	l.write(t, id, map[string]string{"cgroup.events": "populated 1\nfrozen 1\n"})
	require.NoError(t, l.m.cancelJob(id, "with loom job cancel"))
	wqPass(t, l.m)
	assert.Contains(t, l.fake.Calls(), "Thaw "+rec.Unit)
	assert.Contains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s 0", rec.Unit))
}

func TestQueueLadder_FailedCallsChangeNoRung(t *testing.T) {
	l := newWQLadder(t, 2, 1)
	id := l.ids[0]
	l.fake.fail = map[string]error{"Freeze": fmt.Errorf("no freezer")}
	rec := l.rec(t, id)
	rec.Rung, rec.RungAt, rec.Laddered = sched.RungSqueezed, time.Now().Add(-16*time.Second), true
	l.write(t, id, map[string]string{"memory.high": fmt.Sprint(wqWorkingBytes)})
	wqPass(t, l.m)
	assert.Equal(t, sched.RungSqueezed, l.rec(t, id).Rung)
	assert.Contains(t, l.m.queueView().LadderErr, "no freezer")
}

func TestQueueLadder_TheSliceFollowsTheBudget(t *testing.T) {
	l := newWQLadder(t, 64, 1)
	wqPass(t, l.m)
	budget := sched.Budget(l.m.queue.usage[l.ids[0]].RSSKB, 64<<20, l.m.queue.policy)
	want := fmt.Sprintf("SetMemoryHigh %s %d", sched.SliceName(l.m.queue.dir), uint64(budget)<<10)
	assert.Contains(t, l.fake.Calls(), want)
	n := len(l.fake.Calls())
	wqPass(t, l.m)
	assert.Len(t, l.fake.Calls(), n, "not again until the budget moves 256 MiB")
}

// The slice's MemoryHigh follows the budget the fit uses, so an agent or run
// job's memory, which runs outside the slice and the fit, raises it no more
// than it raises the budget.
func TestQueueLadder_TheSliceLeavesAgentAndRunJobsOut(t *testing.T) {
	l := newWQLadder(t, 64, 1)
	q := l.m.queue
	q.availKB = 10 << 20
	q.usage[l.ids[0]] = jobUsage{RSSKB: 1 << 20}
	wqUnclaimedRunning(t, l.m, 3)
	l.m.maybeSetSliceHigh()
	wqPump(t, l.m)
	budget := sched.Budget(1<<20, 10<<20, q.policy)
	require.Less(t, budget+6<<20, int64(q.policy.Caps.MemoryGB)*kbPerGB, "below the cap, so 6 GB more would show")
	assert.Contains(t, l.fake.Calls(), fmt.Sprintf("SetMemoryHigh %s %d", sched.SliceName(q.dir), uint64(budget)<<10))
}
