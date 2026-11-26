package flowcore

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentRecord_SaveLoadAndRefusals(t *testing.T) {
	dir := t.TempDir()
	rec := &AgentRecord{Schema: AgentSchema, ID: "r-s1-dev1", Role: "intermediate-dev", Status: AgentRunning, Jobs: []AgentRecordJob{{ID: 7}}}
	require.NoError(t, SaveAgent(dir, rec))
	got, err := LoadAgent(dir, "r-s1-dev1")
	require.NoError(t, err)
	assert.Equal(t, rec, got)
	assert.False(t, got.Ended())
	assert.Equal(t, sched.JobID(7), got.Current().ID)

	require.NoError(t, os.WriteFile(AgentPath(dir, "other"), []byte(`{"schema":99,"jobs":[{"id":1}]}`), 0o600))
	_, err = LoadAgent(dir, "other")
	assert.ErrorContains(t, err, "schema 99")
	require.NoError(t, os.WriteFile(AgentPath(dir, "nojob"), []byte(`{"schema":1,"jobs":[]}`), 0o600))
	_, err = LoadAgent(dir, "nojob")
	assert.ErrorContains(t, err, "no job")
	require.NoError(t, os.WriteFile(AgentPath(dir, "torn"), []byte(`{`), 0o600))
	_, err = LoadAgent(dir, "torn")
	assert.Error(t, err)
}

// A manager's run keeps its prefix file's path and its plan's, which a retry
// and a resume read back; a record without them leaves the keys out.
func TestAgentRecord_KeepsTheManagersPrefixAndPlan(t *testing.T) {
	dir := t.TempDir()
	rec := &AgentRecord{Schema: AgentSchema, ID: "r-mgr-00000000-1", Role: "manager", Status: AgentRunning, Jobs: []AgentRecordJob{{ID: 3}},
		Prefix: "/state/agents/r-mgr-00000000-1/prefix.md", Plan: "/w/docs/plan.md"}
	require.NoError(t, SaveAgent(dir, rec))
	got, err := LoadAgent(dir, rec.ID)
	require.NoError(t, err)
	assert.Equal(t, rec.Prefix, got.Prefix)
	assert.Equal(t, rec.Plan, got.Plan)

	plain := &AgentRecord{Schema: AgentSchema, ID: "r-s1-dev1", Role: "intermediate-dev", Status: AgentRunning, Jobs: []AgentRecordJob{{ID: 4}}}
	require.NoError(t, SaveAgent(dir, plain))
	raw, err := os.ReadFile(AgentPath(dir, plain.ID))
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(raw, &keys))
	assert.NotContains(t, keys, "prefix")
	assert.NotContains(t, keys, "plan")
}
