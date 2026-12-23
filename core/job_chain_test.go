package core

import (
	"fmt"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wqReleased is done job id, held after job after and released a minute after
// its submit, which took took.
func wqReleased(id, after sched.JobID, desc string, took time.Duration) sched.Record {
	r := wqEnded(id, 0)
	r.Description, r.After, r.Ready = desc, after, r.Submitted.Add(time.Minute)
	r.Ended = r.Started.Add(took)
	return r
}

// wqLinesOf is ChainLines of job id among jobs, under /jobs.
func wqLinesOf(id sched.JobID, jobs ...sched.Record) []string {
	find := func(id sched.JobID) (JobView, bool) {
		for _, r := range jobs {
			if r.ID == id {
				return JobViewOf("/jobs", r), true
			}
		}
		return JobView{}, false
	}
	v, _ := find(id)
	return ChainLines(v, find)
}

const (
	line15 = `Job 15 "run tests" was done in 9m12s. Log: /jobs/15/output.log`
	line14 = `Job 14 "build tests" was done in 3m10s. Log: /jobs/14/output.log`
)

func TestChainLines(t *testing.T) {
	first := wqReleased(14, 0, "build tests", 190*time.Second)
	first.Ready = first.Submitted
	second := wqReleased(15, 14, "run tests", 552*time.Second)
	third := wqReleased(16, 15, "bench", 40*time.Second)
	with := func(r sched.Record, edit func(*sched.Record)) sched.Record {
		edit(&r)
		return r
	}
	cases := []struct {
		name string
		jobs []sched.Record
		want []string
	}{
		{"each job folded into the next, nearest first", []sched.Record{first, second, third}, []string{line15, line14}},
		{"a job that has left the list is said, and nothing after the gap", []sched.Record{wqReleased(13, 0, "setup", time.Second), second, third},
			[]string{line15, "Job 14, which came before it, is no longer listed."}},
		{"a job after none", []sched.Record{with(third, func(r *sched.Record) { r.After = 0 })}, nil},
		{"one submitted after its prerequisite had ended", []sched.Record{first, second, with(third, func(r *sched.Record) { r.Ready = r.Submitted })}, nil},
		{"such a one within a chain ends the walk with no line", []sched.Record{first, with(second, func(r *sched.Record) { r.Ready = r.Submitted }), third},
			[]string{line15}},
		{"one cancelled while it was held", []sched.Record{first, second, with(third, func(r *sched.Record) {
			r.State, r.Exit, r.Ready, r.Started = sched.Cancelled, nil, time.Time{}, time.Time{}
		})}, nil},
		{"a requeued one lists what it did before", []sched.Record{first, second, with(third, func(r *sched.Record) {
			r.Attempt, r.Requeues, r.Requeued = 1, 1, r.Ready.Add(time.Minute)
		})}, []string{line15, line14}},
		{"a job whose start was never recorded has no time to give", []sched.Record{with(second, func(r *sched.Record) { r.Started, r.After = time.Time{}, 0 }), third},
			[]string{`Job 15 "run tests" was done. Log: /jobs/15/output.log`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, wqLinesOf(16, c.jobs...))
		})
	}
}

func TestChainLines_StopsAtTwentyJobsAndSaysSo(t *testing.T) {
	// chain is jobs first to 25, each released after the one before it.
	chain := func(first sched.JobID) []sched.Record {
		var jobs []sched.Record
		for id := first; id <= 25; id++ {
			after := id - 1
			if id == first {
				after = 0
			}
			jobs = append(jobs, wqReleased(id, after, "step", time.Minute))
		}
		return jobs
	}
	var twenty []string
	for id := 24; id >= 5; id-- {
		twenty = append(twenty, fmt.Sprintf(`Job %d "step" was done in 1m0s. Log: /jobs/%d/output.log`, id, id))
	}
	require.Len(t, twenty, 20)

	assert.Equal(t, append(twenty[:20:20], "The jobs before job 5 aren't listed."), wqLinesOf(25, chain(1)...))
	assert.Equal(t, append(twenty[:20:20], "The jobs before job 5 aren't listed."), wqLinesOf(25, chain(4)...), "one too many")
	assert.Equal(t, twenty, wqLinesOf(25, chain(5)...), "exactly twenty: there is no job before job 5")
}

// A client edits its view, never the record it came from.
func TestJobViewOf_SharesNothingWithTheRecord(t *testing.T) {
	r := wqEnded(14, 0)
	r.Locks = []string{"port:4300"}

	v := JobViewOf("/jobs", r)
	v.Argv[0], v.Locks[0], v.Exit.Code = "x", "x", 9

	assert.Equal(t, "cargo", r.Argv[0])
	assert.Equal(t, "port:4300", r.Locks[0])
	assert.Zero(t, r.Exit.Code)
}
