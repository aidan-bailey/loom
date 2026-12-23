package advisor

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePrior(t *testing.T) {
	known := func(id sched.SignatureID) bool { return id == "aaaaaaaaaaaa" }
	a, err := ParsePrior([]byte(`{"like":"aaaaaaaaaaaa","cpus":4,"memory_gb":12,"io":true,"duration_seconds":300,"note":"`+strings.Repeat("n", 400)+`"}`), 4, 22, known)
	require.NoError(t, err)
	assert.Equal(t, sched.SignatureID("aaaaaaaaaaaa"), a.Like)
	assert.Equal(t, 12, a.MemoryGB)
	assert.Len(t, []rune(a.Note), MaxNote, "cut")
	bad := []string{
		`{"like":"","cpus":0,"memory_gb":1,"io":false,"duration_seconds":1,"note":""}`,
		`{"like":"","cpus":1,"memory_gb":23,"io":false,"duration_seconds":1,"note":""}`,
		`{"like":"","cpus":1,"memory_gb":1,"io":false,"duration_seconds":86401,"note":""}`,
		`{"like":"bbbbbbbbbbbb","cpus":1,"memory_gb":1,"io":false,"duration_seconds":1,"note":""}`,
		`not json`,
	}
	for _, raw := range bad {
		_, err := ParsePrior([]byte(raw), 4, 22, known)
		assert.Error(t, err, raw)
	}
}

// TestParsePrior_CoresAboveTheLimitAreHeldToIt: feedback thread 67 and job
// 36074 (2026-12-22) lost the agent's whole estimate, its memory and duration
// included, to "claims 6 cores: it must be 1-4". Cores are a width, so more
// than a job may start with is held to that; memory is a need, so more than
// the cap is still no estimate.
func TestParsePrior_CoresAboveTheLimitAreHeldToIt(t *testing.T) {
	known := func(sched.SignatureID) bool { return false }
	a, err := ParsePrior([]byte(`{"like":"","cpus":8,"memory_gb":12,"io":true,"duration_seconds":300,"note":"a release build"}`), 4, 22, known)
	require.NoError(t, err)
	assert.Equal(t, PriorAnswer{CPUs: 4, MemoryGB: 12, IO: true, DurationSeconds: 300, Note: "a release build"}, a)

	a, err = ParsePrior([]byte(`{"like":"","cpus":4,"memory_gb":12,"io":false,"duration_seconds":300,"note":""}`), 4, 22, known)
	require.NoError(t, err)
	assert.Equal(t, 4, a.CPUs, "at the limit")
}

// TestParsePrior_QuotesAroundALikeAreNotPartOfIt pins what the 2026-11-05
// replay found: Haiku writes "no like" as the literal string "" in a third of
// its answers, and Opus once wrote a lone quote. Quotes and spaces around a
// like are dropped; what is left is still checked against the beliefs given.
func TestParsePrior_QuotesAroundALikeAreNotPartOfIt(t *testing.T) {
	known := func(id sched.SignatureID) bool { return id == "aaaaaaaaaaaa" }
	answer := func(like string) []byte {
		raw, err := json.Marshal(map[string]any{"like": like, "cpus": 2, "memory_gb": 3, "io": false, "duration_seconds": 60, "note": "n"})
		require.NoError(t, err)
		return raw
	}
	for _, like := range []string{`""`, `"`, ` `, `" "`} {
		a, err := ParsePrior(answer(like), 4, 22, known)
		require.NoError(t, err, "like %q", like)
		assert.Empty(t, a.Like, "like %q is no like", like)
	}
	a, err := ParsePrior(answer(` "aaaaaaaaaaaa" `), 4, 22, known)
	require.NoError(t, err)
	assert.Equal(t, sched.SignatureID("aaaaaaaaaaaa"), a.Like)
	for _, like := range []string{"e", `"bbbbbbbbbbbb"`} {
		_, err := ParsePrior(answer(like), 4, 22, known)
		assert.Error(t, err, "like %q names no belief given", like)
	}
}

// TestParsePrior_PunctuationAloneIsNoLike: on 2026-12-22 four of 468
// estimates were lost whole to a like of `]`, `")`, `",` and `", `, the
// debris of an empty string. A like is a belief's ID, which is letters and
// digits, so anything else around it is dropped, and what is left is still
// checked against the beliefs given.
func TestParsePrior_PunctuationAloneIsNoLike(t *testing.T) {
	known := func(id sched.SignatureID) bool { return id == "abcdef012345" }
	answer := func(like string) []byte {
		raw, err := json.Marshal(map[string]any{"like": like, "cpus": 2, "memory_gb": 3, "io": false, "duration_seconds": 60, "note": "n"})
		require.NoError(t, err)
		return raw
	}
	for _, like := range []string{`]`, `")`, `",`, `", `, `-`, `[]`} {
		a, err := ParsePrior(answer(like), 4, 22, known)
		require.NoError(t, err, "like %q", like)
		assert.Empty(t, a.Like, "like %q is no like", like)
		assert.Equal(t, 3, a.MemoryGB, "and the estimate is kept")
	}
	for _, like := range []string{"[abcdef012345]", "`abcdef012345`", `"abcdef012345",`} {
		a, err := ParsePrior(answer(like), 4, 22, known)
		require.NoError(t, err, "like %q", like)
		assert.Equal(t, sched.SignatureID("abcdef012345"), a.Like, "like %q", like)
	}
	for _, like := range []string{"[bbbbbbbbbbbb]", "none", "abcdef,012345"} {
		_, err := ParsePrior(answer(like), 4, 22, known)
		assert.Error(t, err, "like %q names no belief given", like)
	}
}

func TestParseNote(t *testing.T) {
	note, err := ParseNote([]byte(`{"note":"  a cold build after the sweep  "}`))
	require.NoError(t, err)
	assert.Equal(t, "a cold build after the sweep", note)
	_, err = ParseNote([]byte(`{"note":"   "}`))
	assert.Error(t, err)
}
