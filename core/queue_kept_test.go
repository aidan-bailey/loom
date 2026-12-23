package core

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wqEndedAt is wqEnded, its end min minutes past wqEnded's.
func wqEndedAt(id sched.JobID, min int) sched.Record {
	rec := wqEnded(id, 0)
	rec.Ended = rec.Ended.Add(time.Duration(min) * time.Minute)
	return rec
}

// wqFolder fills job id's folder under the jobs directory dir with what a
// finished job's can hold beside its result: a log of size bytes, the shim's
// files, an earlier attempt and a remote job's sources.
func wqFolder(t *testing.T, dir string, id sched.JobID, size int64) {
	t.Helper()
	jobDir := sched.JobDir(dir, id)
	for _, name := range []string{
		sched.SpecFile, sched.LogFile, sched.LockFile, sched.StartedFile, sched.ExitFile,
		filepath.Join("attempt-1", sched.LogFile), filepath.Join(remoteSourceDir, "0", "changes.patch"),
	} {
		path := filepath.Join(jobDir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	}
	require.NoError(t, os.Truncate(filepath.Join(jobDir, sched.LogFile), size)) // sparse: it takes no disk
}

// wqTree is every path in job id's folder under dir, nil when it is gone.
func wqTree(t *testing.T, dir string, id sched.JobID) []string {
	t.Helper()
	var paths []string
	root := sched.JobDir(dir, id)
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err == nil && path != root {
			paths = append(paths, strings.TrimPrefix(path, root+string(filepath.Separator)))
		}
		return err
	})
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	return paths
}

// wqResultOnly is what a stripped folder holds.
var wqResultOnly = []string{sched.LogFile, sched.ResultFile}

// wqListed is the IDs in the queue's list, in store order.
func wqListed(m *Model) []sched.JobID {
	var ids []sched.JobID
	for _, rec := range m.queue.store.Jobs {
		ids = append(ids, rec.ID)
	}
	return ids
}

// wqSaved is the IDs jobs.json lists.
func wqSaved(t *testing.T, m *Model) []sched.JobID {
	t.Helper()
	saved, err := sched.LoadStore(m.queue.dir)
	require.NoError(t, err)
	var ids []sched.JobID
	for _, rec := range saved.Jobs {
		ids = append(ids, rec.ID)
	}
	return ids
}

// wqKeepOne is a model with keep_finished 1 and the finished jobs 1 to n, each
// ended after the one before, with full folders: all but the last may go.
func wqKeepOne(t *testing.T, n int) *Model {
	t.Helper()
	m := wqModel(t)
	wqConfig(t, m, `{"keep_finished": 1}`)
	for id := sched.JobID(1); id <= sched.JobID(n); id++ {
		wqSeed(t, m, wqEndedAt(id, int(id)))
		wqFolder(t, m.queue.dir, id, 5)
	}
	m.refreshPolicy()
	return m
}

// wqLoggedFor counts the log records of event whose line holds marker: the log
// file is shared by the package's tests, so a test's temp dir picks out its own.
func wqLoggedFor(t *testing.T, event, marker string) int {
	t.Helper()
	data, err := os.ReadFile(log.LogFilePath())
	require.NoError(t, err)
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, event) && strings.Contains(line, marker) {
			n++
		}
	}
	return n
}

func TestJobQueue_AJobLeavesTheListOnceItsResultIsWritten(t *testing.T) {
	m := wqKeepOne(t, 2)
	dir, rec := m.queue.dir, wqRecord(t, m, 1)
	full := wqTree(t, dir, 1)

	m.afterSettle()
	assert.Equal(t, []sched.JobID{1, 2}, wqListed(m), "nothing is written yet")
	assert.Equal(t, full, wqTree(t, dir, 1), "the loop writes nothing itself")

	jobs := m.Drain().Jobs
	require.Len(t, jobs, 1, "one job writes them all")
	written := jobs[0]()
	assert.FileExists(t, filepath.Join(m.queue.jobDir(1), sched.ResultFile))
	assert.Equal(t, []sched.JobID{1, 2}, wqListed(m), "written, and the model hasn't heard")

	m.Deliver(written)
	assert.Equal(t, []sched.JobID{2}, wqListed(m))
	assert.Equal(t, []sched.JobID{2}, wqSaved(t, m))
	assert.FileExists(t, filepath.Join(m.queue.jobDir(1), sched.SpecFile), "the strip is a job of its own")

	wqPump(t, m)
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 1))
	got, err := sched.ReadResult(dir, 1)
	require.NoError(t, err)
	assert.Equal(t, rec, got)
	assert.Equal(t, full, wqTree(t, dir, 2), "a listed job's folder isn't touched")
	assert.EqualError(t, m.queue.missing(1), "job 1 has finished")
}

func TestJobQueue_AJobWhoseResultCantBeWrittenStaysListed(t *testing.T) {
	m := wqKeepOne(t, 3)
	dir := m.queue.dir
	inTheWay := filepath.Join(m.queue.jobDir(1), sched.ResultFile)
	require.NoError(t, os.MkdirAll(filepath.Join(inTheWay, "x"), 0o700))
	before := wqTree(t, dir, 1)

	m.afterSettle()
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{1, 3}, wqListed(m), "job 2 went, job 1 has no result")
	assert.Equal(t, []sched.JobID{1, 3}, wqSaved(t, m))
	assert.Equal(t, before, wqTree(t, dir, 1), "and keeps everything")
	assert.Equal(t, 1, wqLoggedFor(t, "queue.result_write_failed", dir), "the log says why, once")

	require.NoError(t, os.RemoveAll(inTheWay))
	m.afterSettle()
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{3}, wqListed(m), "the next job that ends tries again")
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 1))
	assert.Equal(t, 1, wqLoggedFor(t, "queue.result_write_failed", dir))
}

func TestJobQueue_AJobWhoseFolderIsGoneLeavesTheList(t *testing.T) {
	m := wqKeepOne(t, 2)
	require.NoError(t, os.RemoveAll(m.queue.jobDir(1)))

	m.afterSettle()
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{2}, wqListed(m))
	assert.Equal(t, []sched.JobID{2}, wqSaved(t, m))
	assert.NoDirExists(t, m.queue.jobDir(1), "it isn't made again")
	assert.EqualError(t, m.queue.missing(1), sched.GoneJobText(1))
}

// While a result is written the reason to let its job go can end. The delivery
// asks again.
func TestJobQueue_AJobThatMayNoLongerGoStaysListed(t *testing.T) {
	m := wqKeepOne(t, 3)
	dir := m.queue.dir
	m.afterSettle()
	jobs := m.Drain().Jobs
	require.Len(t, jobs, 1)
	written := jobs[0]()
	wqConfig(t, m, `{"keep_finished": 2}`)
	m.refreshPolicy()

	m.Deliver(written)
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{2, 3}, wqListed(m), "job 2 stays now, and job 1 may go as before")
	assert.Contains(t, wqTree(t, dir, 2), sched.SpecFile, "a listed job's folder isn't stripped")
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 1))

	wqConfig(t, m, `{"keep_finished": 1}`)
	m.refreshPolicy()
	m.afterSettle()
	wqPump(t, m)
	assert.Equal(t, []sched.JobID{3}, wqListed(m), "it goes once it may")
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 2))
}

func TestJobQueue_AJobThatGainsAFollowerWhileItsResultIsWrittenStaysListed(t *testing.T) {
	m := wqKeepOne(t, 2)
	m.afterSettle()
	jobs := m.Drain().Jobs
	require.Len(t, jobs, 1)
	follower := wqSubmitAfter(t, m, 1, "sleep", "30")
	m.Drain() // its start is never run here

	m.Deliver(jobs[0]())
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{1, 2, follower.ID}, wqListed(m))
	assert.Contains(t, wqTree(t, m.queue.dir, 1), sched.SpecFile, "and its folder is whole")
}

func TestJobQueue_AResultIsWrittenOnceHoweverOftenJobsEnd(t *testing.T) {
	m := wqKeepOne(t, 3)
	writes := map[sched.JobID]int{}
	m.afterSettle()
	m.afterSettle()
	for _, j := range m.Drain().Jobs {
		r := j()
		if w, ok := r.(resultsWritten); ok {
			for _, one := range w.writes {
				writes[one.id]++
			}
		}
		m.Deliver(r)
	}
	wqPump(t, m)

	assert.Equal(t, map[sched.JobID]int{1: 1, 2: 1}, writes)
	assert.Equal(t, []sched.JobID{3}, wqListed(m))
	assert.Empty(t, m.queue.writing)
}

// A listed job's folder is never stripped, whatever the index says.
func TestJobQueue_TheIndexNeverOutranksTheList(t *testing.T) {
	m := wqKeepOne(t, 1)
	before := wqTree(t, m.queue.dir, 1)
	_, err := sched.WriteResult(m.queue.dir, wqRecord(t, m, 1))
	require.NoError(t, err)
	m.queue.kept[1] = sched.Kept{Record: wqRecord(t, m, 1), Unclean: true}
	m.queue.keptMoved = true

	require.NoError(t, m.saveQueue())
	wqPump(t, m)

	assert.ElementsMatch(t, append(before, sched.ResultFile), wqTree(t, m.queue.dir, 1))
	assert.Empty(t, m.queue.kept)
}

func TestJobQueue_TheOldestResultGoesOnceTheyPassTheLimit(t *testing.T) {
	m := wqKeepOne(t, 3)
	dir := m.queue.dir
	wqFolder(t, dir, 1, 300<<20)
	wqFolder(t, dir, 2, 300<<20)

	m.afterSettle()
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{3}, wqListed(m))
	assert.NoDirExists(t, m.queue.jobDir(1), "600 MB is over the limit")
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 2), "300 MB isn't")
	assert.EqualError(t, m.queue.missing(1), sched.GoneJobText(1))
	assert.EqualError(t, m.queue.missing(2), "job 2 has finished")
}

func TestTrimKept(t *testing.T) {
	kept := func(id sched.JobID, min int, size int64) sched.Kept {
		return sched.Kept{Record: wqEndedAt(id, min), Bytes: size}
	}
	for _, tc := range []struct {
		name string
		kept []sched.Kept
		want []sched.JobID
	}{
		{"none", nil, nil},
		{"at both limits", []sched.Kept{kept(1, 1, 40), kept(2, 2, 40), kept(3, 3, 20)}, nil},
		{"one too many: the oldest end, whatever its ID", []sched.Kept{kept(1, 4, 1), kept(2, 1, 1), kept(3, 2, 1), kept(4, 3, 1)}, []sched.JobID{2}},
		{"equal ends: by ID", []sched.Kept{kept(4, 1, 1), kept(3, 1, 1), kept(2, 1, 1), kept(1, 1, 1), kept(5, 1, 1)}, []sched.JobID{1, 2}},
		{"too many bytes: the oldest until they fit", []sched.Kept{kept(1, 1, 10), kept(2, 2, 10), kept(3, 3, 95)}, []sched.JobID{1, 2}},
		{"as many bytes as may stay on its own", []sched.Kept{kept(1, 1, 100)}, nil},
		{"over the bytes on its own: it alone goes, the newest too", []sched.Kept{kept(1, 1, 30), kept(2, 2, 30), kept(3, 3, 101)}, []sched.JobID{3}},
		{"over the bytes on its own, and the rest too many still", []sched.Kept{kept(1, 1, 60), kept(2, 2, 60), kept(3, 3, 101)}, []sched.JobID{3, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := map[sched.JobID]sched.Kept{}
			for _, k := range tc.kept {
				index[k.Record.ID] = k
			}
			assert.Equal(t, tc.want, trimKept(index, 3, 100))
			assert.Len(t, index, len(tc.kept), "the index is the caller's")
		})
	}
}

// The boot tests stand a directory in the state a stop between two steps
// leaves it in, and boot over it.

// wqStopped is the jobs directory of a stopped daemon under the returned
// global dir: jobs.json lists the given jobs, each with a full folder, and
// keep_finished is 1.
func wqStopped(t *testing.T, next sched.JobID, listed ...sched.Record) (global, dir string) {
	t.Helper()
	old := wqModel(t)
	wqConfig(t, old, `{"keep_finished": 1}`)
	for _, rec := range listed {
		wqSeed(t, old, rec)
		wqFolder(t, old.queue.dir, rec.ID, 5)
	}
	old.queue.store.NextID = next
	require.NoError(t, old.saveQueue())
	return old.queue.cfgDir, old.queue.dir
}

func TestJobQueue_ABootAfterAStopBeforeTheJobLeftTheList(t *testing.T) {
	global, dir := wqStopped(t, 3, wqEndedAt(1, 1), wqEndedAt(2, 2))
	_, err := sched.WriteResult(dir, wqEndedAt(1, 1))
	require.NoError(t, err)
	before := wqTree(t, dir, 1)

	m := wqRestart(t, global)
	wqPump(t, m)

	assert.Equal(t, []sched.JobID{1, 2}, wqListed(m))
	assert.Equal(t, before, wqTree(t, dir, 1), "it is listed: nothing is stripped")
	assert.Empty(t, m.queue.kept)

	m.afterSettle()
	wqPump(t, m)
	assert.Equal(t, []sched.JobID{2}, wqListed(m), "retention goes on as usual")
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 1))
}

func TestJobQueue_ABootFinishesAStrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		left []string // what the stopped strip had already removed
	}{
		{"not begun", nil},
		{"half done", []string{sched.SpecFile, sched.LockFile, "attempt-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			global, dir := wqStopped(t, 3, wqEndedAt(2, 2))
			wqFolder(t, dir, 1, 5)
			_, err := sched.WriteResult(dir, wqEndedAt(1, 1))
			require.NoError(t, err)
			for _, name := range tc.left {
				require.NoError(t, os.RemoveAll(filepath.Join(sched.JobDir(dir, 1), name)))
			}
			listed := wqTree(t, dir, 2)

			m := wqRestart(t, global)
			wqPump(t, m)

			assert.Equal(t, wqResultOnly, wqTree(t, dir, 1))
			assert.EqualError(t, m.queue.missing(1), "job 1 has finished")
			assert.Equal(t, listed, wqTree(t, dir, 2), "a listed job's folder isn't touched")
		})
	}
}

// wqResults leaves the results of jobs 1 and 2 in dir, stripped, each with a
// log of 300 MB: together they are over the limit.
func wqResults(t *testing.T, dir string) {
	t.Helper()
	for id := sched.JobID(1); id <= 2; id++ {
		wqFolder(t, dir, id, 300<<20)
		_, err := sched.WriteResult(dir, wqEndedAt(id, int(id)))
		require.NoError(t, err)
		require.NoError(t, sched.StripJobDir(dir, id))
	}
}

func TestJobQueue_ABootFinishesATrim(t *testing.T) {
	global, dir := wqStopped(t, 4, wqEndedAt(3, 3))
	wqResults(t, dir)

	m := wqRestart(t, global)
	wqPump(t, m)

	assert.NoDirExists(t, sched.JobDir(dir, 1))
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 2))
	assert.EqualError(t, m.queue.missing(1), sched.GoneJobText(1))
	assert.EqualError(t, m.queue.missing(2), "job 2 has finished")
}

// The limit on the count, as the daemon applies it. The results hold a record
// and no log, which is also what a removal cut short leaves: the next boot
// still counts one, and removes it once it is past the limit.
func TestJobQueue_ABootKeepsTheNewest500Results(t *testing.T) {
	global, dir := wqStopped(t, 502)
	for id := sched.JobID(1); id <= 501; id++ {
		// Not sched.WriteResult, whose fsync is slow 501 times over on a disk.
		data, err := json.Marshal(map[string]any{"version": 1, "record": wqEndedAt(id, int(id))})
		require.NoError(t, err)
		require.NoError(t, os.Mkdir(sched.JobDir(dir, id), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(sched.JobDir(dir, id), sched.ResultFile), data, 0o600))
	}

	m := wqRestart(t, global)
	wqPump(t, m)

	assert.Len(t, m.queue.kept, 500)
	assert.NoDirExists(t, sched.JobDir(dir, 1), "the oldest is one too many")
	assert.Equal(t, []string{sched.ResultFile}, wqTree(t, dir, 2), "the next is within the limit")
}

// The trim removes a whole folder, so it proves the folder a result's again
// just before: one whose record.json has gone since the index was read stays.
func TestJobQueue_ATrimLeavesAFolderWithNoRecord(t *testing.T) {
	global, dir := wqStopped(t, 4, wqEndedAt(3, 3))
	wqResults(t, dir)
	m := wqRestart(t, global)
	require.NoError(t, os.Remove(filepath.Join(sched.JobDir(dir, 1), sched.ResultFile)))

	wqPump(t, m)

	assert.Equal(t, []string{sched.LogFile}, wqTree(t, dir, 1))
}

// With jobs.json gone no job is listed, and only a record.json tells a kept
// result from the folder of a job that may still run.
func TestJobQueue_ABootWithNoJobsFileTouchesNoFolderWithoutARecord(t *testing.T) {
	global, dir := wqStopped(t, 4)
	require.NoError(t, os.Remove(filepath.Join(dir, sched.StoreFile)))
	wqFolder(t, dir, 1, 5) // a running job's
	require.NoError(t, os.Remove(filepath.Join(sched.JobDir(dir, 1), sched.ExitFile)))
	wqFolder(t, dir, 2, 5) // a finished job's, whose result was never written
	wqFolder(t, dir, 3, 5) // a result
	_, err := sched.WriteResult(dir, wqEndedAt(3, 3))
	require.NoError(t, err)
	running, finished := wqTree(t, dir, 1), wqTree(t, dir, 2)

	m := wqRestart(t, global)
	wqPump(t, m)
	require.NoError(t, m.saveQueue())
	wqPump(t, m)

	assert.Equal(t, running, wqTree(t, dir, 1))
	assert.Equal(t, finished, wqTree(t, dir, 2))
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 3), "the ordinary case still goes on")
	assert.Zero(t, wqLoggedFor(t, "queue.results_load_failed", dir), "a live job's folder is no failure")
}

// A record.json this build can't read is left alone, said in the log, and
// keeps no other result from being read.
func TestJobQueue_ABootSaysOnceWhichResultsItCantRead(t *testing.T) {
	global, dir := wqStopped(t, 4)
	for id := sched.JobID(1); id <= 3; id++ {
		wqFolder(t, dir, id, 5)
	}
	for id, body := range map[sched.JobID]string{1: `{"version": 1, "rec`, 2: `{"version": 2, "record": [1]}`} {
		require.NoError(t, os.WriteFile(filepath.Join(sched.JobDir(dir, id), sched.ResultFile), []byte(body), 0o600))
	}
	_, err := sched.WriteResult(dir, wqEndedAt(3, 3))
	require.NoError(t, err)
	torn, newer := wqTree(t, dir, 1), wqTree(t, dir, 2)

	m := wqRestart(t, global)
	wqPump(t, m)

	assert.Equal(t, 1, wqLoggedFor(t, "queue.results_load_failed", dir), "one warning, not one a folder")
	assert.Equal(t, 1, wqLoggedFor(t, `failed=2 first_err="job 1's result: `, dir), "how many, and the first")
	assert.Equal(t, torn, wqTree(t, dir, 1))
	assert.Equal(t, newer, wqTree(t, dir, 2))
	assert.EqualError(t, m.queue.missing(1), sched.GoneJobText(1))
	assert.EqualError(t, m.queue.missing(3), "job 3 has finished", "the good result is used")
	assert.Equal(t, wqResultOnly, wqTree(t, dir, 3))
}

func TestJobQueue_ABootThatCantReadJobsFileTouchesNoFolder(t *testing.T) {
	global, dir := wqStopped(t, 3)
	require.NoError(t, os.WriteFile(filepath.Join(dir, sched.StoreFile), []byte("{not json"), 0o600))
	wqFolder(t, dir, 1, 5)
	_, err := sched.WriteResult(dir, wqEndedAt(1, 1))
	require.NoError(t, err)
	before := wqTree(t, dir, 1)

	m := wqRestart(t, global)
	wqPump(t, m)

	assert.Equal(t, before, wqTree(t, dir, 1), "the list may hold job 1")
	assert.Empty(t, m.queue.kept)
}

// What the daemon says of a job that isn't in the list, by what it knows of it
// (the design's table).
func TestJobQueue_WhatIsSaidOfAJobThatIsNotListed(t *testing.T) {
	m := wqModel(t)
	failed := wqEndedAt(11, 1)
	failed.State, failed.Exit = sched.Failed, &sched.Exit{Code: 101}
	stranger := wqEndedAt(12, 1)
	stranger.Owner = 77
	for _, rec := range []sched.Record{wqEndedAt(10, 1), failed, stranger} {
		m.queue.kept[rec.ID] = sched.Kept{Record: rec}
	}
	m.queue.store.NextID = 15
	unloaded := wqModel(t)
	unloaded.queue.loadErr = fmt.Errorf("disk on fire")
	unloaded.queue.store = sched.Store{}
	const (
		gone     = "job 14 is no longer kept: its record and log are gone, and this says nothing of how it ended"
		noAnswer = "jobs.json could not be loaded: disk on fire"
	)
	for _, tc := range []struct {
		name       string
		m          *Model
		id         sched.JobID
		act, after string
	}{
		{"never issued", m, 99999, "there is no job 99999", "there is no job 99999"},
		{"the next ID", m, 15, "there is no job 15", "there is no job 15"},
		{"below 1", m, -1, "there is no job -1", "there is no job -1"},
		{"kept, done", m, 10, "job 10 has finished", "job 10 was done, and has left the list since: submit without --after"},
		{"kept, failed", m, 11, "job 11 has finished", "job 11 failed (exit 101), so a job after it would never run"},
		{"kept, another owner's", m, 12, "job 12 has finished", "job 12 has another owner: --after takes a job with the same owner as the new one"},
		{"gone", m, 14, gone, "job 14 is no longer kept, so loom can't tell whether it succeeded: submit without --after if you know it did"},
		{"the list didn't load", unloaded, 14, noAnswer, noAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.EqualError(t, tc.m.cancelJob(tc.id, "with loom job cancel"), tc.act)
			assert.EqualError(t, tc.m.moveJobToFront(tc.id), tc.act)
			assert.EqualError(t, tc.m.notifyJob(tc.id), tc.act)
			assert.EqualError(t, tc.m.controlJob(JobControl{Job: tc.id, Action: JobPark}), tc.act)
			_, err := tc.m.queue.prerequisiteOf(tc.id, 0)
			assert.EqualError(t, err, tc.after)
		})
	}
}

func TestQueueView_NamesTheNextID(t *testing.T) {
	m := wqModel(t)
	assert.Equal(t, sched.JobID(1), m.queueView().NextID)
	id := wqSubmit(t, m, "true")
	assert.Equal(t, id+1, m.queueView().NextID)

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, jobsDirName), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, jobsDirName, sched.StoreFile), []byte("{not json"), 0o600))
	assert.Zero(t, wqModelAt(t, dir).queueView().NextID, "a list that didn't load has no next ID")
}
