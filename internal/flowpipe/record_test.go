package flowpipe

import (
	"encoding/json"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlainID(t *testing.T) {
	for _, ok := range []string{"plan", "a.b_c-1", "2026-11-30-x"} {
		assert.True(t, PlainID(ok), ok)
	}
	for _, bad := range []string{"", ".hidden", ".", "..", "a/b", "a:b", "a b"} {
		assert.False(t, PlainID(bad), bad)
	}
}

func TestKeys_RoundTrip(t *testing.T) {
	assert.Equal(t, "gate:p:submitted", GateKey("p", "submitted"))
	kind, id, state, ok := ParseKey(GateKey("p", "submitted"))
	assert.True(t, ok)
	assert.Equal(t, []string{"gate", "p", "submitted"}, []string{kind, id, state})

	assert.Equal(t, "ended:p", EndedKey("p"))
	kind, id, state, ok = ParseKey(EndedKey("p"))
	assert.True(t, ok)
	assert.Equal(t, []string{"ended", "p", ""}, []string{kind, id, state})

	assert.Equal(t, "pipeline:/x/p.json", UnreadableKey("/x/p.json"))
	for _, bad := range []string{UnreadableKey("/x/p.json"), "", "gate:p", "gate::submitted", "gate:p:", "ended:", "question:3"} {
		_, _, _, ok := ParseKey(bad)
		assert.False(t, ok, bad)
	}
}

func TestLaunch_RoundTrip(t *testing.T) {
	assert.Equal(t, "pipeline:7:plan", LaunchOf(7, "plan"))
	s, id, ok := ParseLaunch("pipeline:7:plan")
	assert.True(t, ok)
	assert.Equal(t, uint64(7), s)
	assert.Equal(t, "plan", id)
	for _, bad := range []string{"pipeline:0:p", "pipeline:x:p", "pipeline:-1:p", "pipeline:7:", "pipeline:7:a/b", "pipeline:7:a:b", "pipeline:7", "other:7:p"} {
		_, _, ok := ParseLaunch(bad)
		assert.False(t, ok, bad)
	}
}

func TestRecord_LiveAndNewer(t *testing.T) {
	for _, s := range []string{StateSubmitted, StateDrafting, StateDrafted, StateRunning} {
		assert.True(t, (&Record{State: s}).Live(), s)
	}
	for _, s := range []string{StateEnded, StateCancelled} {
		assert.False(t, (&Record{State: s}).Live(), s)
	}
	assert.False(t, (&Record{Schema: 0}).Newer())
	assert.False(t, (&Record{Schema: 1}).Newer())
	assert.True(t, (&Record{Schema: 2}).Newer())
}

func TestPaths(t *testing.T) {
	assert.Equal(t, "/s/pipelines", Dir("/s"))
	assert.Equal(t, "/s/pipelines/p.json", Path("/s", "p"))
	assert.Equal(t, "/g/loom-flow/p", CopyDir("/g", "p"))
}

func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestRecord_JSONKeys(t *testing.T) {
	full := Record{
		Schema: 1, ID: "p", State: StateRunning, Plan: "a", Spec: "b", Part: "1 of 2", Budget: "x",
		Session: 3, Title: "t", Account: "acc", Launch: "l", Draft: "d", Run: "r",
		Submitted: "s", Approved: "a", DraftedAt: "d", Started: "s", EndedAt: "e",
		Outcome: "o", Dismissed: true, Failure: "f",
		Stories: []Entry{{ID: "1", Title: "t", Tier: "x", Form: "brief"}}, Estimate: "e",
	}
	want := []string{"account", "approved", "budget", "dismissed", "draft", "drafted_at", "ended_at", "estimate",
		"failure", "id", "launch", "outcome", "part", "plan", "run", "schema", "session", "spec", "started",
		"state", "stories", "submitted", "title"}
	assert.Equal(t, want, jsonKeys(t, full))
	assert.Equal(t, []string{"form", "id", "tier", "title"}, jsonKeys(t, full.Stories[0]))

	minimal := Record{}
	assert.Equal(t, []string{"budget", "estimate", "id", "plan", "schema", "session", "spec", "state", "stories", "submitted", "title"},
		jsonKeys(t, minimal))
}
