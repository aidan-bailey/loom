package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLandQueue_ACheckThatCannotBeSubmittedStopsTheEntryAndPushesNothing(t *testing.T) {
	// One word with a space: the work queue's argv check refuses it at the
	// submit (sched.CheckCommand), before any job exists.
	rig := newLandqRig(t, landqChecksFile(landqCheck("broken", "no-such-program xyz")))
	old := rig.originMain()
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat"})

	rig.until("the stop", settled(id))

	e := rig.entry(id)
	assert.Equal(t, landq.Failed, e.State)
	assert.Equal(t, "run failed three times", e.StopReason)
	assert.Contains(t, e.StopDetail, "no-such-program xyz")
	assert.Contains(t, e.StopDetail, "one word with spaces", "the submit's own refusal")
	assert.Empty(t, e.Checks[0].Runs, "no job was recorded")
	assert.Equal(t, old, rig.originMain())
	assert.Zero(t, rig.pushedMain())
}

func TestLandQueue_ACheckJobCarriesItsClaimLocksAndTheDaemonsEnvironment(t *testing.T) {
	t.Setenv(config.EnvDaemonChild, "1")
	check := landqCheck("claimed", landqPass...)
	check["mem"], check["cpus"], check["locks"] = 2, 3, []string{"l1"}
	rig := newLandqRig(t, landqChecksFile(check))
	id := rig.add(landq.Add{Commit: rig.branch("feat", "a.txt", "a\n"), Branch: "feat", Key: "ADEVT-1"})

	rig.until("the check's job", func(q landq.Queue) bool {
		e, _ := q.Find(id)
		return len(e.Checks) == 1 && len(e.Checks[0].Runs) == 1
	})

	e := rig.entry(id)
	rec := wqRecord(t, rig.m, sched.JobID(e.Checks[0].Runs[0].Job))
	assert.Zero(t, rec.Owner, "the daemon's own job")
	assert.Equal(t, 2, rec.Claim.MemoryGB)
	assert.Equal(t, 3, rec.Claim.CPUs)
	assert.Equal(t, []string{"l1"}, rec.Locks)
	assert.Empty(t, rec.Placement, "it runs on this host")
	assert.Equal(t, filepath.Join(rig.repo, ".loom", "land-checks", "claimed"), rec.Cwd)
	assert.Equal(t, fmt.Sprintf("landq:%d:%d:%s:%s:1", rig.m.wsIDOf(rig.ws), id, e.Merge, "claimed"), rec.Key)
	assert.Equal(t, "land ADEVT-1: claimed", rec.Description)
	spec, err := sched.ReadSpec(rig.m.queue.jobDir(rec.ID))
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(spec.Env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }))
	assert.False(t, slices.ContainsFunc(spec.Env, func(kv string) bool { return strings.HasPrefix(kv, config.EnvDaemonChild+"=") }),
		"the job is no child of the daemon's own")
}

func TestLandqSubmit_CutsTheDescriptionToTheQueuesLimit(t *testing.T) {
	m := wqLiveModel(t)
	ws := landqWorkspace(t, t.TempDir(), t.TempDir(), true)
	m.SetWorkspacesForTest(ws)
	require.NoError(t, os.MkdirAll(landqCheckDir(ws.configDir(), "c"), 0o755))
	e := landq.Entry{ID: 1, Branch: strings.Repeat("b", 250), Merge: strings.Repeat("a", 40)}
	c := landq.CheckRun{Check: landq.Check{Name: "c", Command: landqPass, Mem: 1}}

	id, err := m.landqSubmit(ws, e, c, 1)
	require.NoError(t, err)

	desc := wqRecord(t, m, id).Description
	assert.LessOrEqual(t, utf8.RuneCountInString(desc), 200)
	assert.True(t, strings.HasPrefix(desc, "land bbb"), desc)
	assert.True(t, strings.HasSuffix(desc, ": c"), desc)
}

func TestLandqChecksBusy_OnlyAnUnfinishedJobInACheckoutHoldsTheSync(t *testing.T) {
	m := wqModel(t)
	configDir := t.TempDir()
	job := func(id sched.JobID, state sched.State, cwd string) sched.Record {
		return sched.Record{ID: id, Order: int64(id), Description: "x", Argv: landqPass, Cwd: cwd, State: state}
	}
	assert.False(t, m.landqChecksBusy(configDir), "no job at all")

	m.queue.store.Jobs = []sched.Record{
		job(1, sched.Running, filepath.Join(configDir, "land-checks-old", "race")),
		job(2, sched.Running, filepath.Join(t.TempDir(), "land-checks", "race")),
		job(3, sched.Done, landqCheckDir(configDir, "race")),
		job(4, sched.Cancelled, landqCheckDir(configDir, "lint")),
	}
	assert.False(t, m.landqChecksBusy(configDir), "finished jobs, and running ones in other folders, hold nothing")

	for _, state := range []sched.State{sched.Held, sched.Queued, sched.Running} {
		m.queue.store.Jobs = append(m.queue.store.Jobs[:4], job(5, state, landqCheckDir(configDir, "race")))
		assert.True(t, m.landqChecksBusy(configDir), "a %s job in a check's checkout", state)
	}
}

func TestLandqChecksBusy_AWorkQueueItCannotSeeHoldsTheSync(t *testing.T) {
	configDir := t.TempDir()

	m := wqModel(t)
	require.False(t, m.landqChecksBusy(configDir), "a loaded, empty queue holds nothing")
	m.queue.loadErr = errors.New("jobs.json: unexpected end of JSON input")
	assert.True(t, m.landqChecksBusy(configDir), "a queue whose file did not load may hide a running check")

	unready := wqModel(t)
	unready.queue.dir = ""
	assert.True(t, unready.landqChecksBusy(configDir), "a queue not ready yet may hide a running check")
}
