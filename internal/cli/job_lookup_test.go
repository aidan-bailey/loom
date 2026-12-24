package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// goneText is what a command says of job 1 once nothing is left of it.
const goneText = "job 1 is no longer kept: its record and log are gone, and this says nothing of how it ended"

// leaves has jobs ids, which have ended, leave the daemon's list with their
// results kept: from here on the list keeps one finished job, and another one
// ends after them. It asks on the test's own client, so that the commands'
// connections can be down meanwhile.
func (d *testDaemon) leaves(t *testing.T, ids ...sched.JobID) {
	t.Helper()
	dir, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	c, err := config.ReadConfigFrom(dir)
	require.NoError(t, err)
	c.Mutate(func(c *config.Config) {
		if c.Scheduler == nil {
			c.Scheduler = &config.SchedulerSettings{}
		}
		c.Scheduler.KeepFinished = 1
	})
	require.NoError(t, config.SaveConfigTo(c, dir))
	d.client.SubmitJob(sched.Submit{Description: "next", Argv: []string{"true"}, Cwd: t.TempDir(), Env: os.Environ()}, sessionReq)
	require.Eventually(t, func() bool {
		for _, id := range ids {
			if d.job(id).ID != 0 {
				return false
			}
		}
		return true
	}, 30*time.Second, 20*time.Millisecond, "jobs %v never left the list", ids)
	for _, id := range ids {
		require.FileExists(t, filepath.Join(d.jobDir(id), sched.ResultFile))
	}
}

// jobDir is job id's folder.
func (d *testDaemon) jobDir(id sched.JobID) string { return sched.JobDir(d.client.Queue().Dir, id) }

// forget deletes job id's folder, as the daemon does with the oldest results.
func (d *testDaemon) forget(t *testing.T, id sched.JobID) {
	t.Helper()
	require.Eventually(t, func() bool { return os.RemoveAll(d.jobDir(id)) == nil }, 10*time.Second, 10*time.Millisecond)
}

func TestLookupJob(t *testing.T) {
	dir := t.TempDir()
	ended := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	kept := sched.Record{ID: 14, State: sched.Failed, Description: "tests", After: 13, Attempt: 1,
		Submitted: ended.Add(-3 * time.Minute), Started: ended.Add(-time.Minute), Ended: ended, Exit: &sched.Exit{Code: 7}}
	folder := func(id sched.JobID) string {
		t.Helper()
		require.NoError(t, os.MkdirAll(sched.JobDir(dir, id), 0o700))
		return sched.JobDir(dir, id)
	}
	folder(14)
	_, err := sched.WriteResult(dir, kept)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(folder(15), sched.ResultFile), []byte("{torn"), 0o600))
	folder(16) // of a job with no result
	listed := func(ids ...sched.JobID) []core.JobView {
		var jobs []core.JobView
		for _, id := range ids {
			jobs = append(jobs, core.JobView{ID: id, State: sched.Running, Description: "listed"})
		}
		return jobs
	}

	for _, tc := range []struct {
		name  string
		queue core.QueueView
		id    sched.JobID
		state sched.State // of the view found; "" for none
		why   string      // the error's text, whole
	}{
		{"listed, before a result in its folder", core.QueueView{NextID: 20, Jobs: listed(14)}, 14, sched.Running, ""},
		{"kept", core.QueueView{NextID: 20, Jobs: listed(19)}, 14, sched.Failed, ""},
		{"kept, on a daemon that doesn't give the next ID", core.QueueView{Jobs: listed(19)}, 14, sched.Failed, ""},
		{"the next ID, never issued", core.QueueView{NextID: 20, Jobs: listed(19)}, 20, "", "there is no job 20"},
		{"zero, which no job is given", core.QueueView{NextID: 20, Jobs: listed(19)}, 0, "", "there is no job 0"},
		{"zero, on an older daemon that lists jobs", core.QueueView{Jobs: listed(19)}, 0, "", "there is no job 0"},
		{"below zero", core.QueueView{NextID: 20, Jobs: listed(19)}, -1, "", "there is no job -1"},
		{"below zero, on an older daemon that lists jobs", core.QueueView{Jobs: listed(19)}, -1, "", "there is no job -1"},
		{"the first ID, gone", core.QueueView{NextID: 20, Jobs: listed(19)}, 1, "", goneText},
		{"the first ID, gone, on an older daemon that lists jobs", core.QueueView{Jobs: listed(19)}, 1, "", goneText},
		{"gone", core.QueueView{NextID: 20, Jobs: listed(19)}, 12, "", "job 12 is no longer kept: its record and log are gone, and this says nothing of how it ended"},
		{"gone, with a folder that holds no result", core.QueueView{NextID: 20}, 16, "", "job 16 is no longer kept: its record and log are gone, and this says nothing of how it ended"},
		{"gone, while the queue is paused for another reason", core.QueueView{NextID: 20, Paused: "scheduler.cpus is 5000"}, 12, "",
			"job 12 is no longer kept: its record and log are gone, and this says nothing of how it ended"},
		{"an older daemon that lists a later job", core.QueueView{Jobs: listed(19)}, 12, "",
			"job 12 is no longer kept: its record and log are gone, and this says nothing of how it ended"},
		{"an older daemon that lists a later job, paused", core.QueueView{Jobs: listed(19), Paused: "scheduler.cpus is 5000"}, 12, "",
			"job 12 is no longer kept: its record and log are gone, and this says nothing of how it ended"},
		{"an older daemon that lists none later", core.QueueView{Jobs: listed(11)}, 12, "", "there is no job 12"},
		{"an older daemon with an empty list", core.QueueView{}, 12, "", "there is no job 12"},
		{"a list that didn't load, whatever the folder holds", core.QueueView{Paused: "jobs.json could not be loaded: torn"}, 14, "",
			"loom can't tell what became of job 14: jobs.json could not be loaded: torn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.queue.Dir = dir
			v, err := lookupJob(tc.queue, tc.id)
			if tc.why != "" {
				require.EqualError(t, err, tc.why)
				var noJob *noJobError
				assert.ErrorAs(t, err, &noJob)
				assert.Equal(t, strings.HasPrefix(tc.why, "loom can't tell"), cantTell(err))
				assert.Zero(t, v)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.id, v.ID)
			assert.Equal(t, tc.state, v.State)
		})
	}

	t.Run("a result that can't be read", func(t *testing.T) {
		_, err := lookupJob(core.QueueView{NextID: 20, Dir: dir}, 15)
		var noJob *noJobError
		require.ErrorAs(t, err, &noJob)
		assert.Regexp(t, `^job 15's result can't be read: parse .*/15/record\.json: `, err.Error())
		assert.NotContains(t, err.Error(), "no longer kept")
		assert.True(t, cantTell(err))
	})
	t.Run("a kept result's times, exit and log", func(t *testing.T) {
		v, err := lookupJob(core.QueueView{NextID: 20, Dir: dir}, 14)
		require.NoError(t, err)
		assert.Equal(t, core.JobViewOf(dir, kept), v)
		assert.Equal(t, filepath.Join(dir, "14", "output.log"), v.LogPath)
	})
}

// Only a job whose exit record says that it ran has an output to miss, and
// only when no log was there to read.
func TestOutputGone(t *testing.T) {
	began := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		job  core.JobView
		ran  bool
	}{
		{"done", core.JobView{State: sched.Done, Started: began, Exit: &sched.Exit{}}, true},
		{"failed", core.JobView{State: sched.Failed, Started: began, Exit: &sched.Exit{Code: 3}}, true},
		{"killed", core.JobView{State: sched.Failed, Started: began, Exit: &sched.Exit{Code: -1, Signal: "SIGKILL"}}, true},
		{"cancelled while it ran", core.JobView{State: sched.Cancelled, Started: began, Exit: &sched.Exit{Code: -1, Signal: "SIGTERM"}}, true},
		{"cancelled while it waited", core.JobView{State: sched.Cancelled}, false},
		{"cancelled before its worker had started it", core.JobView{State: sched.Cancelled, Started: began}, false},
		{"could not start", core.JobView{State: sched.Failed, Started: began, Exit: &sched.Exit{Code: 127, Error: "exec: no such file"}}, false},
		{"lost", core.JobView{State: sched.Lost, Started: began}, false},
		{"running", core.JobView{State: sched.Running, Started: began}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.ran, outputGone(tc.job, false), "without its log")
			assert.False(t, outputGone(tc.job, true), "with its log")
		})
	}
}

// A daemon whose jobs.json can't be loaded lists nothing, which says nothing
// of any job.
func TestJobCmds_AListThatDidNotLoadSaysNothingOfAJob(t *testing.T) {
	isolateWorkspaces(t)
	t.Setenv(claudemod.EnvLaunch, "")
	global, err := config.GetGlobalConfigDir()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(global, "jobs"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(global, "jobs", "jobs.json"), []byte("{torn"), 0o600))
	serveDaemon(t, "true")

	_, errOut, err := runJob(t, "wait", "14")
	assert.Equal(t, 125, exitCode(t, err))
	assert.Regexp(t, `(?m)^loom: loom can't tell what became of job 14: jobs\.json could not be loaded: .+$`, errOut)

	_, _, err = runJob(t, "logs", "14")
	require.ErrorContains(t, err, "loom can't tell what became of job 14: jobs.json could not be loaded: ")
}

// A job that left the list is read from its folder: its whole log, how it
// ended, and its own exit code.
func TestJobCmds_ReadAKeptResult(t *testing.T) {
	d, dir := rejoinFixture(t)
	ends := []struct {
		script string
		code   int
		line   string
	}{
		{"exit 0", 0, `^loom: job 1 done in \S+ \(exit 0\)\n$`},
		{"exit 7", 7, `^loom: job 2 failed in \S+ \(exit 7\)\n$`},
		{"kill -KILL $$", 137, `^loom: job 3 was killed by SIGKILL after \S+\n$`},
	}
	for i, end := range ends {
		_, _, err := runJob(t, "submit", "-d", "job", "--no-notify", "--", "sh", "-c", jobScript("echo one; echo two; echo three; "+end.script), "sh", dir)
		require.NoError(t, err)
		d.waitFinished(t, sched.JobID(i+1))
	}
	d.leaves(t, 1, 2, 3)

	for i, end := range ends {
		id := string(rune('1' + i))
		out, errOut, err := runJob(t, "wait", id)
		if end.code == 0 {
			assert.NoError(t, err)
		} else {
			assert.Equal(t, end.code, exitCode(t, err))
		}
		assert.Equal(t, "one\ntwo\nthree\n", out)
		assert.Regexp(t, end.line, errOut)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"logs", "2"}, "one\ntwo\nthree\n"},
		{[]string{"logs", "--tail", "2", "2"}, "two\nthree\n"},
		{[]string{"logs", "-f", "2"}, "one\ntwo\nthree\n"},
		{[]string{"logs", "-f", "--tail", "1", "2"}, "three\n"},
	} {
		out, errOut, err := runJob(t, tc.args...)
		require.NoError(t, err, tc.args)
		assert.Equal(t, tc.want, out, tc.args)
		assert.Empty(t, errOut, tc.args)
	}

	t.Run("without its log", func(t *testing.T) { // a removal cut short
		require.NoError(t, os.Remove(filepath.Join(d.jobDir(2), sched.LogFile)))
		out, errOut, err := runJob(t, "wait", "2")
		assert.Equal(t, 7, exitCode(t, err))
		assert.Empty(t, out)
		const goneLine = "loom: job 2's output is gone\n"
		assert.Regexp(t, "^"+goneLine+ends[1].line[1:], errOut)
		for _, args := range [][]string{{"logs", "2"}, {"logs", "-f", "2"}} {
			out, errOut, err := runJob(t, args...)
			require.NoError(t, err, args)
			assert.Empty(t, out, args)
			assert.Equal(t, goneLine, errOut, args)
		}
	})
	t.Run("gone, and never issued", func(t *testing.T) {
		d.forget(t, 1)
		for id, want := range map[string]string{"1": goneText, "99": "there is no job 99"} {
			out, errOut, err := runJob(t, "wait", id)
			assert.Equal(t, 125, exitCode(t, err))
			assert.Empty(t, out)
			assert.Equal(t, "loom: "+want+"\n", errOut)
			for _, args := range [][]string{{"logs", id}, {"logs", "-f", id}} {
				_, _, err := runJob(t, args...)
				require.EqualError(t, err, want, args)
				assert.Equal(t, 1, flowExit(err), args)
			}
		}
	})
}

// A job that ends and leaves the list while the daemon is away from its
// follower is followed to its end all the same.
func TestJobFollow_AJobThatLeftTheListWhileAway(t *testing.T) {
	for _, tc := range follows {
		t.Run(tc.name, func(t *testing.T) {
			d, dir := rejoinFixture(t)
			r, f := startFollow(t, d, tc.args, dir, "echo up; await end; echo down; exit 7", "up\n")
			r.stop()
			r.waitRefused(t)
			open(t, dir, "end")
			d.waitFinished(t, 1)
			d.leaves(t, 1)
			r.start()

			f.endsWith(tc.ownCode)
			assert.Equal(t, "up\ndown\n", f.out.String())
			f.saidOnce()
		})
	}
	t.Run("in a later attempt", func(t *testing.T) {
		d, dir := rejoinFixture(t)
		r, f := startFollow(t, d, nil, dir, requeuedScript, "first 1\n")
		r.stop()
		r.waitRefused(t)
		open(t, dir, "more")
		d.waitLog(t, 1, "first 2\n")
		requeue(t, d)
		open(t, dir, "end")
		d.waitFinished(t, 1)
		d.leaves(t, 1)
		r.start()

		f.endsWith(7)
		f.assertRequeueOrder()
	})
}

// A follower that comes to its job's log only when that has gone says so, and
// one that had it open has printed it.
func TestJobFollow_ALogThatGoes(t *testing.T) {
	const goneLine = "loom: job 1's output is gone\n"
	ended := func(want string) string { return want + `loom: job 1 failed in \S+ \(exit 7\)\n$` }
	remove := func(t *testing.T, d *testDaemon, id sched.JobID) {
		t.Helper()
		require.NoError(t, os.Remove(filepath.Join(d.jobDir(id), sched.LogFile)))
	}
	t.Run("before run opened it", func(t *testing.T) {
		d, dir := chainFixture(t)
		f, release := heldFollower(t, runAfter(dir, "echo out; exit 7"))
		_, errOut, err := runJob(t, "logs", "2")
		require.NoError(t, err)
		assert.Empty(t, errOut, "a job still held has no log yet")
		open(t, dir, "built")
		d.waitFinished(t, 2)
		remove(t, d, 2)
		release()
		f.endsWith(7)
		assert.Empty(t, f.out.String())
		assert.Regexp(t, `\nloom: job 2's output is gone\nloom: job 2 failed in \S+ \(exit 7\)\n$`, f.errOut.String())
	})
	t.Run("while it is open", func(t *testing.T) {
		d, dir := rejoinFixture(t)
		_, f := startFollow(t, d, []string{"wait", "1"}, dir, "echo up; await end; echo down; exit 7", "up\n")
		remove(t, d, 1)
		open(t, dir, "end")
		f.endsWith(7)
		assert.Equal(t, "up\ndown\n", f.out.String())
		assert.Regexp(t, ended(""), f.errOut.String())
		assert.NotContains(t, f.errOut.String(), goneLine)
	})
	t.Run("of the attempt after the open one", func(t *testing.T) {
		d, dir := rejoinFixture(t)
		r, f := startFollow(t, d, nil, dir, requeuedScript, "first 1\n")
		r.stop()
		r.waitRefused(t)
		open(t, dir, "more")
		d.waitLog(t, 1, "first 2\n")
		requeue(t, d)
		open(t, dir, "end")
		d.waitFinished(t, 1)
		remove(t, d, 1)
		r.start()
		f.endsWith(7)
		assert.Equal(t, "first 1\nfirst 2\n", f.out.String())
		assert.Regexp(t, ended(goneLine), f.errOut.String())
	})
}

func TestFlowWait_ReadsAKeptResult(t *testing.T) {
	d, conf := flowJobsDaemon(t)
	_, _, err := runFlow(t, "wait", "start", "build", "--", "sh", "-c", "echo out; exit 7")
	require.NoError(t, err)
	d.waitFinished(t, 1)
	d.leaves(t, 1)

	out, errOut, err := runFlow(t, "wait", "wait", "build", "60")
	assert.Equal(t, 7, flowExit(err))
	assert.Equal(t, "done build exit 7\n", out)
	assert.Empty(t, errOut)
	b, err := os.ReadFile(filepath.Join(conf.state, "agent-wait", "build.log"))
	require.NoError(t, err)
	assert.Equal(t, "out\n", string(b))

	require.NoError(t, os.Remove(filepath.Join(d.jobDir(1), sched.LogFile)))
	out, errOut, err = runFlow(t, "wait", "wait", "build", "60")
	assert.Equal(t, 7, flowExit(err))
	assert.Equal(t, "done build exit 7\n", out)
	assert.Equal(t, "loom: job 1's output is gone\n", errOut)

	d.forget(t, 1)
	out, _, err = runFlow(t, "wait", "wait", "build", "60")
	assert.Equal(t, exitLost, flowExit(err))
	assert.Equal(t, "lost build: "+goneText+"\n", out)
}

// keptGates starts a story run of gates, the first of which waits until every
// job of the chain is queued, and has all their jobs end and leave the list
// before anything judged them.
func keptGates(t *testing.T, gates ...string) (*testDaemon, *fakeConf) {
	t.Helper()
	d, conf := flowJobsDaemon(t)
	latch := newGateLatch(t)
	conf.gates = nil
	var ids []sched.JobID
	for i, g := range gates {
		if i == 0 {
			g = latch.wait() + "; " + g
		}
		conf.gates = append(conf.gates, "RUN "+g)
		ids = append(ids, sched.JobID(i+1))
	}
	_, _, err := runFlow(t, "gates", "start", "--story", "abc")
	require.NoError(t, err)
	latch.open(t)
	for _, id := range ids {
		d.waitFinished(t, id)
	}
	d.leaves(t, ids...)
	return d, conf
}

func TestFlowGates_JudgesKeptResults(t *testing.T) {
	d, conf := keptGates(t, "echo fine", "echo bad; exit 3", "echo never")
	var table bytes.Buffer
	c := &client{Client: d.client, errOut: io.Discard, ctx: context.Background()}
	c.printRun(&table, readTestRun(t, conf, "story-abc"))
	assert.Regexp(t, `\n1 ended done: .*\n2 ended failed: .*\n3 ended cancelled: `, table.String(), "not judged yet")

	out, _, err := runFlow(t, "gates", "wait", "60")
	assert.Equal(t, 1, flowExit(err))
	assert.Regexp(t, `\n1 PASS: .*; echo fine\n`, out)
	assert.Regexp(t, `\n2 FAIL: echo bad; exit 3 \(job 2 failed in \S+ \(exit 3\); log \S+/gates/story-abc/2\.log\)\n`, out)
	assert.Contains(t, out, "\n3 SKIPPED: echo never (not run: gate 2 failed)\n")
	b, err := os.ReadFile(filepath.Join(conf.state, "gates", "story-abc", "1.log"))
	require.NoError(t, err)
	assert.Equal(t, "fine\n", string(b))
}

// A gate is judged by its output too: one that was done and whose log is gone
// passes nothing, and one of which nothing is left says so. One that failed
// needs none, since its exit code says it, and names no log.
func TestFlowGates_NothingPassesWithoutItsLog(t *testing.T) {
	d, _ := keptGates(t, "echo one", "echo two", "echo three; exit 3")
	for _, id := range []sched.JobID{2, 3} {
		require.NoError(t, os.Remove(filepath.Join(d.jobDir(id), sched.LogFile)))
	}
	d.forget(t, 1)

	out, _, err := runFlow(t, "gates", "wait", "60")
	assert.Equal(t, 1, flowExit(err))
	assert.Regexp(t, `\n1 FAIL \(infra\): .*; echo one \(`+goneText+`\)\n`, out)
	assert.Contains(t, out, "\n2 FAIL (infra): echo two (job 2 was done, but its output is gone, so the vacuous check can't run)\n")
	assert.Regexp(t, `\n3 FAIL: echo three; exit 3 \(job 3 failed in \S+ \(exit 3\); its output is gone\)\n`, out)
}

func TestFlowAgent_ReadsAKeptReport(t *testing.T) {
	d, conf, _ := agentFixture(t, "intermediate-dev")
	run := func(name, brief string, id sched.JobID) {
		t.Helper()
		_, _, err := runAgent(t, brief, "run", "intermediate-dev", "--name", name)
		require.NoError(t, err)
		d.waitFinished(t, id)
	}
	run("gone", "work", 1)
	run("kept", "work", 2)
	run("followed", "work", 3)
	run("broken", "BROKEN work", 4)
	d.leaves(t, 1, 2, 3, 4)
	d.forget(t, 1)

	out, _, err := runAgent(t, "", "wait", "gone", "60")
	assert.Equal(t, 1, flowExit(err))
	assert.Equal(t, "failed gone: "+goneText+"\n", out)

	out, _, err = runAgent(t, "", "wait", "kept", "60")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "done kept: DONE\n"), out)

	// An engine looks in the folder before it waits for a job's first view,
	// and names a kept log where the run left no report.
	defer func(w time.Duration) { jobWait = w }(jobWait)
	jobWait = 30 * time.Second
	began := time.Now()
	c := &cobra.Command{}
	c.SetContext(t.Context())
	fx := &runFX{c: c, agents: filepath.Join(conf.state, "agents"), out: io.Discard}
	r, err := fx.follow("followed")
	require.NoError(t, err)
	assert.Equal(t, "DONE", r.Status)
	r, err = fx.follow("broken")
	require.NoError(t, err)
	assert.Equal(t, agentFailed, r.Status)
	assert.Equal(t, filepath.Join(d.jobDir(4), sched.LogFile), r.Path)
	assert.Less(t, time.Since(began), jobWait)
}

// An agent whose job never was, followed by an engine: its wait for the view
// ends, and the reason is the lookup's.
func TestRunFX_FollowSaysWhichKindOfMissingAJobIs(t *testing.T) {
	_, conf, _ := agentFixture(t)
	defer func(w time.Duration) { jobWait = w }(jobWait)
	jobWait = 50 * time.Millisecond
	dir := filepath.Join(conf.state, "agents")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, saveAgentRun(dir, &agentRun{Schema: agentRunSchema, ID: "a", Role: "x", Status: agentRunning, Jobs: []agentJob{{ID: 99}}}))
	c := &cobra.Command{}
	c.SetContext(t.Context())
	fx := &runFX{c: c, agents: dir, out: io.Discard}

	r, err := fx.follow("a")
	require.NoError(t, err)
	assert.Equal(t, agentFailed, r.Status)
	assert.Equal(t, "there is no job 99", r.Why)
	assert.Empty(t, r.Path)
}

// unknowns are the two ways in which a command can't tell what became of job
// id, kept but not in the list: hide brings it about, and what it returns ends
// it. text is what is said meanwhile.
func unknowns(t *testing.T, d *testDaemon, id sched.JobID) map[string]struct {
	text string
	hide func() (show func())
} {
	t.Helper()
	r := restartableDaemon(t, d)
	record := filepath.Join(d.jobDir(id), sched.ResultFile)
	return map[string]struct {
		text string
		hide func() (show func())
	}{
		"a list that didn't load": {`loom can't tell what became of job \d+: jobs\.json could not be loaded: torn`, func() func() {
			r.joinThrough = editQueue(t, func(q *core.QueueView) { q.Jobs, q.NextID, q.Paused = nil, 0, "jobs.json could not be loaded: torn" })
			return func() { r.joinThrough = nil }
		}},
		"a result that can't be read": {`job \d+'s result can't be read: parse .+`, func() func() {
			kept, err := os.ReadFile(record)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(record, []byte("{torn"), 0o600))
			return func() { require.NoError(t, os.WriteFile(record, kept, 0o600)) }
		}},
	}
}

// What can't be told of a job now is no end of it: nothing is recorded, and a
// later wait reads the job.
func TestFlow_AJobNothingCanBeToldOfEndsNoRecord(t *testing.T) {
	t.Run("agent", func(t *testing.T) {
		d, conf, _ := agentFixture(t, "intermediate-dev")
		_, _, err := runAgent(t, "work", "run", "intermediate-dev", "--name", "dev")
		require.NoError(t, err)
		d.waitFinished(t, 1)
		d.leaves(t, 1)
		record := agentPath(filepath.Join(conf.state, "agents"), "dev")
		before, err := os.ReadFile(record)
		require.NoError(t, err)
		for name, u := range unknowns(t, d, 1) {
			show := u.hide()
			out, _, err := runAgent(t, "", "wait", "dev", "60")
			show()
			assert.Equal(t, exitNotRun, flowExit(err), name)
			require.Error(t, err, name)
			assert.Regexp(t, `^loom flow agent: `+u.text+`; the record is left as it is$`, err.Error())
			assert.Empty(t, out, name)
			after, err := os.ReadFile(record)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), name)
		}
		out, _, err := runAgent(t, "", "wait", "dev", "60")
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(out, "done dev: DONE\n"), out)
	})
	t.Run("gates", func(t *testing.T) {
		d, conf := keptGates(t, "echo one", "echo two")
		record := runPath(filepath.Join(conf.state, "gates"), "story-abc")
		before, err := os.ReadFile(record)
		require.NoError(t, err)
		for name, u := range unknowns(t, d, 2) {
			show := u.hide()
			out, _, err := runFlow(t, "gates", "wait", "60")
			show()
			assert.Equal(t, exitNotRun, flowExit(err), name)
			require.Error(t, err, name)
			assert.Regexp(t, `^loom flow gates: `+u.text+`; the record is left as it is$`, err.Error())
			assert.Empty(t, out, name)
			after, err := os.ReadFile(record)
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after), name)
		}
		out, _, err := runFlow(t, "gates", "wait", "60")
		require.NoError(t, err, out)
		assert.Contains(t, out, "ended: 2 PASS\n")
	})
	t.Run("step", func(t *testing.T) {
		d, _ := flowJobsDaemon(t)
		_, _, err := runFlow(t, "wait", "start", "build", "--", "sh", "-c", "echo out; exit 7")
		require.NoError(t, err)
		d.waitFinished(t, 1)
		d.leaves(t, 1)
		for name, u := range unknowns(t, d, 1) {
			show := u.hide()
			out, _, err := runFlow(t, "wait", "wait", "build", "60")
			show()
			assert.Equal(t, exitNotRun, flowExit(err), name)
			require.Error(t, err, name)
			assert.Regexp(t, `^loom flow wait: `+u.text+`$`, err.Error())
			assert.Empty(t, out, name)
		}
		out, _, err := runFlow(t, "wait", "wait", "build", "60")
		assert.Equal(t, 7, flowExit(err))
		assert.Equal(t, "done build exit 7\n", out)
	})
}

func TestDiscuss_SettlesAKeptTurnNobodyFollowed(t *testing.T) {
	e := discussFixture(t)
	e.managerRecord(t, "s1")
	first, job := e.discuss(t, "First?")
	e.d.waitFinished(t, job)
	e.d.leaves(t, job)

	e.discuss(t, "Second?")
	assert.Equal(t, "DONE", e.record(t, first).Status)
}
