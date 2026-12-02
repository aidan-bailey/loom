package flowview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeTurn saves a discussion turn's agent record in state's agents dir,
// with report as its report.md when the record has ended with one.
func writeTurn(t *testing.T, state, name, status, report, why string) {
	t.Helper()
	dir := filepath.Join(state, "agents")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o700))
	rec := &flowcore.AgentRecord{Schema: flowcore.AgentSchema, ID: name, Role: "manager", Status: status, Report: report, Why: why,
		Jobs: []flowcore.AgentRecordJob{{ID: 1}}}
	require.NoError(t, flowcore.SaveAgent(dir, rec))
	if report != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name, "report.md"), []byte(report), 0o600))
	}
}

// parkedOn writes a parked run of planP whose question is q, with turns as
// its thread, and is the repo, base and records dir Find reads.
func parkedOn(t *testing.T, q flowrun.Question, spec string, turns ...flowcore.Turn) (repo, base, records, state string) {
	t.Helper()
	repo, base, records = branchRepo(t)
	commitFile(t, repo, specP, "# P design\n")
	commitFile(t, repo, planP, joined(specP, "", "1"))
	st := runState("r", flowrun.Parked, flowrun.Story{ID: "1"})
	st.Spec = spec
	st.Question = &q
	if len(turns) > 0 {
		st.Threads = map[string][]flowcore.Turn{q.Key: turns}
	}
	state = flowStateDir(t, repo)
	writeRun(t, state, st)
	return repo, base, records, state
}

func designQ() flowrun.Question {
	return flowrun.Question{Key: "design:1", Kind: flowrun.KindDesignFinding, Story: "1", Text: "A design finding"}
}

func TestSummary_ThreadReadsRepliesFromTheTurnsRecords(t *testing.T) {
	repo, base, records, state := parkedOn(t, designQ(), specP,
		flowcore.Turn{Text: "Why not rename it?", Run: "r-talk-1"}, flowcore.Turn{Text: "And the tests?", Run: "r-talk-2"})
	writeTurn(t, state, "r-talk-1", "DONE", "Renaming breaks S3.\n\nOPTION: accept — leave it\nSTATUS: DONE", "")
	writeTurn(t, state, "r-talk-2", flowcore.AgentRunning, "", "")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, got[0].Discuss)
	assert.Equal(t, []ThreadEntry{
		{Owner: true, Text: "Why not rename it?", Run: "r-talk-1"},
		{Text: "Renaming breaks S3.", Options: []flowcore.Option{{Answer: "accept", Note: "leave it"}}, Run: "r-talk-1"},
		{Owner: true, Text: "And the tests?", Run: "r-talk-2"},
		{Replying: true, Run: "r-talk-2", Job: 1},
	}, got[0].Thread)
}

func TestSummary_AFailedTurnShowsWhy(t *testing.T) {
	repo, base, records, state := parkedOn(t, designQ(), specP, flowcore.Turn{Text: "Why?", Run: "r-talk-1"})
	writeTurn(t, state, "r-talk-1", flowcore.AgentUsageLimit, "", "it stopped on the account's usage limit")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got[0].Thread, 2)
	assert.Equal(t, "it stopped on the account's usage limit", got[0].Thread[1].Failed)
	assert.False(t, got[0].Thread[1].Replying)

	writeTurn(t, state, "r-talk-1", flowcore.AgentCancelled, "", "")
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	assert.Equal(t, flowcore.AgentCancelled, got[0].Thread[1].Failed, "no why: its status")
}

func TestSummary_ATurnWhoseRecordCantBeReadSaysSo(t *testing.T) {
	repo, base, records, _ := parkedOn(t, designQ(), specP, flowcore.Turn{Text: "Why?", Run: "r-talk-1"})
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, got[0].Thread, 2)
	assert.Contains(t, got[0].Thread[1].Failed, "can't be read")
}

func TestSummary_ARunWithNoSpecOffersNoDiscuss(t *testing.T) {
	repo, base, records, _ := parkedOn(t, designQ(), "")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	assert.False(t, got[0].Discuss)

	repo, base, records, _ = parkedOn(t, designQ(), specP)
	got, err = Find(repo, base, records)
	require.NoError(t, err)
	assert.True(t, got[0].Discuss)
}

func TestSummary_AThreadAtItsLimitOffersNoDiscuss(t *testing.T) {
	var turns []flowcore.Turn
	for i := 0; i < flowcore.DiscussTurns; i++ {
		turns = append(turns, flowcore.Turn{Text: "x", Run: "missing"})
	}
	repo, base, records, _ := parkedOn(t, designQ(), specP, turns...)
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	assert.False(t, got[0].Discuss)
}

func TestSummary_AReplysOptionsAreCheckedAsTheQuestionsAnswer(t *testing.T) {
	repo, base, records, state := parkedOn(t, designQ(), specP, flowcore.Turn{Text: "Which?", Run: "r-talk-1"})
	writeTurn(t, state, "r-talk-1", "DONE", "Two ways.\nOPTION: stop — end\nOPTION: retry — again\nOPTION: rename it — one fixer\nSTATUS: DONE", "")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	assert.Equal(t, []flowcore.Option{{Answer: "rename it", Note: "one fixer"}}, got[0].Thread[1].Options,
		"stop is the card's own button, and retry is no word of a design-finding")
}

func TestSummary_ALongReplyIsCutWithItsPath(t *testing.T) {
	repo, base, records, state := parkedOn(t, designQ(), specP, flowcore.Turn{Text: "Why?", Run: "r-talk-1"})
	writeTurn(t, state, "r-talk-1", "DONE", strings.Repeat("word ", 3000)+"\nSTATUS: DONE", "")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	text := got[0].Thread[1].Text
	assert.LessOrEqual(t, len(text), replyMax+300)
	assert.Contains(t, text, "… (the whole reply: "+filepath.Join(state, "agents", "r-talk-1", "report.md")+")")
}

func TestSummary_ASettledTurnMovesTheFlowsUpdated(t *testing.T) {
	repo, base, records, state := parkedOn(t, designQ(), specP, flowcore.Turn{Text: "Why?", Run: "r-talk-1"})
	writeTurn(t, state, "r-talk-1", flowcore.AgentRunning, "", "")
	before, err := Find(repo, base, records)
	require.NoError(t, err)
	require.Len(t, before, 1)

	writeTurn(t, state, "r-talk-1", "DONE", "Because.\nSTATUS: DONE", "")
	later := before[0].Updated.Add(time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(state, "agents", "r-talk-1", "report.md"), later, later))
	after, err := Find(repo, base, records)
	require.NoError(t, err)
	assert.True(t, after[0].Updated.Equal(later), "a reply landing is an update of its flow: %v", after[0].Updated)

	latest := later.Add(time.Hour)
	require.NoError(t, os.Chtimes(flowcore.AgentPath(filepath.Join(state, "agents"), "r-talk-1"), latest, latest))
	after, err = Find(repo, base, records)
	require.NoError(t, err)
	assert.True(t, after[0].Updated.Equal(latest), "so is the turn's record changing")
}

func TestSummary_AReplyingTurnNamesItsJob(t *testing.T) {
	repo, base, records, state := parkedOn(t, designQ(), specP, flowcore.Turn{Text: "Why?", Run: "r-talk-1"})
	writeTurn(t, state, "r-talk-1", flowcore.AgentRunning, "", "")
	got, err := Find(repo, base, records)
	require.NoError(t, err)
	assert.Equal(t, ThreadEntry{Replying: true, Run: "r-talk-1", Job: 1}, got[0].Thread[1], "core judges a replying turn by its job")
}
