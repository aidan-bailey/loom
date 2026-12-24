package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
)

// wqOld is finished job id, ended id minutes past the hour, after job after
// (0 for none), with no owner, so no message of its own holds it.
func wqOld(id, after sched.JobID) sched.Record {
	r := wqEnded(id, 0)
	r.Ended = time.Date(2026, 11, 4, 11, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Minute)
	r.After = after
	return r
}

// wqChainOf is finished jobs 1 to n, each after the one before it.
func wqChainOf(n sched.JobID) []sched.Record {
	var jobs []sched.Record
	for id := sched.JobID(1); id <= n; id++ {
		jobs = append(jobs, wqOld(id, id-1))
	}
	return jobs
}

func TestDroppable(t *testing.T) {
	type jobs = []sched.Record
	type ids = []sched.JobID
	// owed is job 1 as rule 2 keeps it: its owner's message has no fate yet.
	owed := func(edit func(*sched.Record)) sched.Record {
		r := wqOld(1, 0)
		r.Owner = 77
		edit(&r)
		return r
	}
	after := func(r sched.Record, id sched.JobID) sched.Record {
		r.After = id
		return r
	}
	at := wqOld(1, 0).Ended
	same := func(id sched.JobID) sched.Record {
		r := wqOld(id, 0)
		r.Ended = at
		return r
	}
	cases := []struct {
		name string
		jobs jobs
		want ids
	}{
		// Rule 1: the newest keep, 1 here.
		{"the oldest go, oldest end first", jobs{wqOld(3, 0), wqOld(2, 0), wqOld(1, 0)}, ids{1, 2}},
		{"equal ends go in store order", jobs{same(5), same(4), same(6)}, ids{5, 4}},
		{"no more than keep", jobs{wqOld(1, 0), wqRunning(t, 2)}, nil},
		{"an unfinished job is never named", jobs{wqOld(1, 0), wqRunning(t, 2), wqQueuedRecord(t, 3), wqHeld(t, 4, 3, 3), wqOld(5, 0)}, ids{1}},

		// Rule 2: its own message is on its way.
		{"a message with no fate yet", jobs{owed(func(*sched.Record) {}), wqOld(2, 0), wqOld(3, 0)}, ids{2}},
		{"a message sent", jobs{owed(func(r *sched.Record) { r.Notice = sched.NoticeSent }), wqOld(2, 0)}, ids{1}},
		{"a message carried", jobs{owed(func(r *sched.Record) { r.Notice = sched.NoticeCarried }), wqOld(2, 0)}, ids{1}},
		{"a message given up", jobs{owed(func(r *sched.Record) { r.Notice = sched.NoticeUndelivered }), wqOld(2, 0)}, ids{1}},
		{"a message its submitter doesn't want", jobs{owed(func(r *sched.Record) { r.Notify, r.Notice = false, sched.NoticeUnwanted }), wqOld(2, 0)}, ids{1}},
		{"no owner to tell", jobs{owed(func(r *sched.Record) { r.Owner = 0 }), wqOld(2, 0)}, ids{1}},
		{"no message asked for", jobs{owed(func(r *sched.Record) { r.Notify = false }), wqOld(2, 0)}, ids{1}},

		// Rule 3: a job that needs it comes after it.
		{"a held job after it", jobs{wqOld(1, 0), wqHeld(t, 9, 1, 1), wqOld(2, 0), wqOld(3, 0)}, ids{2}},
		{"a queued job after it", jobs{wqOld(1, 0), after(wqQueuedRecord(t, 9), 1), wqOld(2, 0), wqOld(3, 0)}, ids{2}},
		{"a running job after it", jobs{wqOld(1, 0), after(wqRunning(t, 9), 1), wqOld(2, 0), wqOld(3, 0)}, ids{2}},
		{"the newest finished job after it", jobs{wqOld(1, 0), wqOld(2, 0), wqOld(3, 1)}, ids{2}},
		{"a job with a message on its way after it", jobs{after(owed(func(*sched.Record) {}), 5), func() sched.Record {
			r := wqOld(5, 0)
			r.Ended = at.Add(-time.Hour)
			return r
		}(), wqOld(2, 0), wqOld(3, 0)}, ids{2}},
		{"two links up from the newest", wqChainOf(3), nil},
		{"the only job after it goes", jobs{wqOld(1, 0), wqOld(2, 1), wqOld(3, 0)}, ids{1, 2}},
		{"twenty links up, and no further", wqChainOf(23), ids{1, 2}},
		{"a cycle a hand edit made, kept", jobs{wqOld(1, 3), wqOld(2, 1), wqOld(3, 2)}, nil},
		{"a cycle a hand edit made, dropped", jobs{wqOld(1, 2), wqOld(2, 1), wqOld(3, 0)}, ids{1, 2}},
		{"after a job the store no longer has", jobs{wqOld(2, 0), wqOld(3, 1)}, ids{2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, droppable(c.jobs, 1))
		})
	}
}

// Rules 2 and 3 add to the newest keep and take none of its places: with two
// places, the two newest stay beside an owed job and the start of a chain.
func TestDroppable_WhatTheOtherRulesKeepTakesNoPlaceOfTheNewest(t *testing.T) {
	owed := wqOld(1, 0)
	owed.Owner = 77
	jobs := []sched.Record{owed, wqOld(2, 0), wqHeld(t, 9, 2, 2), wqOld(3, 0), wqOld(4, 0), wqOld(5, 0)}

	assert.Equal(t, []sched.JobID{3}, droppable(jobs, 2))
}

func TestDroppable_NothingWithNoLimit(t *testing.T) {
	assert.Nil(t, droppable(wqChainOf(3), 0), "0 is an unknown limit: admission is paused")
	assert.Nil(t, droppable([]sched.Record{wqOld(1, 0), wqOld(2, 0)}, -1))
}
