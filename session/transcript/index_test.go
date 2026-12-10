package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const otherConv = "6f1e0c2a-2a4b-4c55-9d1e-0b6c2f3a4d5e"

func TestValidConversationID(t *testing.T) {
	assert.True(t, ValidConversationID(otherConv))
	assert.True(t, ValidConversationID(conv))
	for _, id := range []string{
		"", "../x", "a/b", "/abs", strings.ToUpper(otherConv), otherConv + ".jsonl",
		otherConv[:35], otherConv + "0", "6f1e0c2a_2a4b-4c55-9d1e-0b6c2f3a4d5e", "6f1e0c2a-2a4b-4c55-9d1e-0b6c2f3a4d5g",
	} {
		assert.False(t, ValidConversationID(id), "%q", id)
	}
}

// writeFile writes content to path, making its dir, and returns its size.
func writeFile(t *testing.T, path, content string) int64 {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return int64(len(content))
}

func TestList_ListsConversationsAndAgents(t *testing.T) {
	dir := t.TempDir()
	cliSize := writeFile(t, filepath.Join(dir, conv+".jsonl"),
		`{"type":"mode","mode":"normal","sessionId":"`+conv+`"}`+"\n"+
			`{"type":"user","timestamp":"2026-12-03T08:00:00.000Z","entrypoint":"cli","message":{"role":"user","content":"hi"}}`+"\n")
	sdkSize := writeFile(t, filepath.Join(dir, otherConv+".jsonl"),
		`{"type":"user","timestamp":"2026-12-03T07:00:00.000Z","message":{"role":"user","content":"go"}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-12-03T07:00:01.000Z","entrypoint":"sdk-cli","message":{"role":"assistant","content":"ok"}}`+"\n")
	agentSize := writeFile(t, filepath.Join(dir, conv, "subagents", "agent-a1.jsonl"),
		`{"type":"user","timestamp":"2026-12-03T08:05:00.000Z","isSidechain":true,"message":{"role":"user","content":"look around"}}`+"\n")
	writeFile(t, filepath.Join(dir, conv, "subagents", "agent-a1.meta.json"), `{"agentType":"general-purpose","description":"look"}`)
	writeFile(t, filepath.Join(dir, "notes.jsonl"), "{}\n")
	writeFile(t, filepath.Join(dir, "tool-results", "x.txt"), "out")
	require.NoError(t, os.Mkdir(filepath.Join(dir, otherConv[:8]+".jsonl"), 0o700))
	mtime := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(filepath.Join(dir, conv+".jsonl"), mtime, mtime))

	idx, err := List(dir, conv)
	require.NoError(t, err)

	require.Len(t, idx.Conversations, 2)
	sdk, cli := idx.Conversations[0], idx.Conversations[1]
	assert.Equal(t, ConversationFile{
		ID: otherConv, Entrypoint: "sdk-cli", Started: time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC),
		Updated: sdk.Updated, Bytes: sdkSize,
	}, sdk, "ordered by started; the entrypoint from the first record that has one")
	assert.Equal(t, ConversationFile{
		ID: conv, Entrypoint: "cli", Current: true, Started: time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC),
		Updated: cli.Updated, Bytes: cliSize,
	}, cli, "the started time skips a first record that has none")
	assert.True(t, mtime.Equal(cli.Updated), "updated is the file's mtime: %v", cli.Updated)
	require.Len(t, idx.Agents, 1)
	a := idx.Agents[0]
	assert.Equal(t, "a1", a.ID)
	assert.Equal(t, conv, a.Conversation)
	assert.Equal(t, "general-purpose", a.Type)
	assert.Equal(t, "look", a.Description)
	assert.Equal(t, AgentUnknown, a.State)
	assert.Equal(t, time.Date(2026, 12, 3, 8, 5, 0, 0, time.UTC), a.Started)
	assert.False(t, a.Missing)
	assert.Equal(t, agentSize, a.Bytes)
}

func TestList_AHeadPastTheBudgetHasNoStartOrEntrypoint(t *testing.T) {
	old := headBudget
	headBudget = 256
	t.Cleanup(func() { headBudget = old })
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, conv+".jsonl"),
		`{"type":"user","message":{"role":"user","content":"`+strings.Repeat("x", 400)+`"}}`+"\n"+
			`{"type":"user","timestamp":"2026-12-03T08:00:00.000Z","entrypoint":"cli"}`+"\n")
	writeFile(t, filepath.Join(dir, otherConv+".jsonl"), `{"type":"mode","mode":"normal"}`+"\n")

	idx, err := List(dir, "")
	require.NoError(t, err)
	require.Len(t, idx.Conversations, 2)
	for _, c := range idx.Conversations {
		assert.True(t, c.Started.IsZero(), c.ID)
		assert.Empty(t, c.Entrypoint, c.ID)
		assert.False(t, c.Current, c.ID)
	}
	assert.NotNil(t, idx.Agents, "an empty list, never nil")
}

func TestList_AnUnreadableDirIsAnError(t *testing.T) {
	_, err := List(filepath.Join(t.TempDir(), "gone"), "")
	assert.Error(t, err)
}

func TestPaths_ListsWhatListIndexesWithoutReadingIt(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, conv+".jsonl"), "")
	writeFile(t, filepath.Join(dir, otherConv+".jsonl"), "not read\n")
	writeFile(t, filepath.Join(dir, conv, "subagents", "agent-b2.jsonl"), "")
	writeFile(t, filepath.Join(dir, conv, "subagents", "agent-a1.jsonl"), "")
	writeFile(t, filepath.Join(dir, conv, "subagents", "agent-a1.meta.json"), "{}")
	writeFile(t, filepath.Join(dir, conv, "subagents", "notes.jsonl"), "")
	require.NoError(t, os.Mkdir(filepath.Join(dir, conv, "subagents", "agent-dir.jsonl"), 0o700))
	writeFile(t, filepath.Join(dir, "notes.jsonl"), "{}\n")
	writeFile(t, filepath.Join(dir, strings.ToUpper(otherConv)+".jsonl"), "")
	require.NoError(t, os.Mkdir(filepath.Join(dir, "0a1b2c3d-2a4b-4c55-9d1e-0b6c2f3a4d5e.jsonl"), 0o700))

	conversations, agents, err := Paths(dir)
	require.NoError(t, err)

	main, other := filepath.Join(dir, conv+".jsonl"), filepath.Join(dir, otherConv+".jsonl")
	assert.Equal(t, []string{main, other}, conversations, "sorted by name")
	assert.Equal(t, map[string][]string{main: {
		filepath.Join(dir, conv, "subagents", "agent-a1.jsonl"),
		filepath.Join(dir, conv, "subagents", "agent-b2.jsonl"),
	}}, agents)

	idx, err := List(dir, "")
	require.NoError(t, err)
	assert.Len(t, idx.Conversations, len(conversations), "the same conversations List indexes")
	assert.Len(t, idx.Agents, len(agents[main]), "the same agents List indexes")
}

func TestPaths_AnUnreadableDirIsAnError(t *testing.T) {
	_, _, err := Paths(filepath.Join(t.TempDir(), "gone"))
	assert.Error(t, err)
}
