package flowrun

import (
	"os"
	"testing"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGateRecord_SaveLoadAndVerdicts(t *testing.T) {
	dir := t.TempDir()
	rec := &GateRecord{Schema: GateSchema, Name: "r-s1-gates1", Kind: "story", Steps: []GateRecordStep{
		{Line: "RUN go test ./...", Run: true, Jobs: []sched.JobID{3, 9}, Verdict: "PASS"},
		{Line: "RUN go vet ./...", Run: true, Jobs: []sched.JobID{4}, Verdict: "FAIL"},
	}}
	require.NoError(t, SaveGate(dir, rec))
	got, err := LoadGate(dir, "r-s1-gates1")
	require.NoError(t, err)
	assert.Equal(t, rec, got)
	assert.True(t, got.Ended())
	assert.True(t, got.Failed())
	assert.Equal(t, sched.JobID(9), got.Steps[0].Job())
	assert.Equal(t, sched.JobID(0), GateRecordStep{}.Job())
	assert.Equal(t, "go test ./...", got.Steps[0].Text())
	assert.Equal(t, 2, got.GateOf(4))
	assert.Equal(t, 0, got.GateOf(0))

	open := &GateRecord{Steps: []GateRecordStep{{Line: "RUN x", Verdict: "PASS"}, {Line: "RUN y"}}}
	assert.False(t, open.Ended())
	assert.False(t, open.Failed())
	open.Cancelled = true
	assert.True(t, open.Ended())

	_, err = LoadGate(dir, "missing")
	assert.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, os.WriteFile(GatePath(dir, "old"), []byte(`{"schema":2}`), 0o600))
	_, err = LoadGate(dir, "old")
	assert.ErrorContains(t, err, "schema 2")
}
