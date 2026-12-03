package flowpipe

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

var moveNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

const moveStamp = "2026-12-01T10:00:00Z"

func moveRec(state string) *Record {
	return &Record{Schema: Schema, ID: "p", State: state, Submitted: "2026-11-30T00:00:00Z"}
}

func seen(id, status string) *Seen { return &Seen{ID: id, Status: status} }

type moveRow struct {
	name   string
	rec    *Record
	draft  *Seen
	run    *Seen
	want   string
	change bool
	check  func(t *testing.T, r *Record)
}

func runMoveRows(t *testing.T, rows []moveRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			changed, err := Move(row.rec, row.draft, row.run, moveNow)
			require.NoError(t, err)
			assert.Equal(t, row.change, changed)
			assert.Equal(t, row.want, row.rec.State)
			if row.check != nil {
				row.check(t, row.rec)
			}
			again := *row.rec
			changed, err = Move(row.rec, row.draft, row.run, moveNow.Add(time.Hour))
			require.NoError(t, err)
			assert.False(t, changed, "a second Move changes nothing")
			assert.Equal(t, again, *row.rec)
		})
	}
}

func TestMove_FromTheDraftState(t *testing.T) {
	approvedKept := moveRec(StateSubmitted)
	approvedKept.Approved = "earlier"
	runMoveRows(t, []moveRow{
		{"submitted, no draft", moveRec(StateSubmitted), nil, nil, StateSubmitted, false, nil},
		{"submitted, draft running", moveRec(StateSubmitted), seen("d1", flowcore.Running), nil, StateDrafting, true,
			func(t *testing.T, r *Record) {
				assert.Equal(t, "d1", r.Draft)
				assert.Equal(t, moveStamp, r.Approved)
			}},
		{"submitted, draft parked", moveRec(StateSubmitted), seen("d1", flowcore.Parked), nil, StateDrafting, true, nil},
		{"submitted keeps Approved", approvedKept, seen("d1", flowcore.Running), nil, StateDrafting, true,
			func(t *testing.T, r *Record) { assert.Equal(t, "earlier", r.Approved) }},
		{"submitted, draft done", moveRec(StateSubmitted), seen("d1", flowcore.Done), nil, StateDrafted, true,
			func(t *testing.T, r *Record) {
				assert.Equal(t, "d1", r.Draft)
				assert.Equal(t, moveStamp, r.DraftedAt)
			}},
		{"submitted, draft stopped", moveRec(StateSubmitted), seen("d1", flowcore.Stopped), nil, StateEnded, true,
			func(t *testing.T, r *Record) {
				assert.Equal(t, "draft stopped", r.Outcome)
				assert.Equal(t, moveStamp, r.EndedAt)
			}},
		{"submitted, draft cancelled", moveRec(StateSubmitted), seen("d1", flowcore.Cancelled), nil, StateEnded, true,
			func(t *testing.T, r *Record) { assert.Equal(t, "draft cancelled", r.Outcome) }},
		{"drafting, running", moveRec(StateDrafting), seen("d1", flowcore.Running), nil, StateDrafting, false, nil},
		{"drafting, parked", moveRec(StateDrafting), seen("d1", flowcore.Parked), nil, StateDrafting, false, nil},
		{"drafting, unknown status", moveRec(StateDrafting), seen("d1", "weird"), nil, StateDrafting, false, nil},
		{"drafting, done", moveRec(StateDrafting), seen("d1", flowcore.Done), nil, StateDrafted, true, nil},
	})
}

func TestMove_FromTheRunState(t *testing.T) {
	runMoveRows(t, []moveRow{
		{"drafted, no run", moveRec(StateDrafted), seen("d1", flowcore.Done), nil, StateDrafted, false, nil},
		{"drafted, run running", moveRec(StateDrafted), seen("d1", flowcore.Done), seen("r1", flowcore.Running), StateRunning, true,
			func(t *testing.T, r *Record) {
				assert.Equal(t, "r1", r.Run)
				assert.Equal(t, moveStamp, r.Started)
			}},
		{"drafted, run done", moveRec(StateDrafted), nil, seen("r1", flowcore.Done), StateEnded, true,
			func(t *testing.T, r *Record) {
				assert.Equal(t, "run done", r.Outcome)
				assert.Equal(t, "r1", r.Run)
				assert.Equal(t, moveStamp, r.Started)
				assert.Equal(t, moveStamp, r.EndedAt)
			}},
		{"running, running", moveRec(StateRunning), nil, seen("r1", flowcore.Running), StateRunning, false, nil},
		{"running, parked", moveRec(StateRunning), nil, seen("r1", flowcore.Parked), StateRunning, false, nil},
		{"running, done", moveRec(StateRunning), nil, seen("r1", flowcore.Done), StateEnded, true,
			func(t *testing.T, r *Record) { assert.Equal(t, "run done", r.Outcome) }},
		{"running, stopped", moveRec(StateRunning), nil, seen("r1", flowcore.Stopped), StateEnded, true,
			func(t *testing.T, r *Record) {
				assert.Equal(t, "run stopped", r.Outcome)
				assert.Equal(t, moveStamp, r.EndedAt)
			}},
		{"running, cancelled", moveRec(StateRunning), nil, seen("r1", flowcore.Cancelled), StateEnded, true,
			func(t *testing.T, r *Record) { assert.Equal(t, "run cancelled", r.Outcome) }},
	})
}

func TestMove_ASettledRecordStaysPut(t *testing.T) {
	newer := moveRec(StateSubmitted)
	newer.Schema = 2
	runMoveRows(t, []moveRow{
		{"ended", moveRec(StateEnded), seen("d1", flowcore.Running), seen("r1", flowcore.Running), StateEnded, false, nil},
		{"cancelled", moveRec(StateCancelled), seen("d1", flowcore.Running), seen("r1", flowcore.Running), StateCancelled, false, nil},
		{"newer", newer, seen("d1", flowcore.Running), nil, StateSubmitted, false, nil},
	})
}

func TestMove_AnEngineGone(t *testing.T) {
	for _, state := range []string{StateDrafting, StateRunning} {
		r := moveRec(state)
		before := *r
		changed, err := Move(r, nil, nil, moveNow)
		assert.False(t, changed, state)
		require.ErrorIs(t, err, ErrEngineGone, state)
		assert.Equal(t, "pipeline p: the pipeline's engine state is gone", err.Error())
		assert.Equal(t, before, *r)
	}
	for _, state := range []string{StateDrafted, StateSubmitted} {
		changed, err := Move(moveRec(state), nil, nil, moveNow)
		assert.False(t, changed, state)
		assert.NoError(t, err, state)
	}
}

func TestMove_FailureAndTimes(t *testing.T) {
	r := moveRec(StateSubmitted)
	r.Failure = "boom"
	changed, err := Move(r, seen("d1", flowcore.Running), nil, moveNow)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Empty(t, r.Failure)

	r = moveRec(StateSubmitted)
	r.Failure = "boom"
	changed, err = Move(r, nil, nil, moveNow)
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, "boom", r.Failure)

	r = moveRec(StateSubmitted)
	zone := time.FixedZone("x", 3600)
	_, err = Move(r, seen("d1", flowcore.Running), nil, time.Date(2026, 12, 1, 11, 0, 0, 0, zone))
	require.NoError(t, err)
	assert.Equal(t, moveStamp, r.Approved)
}
