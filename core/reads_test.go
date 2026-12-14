package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudetmp"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/aidan-bailey/loom/session/transcript"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const readsConv = "6f1e0c2a-2a4b-4c55-9d1e-0b6c2f3a4d5e"

// transcriptInst is a Paused Claude session whose launch named the
// transcript at path, as a restored record carries it.
func transcriptInst(t *testing.T, title, path string) *session.Instance {
	t.Helper()
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Status: session.Paused, Program: "claude",
		ClaudeSessionID: readsConv, ClaudeTranscriptPath: path,
	}, t.TempDir())
	require.NoError(t, err)
	return inst
}

// worktreeInst is a Running session on a worktree of a new repository,
// branched at its one commit, whose file gained a line since.
func worktreeInst(t *testing.T, title string) (*session.Instance, string) {
	t.Helper()
	repo := gitRepo(t)
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	base := strings.TrimSpace(string(out))
	tree := filepath.Join(t.TempDir(), title)
	runGit(t, repo, "worktree", "add", "-q", "-b", "b-"+title, tree)
	require.NoError(t, os.WriteFile(filepath.Join(tree, "f"), []byte("x\ntwo\n"), 0o644))
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: title, BranchName: "b-" + title, BaseCommitSHA: base},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	return inst, base
}

func TestReadTurns_RepliesWithAPageOfTheTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), readsConv+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(
		`{"type":"user","timestamp":"2026-10-23T12:00:00.000Z","promptSource":"typed","message":{"role":"user","content":"run it"}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-10-23T12:00:05.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Done."}]}}`+"\n"), 0o600))
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := transcriptInst(t, "paused", path)
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.ReadTurns(m.idOf(inst), transcript.Query{}, 7)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, ReqID(7), rs[0].Req)
	assert.Equal(t, readsConv, rs[0].Turns.Conversation)
	require.Len(t, rs[0].Turns.Turns, 1)
	assert.Equal(t, "run it", rs[0].Turns.Turns[0].Text)
	assert.Equal(t, "Done.", rs[0].Turns.Turns[0].Items[0].Text)
}

func TestReadTurns_PassesTheAgentQueryToTheReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), readsConv+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(
		`{"type":"user","timestamp":"2026-11-06T09:00:00.000Z","promptSource":"typed","message":{"role":"user","content":"survey the tree"}}`+"\n"), 0o600))
	dir := subagent.SubagentsDir(path)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "agent-a1f00dcafe0001.jsonl"), []byte(
		`{"type":"user","isSidechain":true,"agentId":"a1f00dcafe0001","timestamp":"2026-11-06T09:00:01.000Z","message":{"role":"user","content":"Map the tree and report."}}`+"\n"+
			`{"type":"assistant","isSidechain":true,"agentId":"a1f00dcafe0001","timestamp":"2026-11-06T09:00:04.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Mapped."}]}}`+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "agent-a1f00dcafe0001.meta.json"),
		[]byte(`{"agentType":"Explore","description":"map the tree","finished":true}`), 0o600))
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := transcriptInst(t, "paused", path)
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	id := m.idOf(inst)

	read := func(req ReqID, q transcript.Query) Reply {
		t.Helper()
		m.ReadTurns(id, q, req)
		rs := replies(run(m, m.Drain()))
		require.Len(t, rs, 1)
		assert.Equal(t, req, rs[0].Req)
		return rs[0]
	}

	conversation := read(10, transcript.Query{})
	require.NoError(t, conversation.Err)
	assert.Nil(t, conversation.Turns.Agent, "a read of the conversation has no agent page")
	require.Len(t, conversation.Turns.Turns, 1)
	assert.Equal(t, "survey the tree", conversation.Turns.Turns[0].Text)

	sub := read(11, transcript.Query{Agent: "a1f00dcafe0001"})
	require.NoError(t, sub.Err)
	require.NotNil(t, sub.Turns.Agent, "Query.Agent reaches the reader and Page.Agent comes back")
	assert.Equal(t, "a1f00dcafe0001", sub.Turns.Agent.ID)
	assert.Equal(t, "Explore", sub.Turns.Agent.Type)
	assert.Equal(t, transcript.AgentFinished, sub.Turns.Agent.State)
	assert.False(t, sub.Turns.Agent.Missing)
	require.Len(t, sub.Turns.Turns, 1)
	assert.Equal(t, transcript.FromBrief, sub.Turns.Turns[0].From)
	assert.Equal(t, "Map the tree and report.", sub.Turns.Turns[0].Text)
	require.NotEmpty(t, sub.Turns.Turns[0].Items)
	assert.Equal(t, "Mapped.", sub.Turns.Turns[0].Items[0].Text)

	gone := read(12, transcript.Query{Agent: "a2e2e2e2e2e2"})
	require.NoError(t, gone.Err, "an agent whose file is not there is a page, not a failure")
	require.NotNil(t, gone.Turns.Agent)
	assert.True(t, gone.Turns.Agent.Missing)
	assert.Empty(t, gone.Turns.Turns)

	bad := read(13, transcript.Query{Agent: "../x"})
	require.Error(t, bad.Err)
	assert.ErrorContains(t, bad.Err, "not an agent id")
	assert.Nil(t, bad.Turns.Agent)
}

// A session Claude has not started in yet has no conversation to show: its
// page is empty, not a refusal, so a chat opened at once waits for the
// turns instead of showing an error until someone reloads it.
func TestReadTurns_ASessionWhoseTranscriptIsUnknownIsAnEmptyPage(t *testing.T) {
	m, id := servedInst(t, statusInst(t, "fresh", session.Running))

	r := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{}, 3) })
	require.NoError(t, r.Err)
	assert.Equal(t, ReqID(3), r.Req)
	assert.Equal(t, transcript.Page{}, r.Turns)
}

// Between Claude's SessionStart naming the transcript and its first write,
// the file is not there: that conversation is empty too, under its own ID.
func TestReadTurns_ATranscriptNotWrittenYetIsAnEmptyPageOfItsConversation(t *testing.T) {
	m, id := servedInst(t, transcriptInst(t, "starting", filepath.Join(t.TempDir(), readsConv+".jsonl")))

	r := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{}, 4) })
	require.NoError(t, r.Err)
	assert.Equal(t, transcript.Page{Conversation: readsConv}, r.Turns)
}

// Only a file that is not there reads as empty: one loom cannot read is
// still an error.
func TestReadTurns_ATranscriptThatCannotBeReadIsStillAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), readsConv+".jsonl")
	require.NoError(t, os.Mkdir(path, 0o700))
	m, id := servedInst(t, transcriptInst(t, "odd", path))

	r := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{}, 5) })
	assert.ErrorContains(t, r.Err, "not a regular file")
}

func TestReadDiff_RepliesWithTheWorktreesPatch(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst, base := worktreeInst(t, "live")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.ReadDiff(m.idOf(inst), "", 4)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, base, rs[0].Diff.Base)
	assert.Equal(t, git.AgainstBase, rs[0].Diff.Against)
	require.Len(t, rs[0].Diff.Files, 1)
	f := rs[0].Diff.Files[0]
	assert.Equal(t, "f", f.Path)
	assert.Equal(t, 2, f.Added)
	assert.Equal(t, 1, f.Removed)
	assert.Nil(t, inst.GetDiffStats(), "the read caches nothing the views publish")
}

func TestReadDiff_AgainstHeadRepliesWithWhatIsNotCommitted(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst, base := worktreeInst(t, "live")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	tree := inst.GetWorktreePath()
	runGit(t, tree, "commit", "-qam", "two")
	require.NoError(t, os.WriteFile(filepath.Join(tree, "f"), []byte("x\ntwo\nthree\n"), 0o644))
	out, err := exec.Command("git", "-C", tree, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	tip := strings.TrimSpace(string(out))

	m.ReadDiff(m.idOf(inst), git.AgainstHead, 4)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, git.AgainstHead, rs[0].Diff.Against)
	assert.Equal(t, base, rs[0].Diff.Base)
	assert.Equal(t, tip, rs[0].Diff.Head)
	require.Len(t, rs[0].Diff.Files, 1)
	f := rs[0].Diff.Files[0]
	assert.Equal(t, "f", f.Path)
	assert.Equal(t, [2]int{1, 0}, [2]int{f.Added, f.Removed}, "the uncommitted line only")
}

const readsOther = "0b6c2f3a-4d5e-4c55-9d1e-6f1e0c2a2a4b"

// readOne makes one request through send and returns its only Reply, the
// jobs it spawned having run.
func readOne(t *testing.T, m *Model, send func()) Reply {
	t.Helper()
	send()
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	return rs[0]
}

// chatsDir writes the current conversation and one other into a project
// dir, and returns the current one's path.
func chatsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, readsConv+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(
		`{"type":"user","timestamp":"2026-12-03T08:00:00.000Z","entrypoint":"cli","promptSource":"typed","message":{"role":"user","content":"run it"}}`+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, readsOther+".jsonl"), []byte(
		`{"type":"user","timestamp":"2026-12-03T07:00:00.000Z","entrypoint":"sdk-cli","promptSource":"typed","message":{"role":"user","content":"judge it"}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-12-03T07:00:05.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Judged."}]}}`+"\n"), 0o600))
	sub := subagent.SubagentsDir(filepath.Join(dir, readsOther+".jsonl"))
	require.NoError(t, os.MkdirAll(sub, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "agent-b2.jsonl"), []byte(
		`{"type":"user","isSidechain":true,"timestamp":"2026-12-03T07:00:02.000Z","message":{"role":"user","content":"Check the spec."}}`+"\n"), 0o600))
	return path
}

func servedInst(t *testing.T, inst *session.Instance) (*Model, InstanceID) {
	t.Helper()
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	return m, m.idOf(inst)
}

func TestReadChats_RepliesWithTheIndex(t *testing.T) {
	m, id := servedInst(t, transcriptInst(t, "paused", chatsDir(t)))

	r := readOne(t, m, func() { m.ReadChats(id, 4) })
	require.NoError(t, r.Err)
	assert.Equal(t, ReqID(4), r.Req)
	require.Len(t, r.Chats.Conversations, 2)
	assert.Equal(t, readsOther, r.Chats.Conversations[0].ID)
	assert.Equal(t, "sdk-cli", r.Chats.Conversations[0].Entrypoint)
	assert.False(t, r.Chats.Conversations[0].Current)
	assert.Equal(t, readsConv, r.Chats.Conversations[1].ID)
	assert.True(t, r.Chats.Conversations[1].Current, "the launch's conversation")
	require.Len(t, r.Chats.Agents, 1)
	assert.Equal(t, "b2", r.Chats.Agents[0].ID)
	assert.Equal(t, readsOther, r.Chats.Agents[0].Conversation)
}

func TestReadChats_NoChatDirIsAnEmptyIndex(t *testing.T) {
	m, id := servedInst(t, statusInst(t, "fresh", session.Paused))

	r := readOne(t, m, func() { m.ReadChats(id, 5) })
	require.NoError(t, r.Err)
	assert.Empty(t, r.Chats.Conversations)
	assert.Empty(t, r.Chats.Agents)
	assert.NotNil(t, r.Chats.Conversations, "an empty list crosses as one")
}

func TestReadChats_AnUnreadableChatDirIsRefused(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	require.NoError(t, os.WriteFile(filepath.Join(cfg, "projects"), nil, 0o600))
	inst, _ := worktreeInst(t, "tree")
	m, id := servedInst(t, inst)

	r := readOne(t, m, func() { m.ReadChats(id, 6) })
	require.Error(t, r.Err)
	assert.ErrorContains(t, r.Err, "cannot find the chats of tree")
	assert.Empty(t, r.Chats.Conversations)
}

func TestReadTurns_OfReadsAnotherConversation(t *testing.T) {
	m, id := servedInst(t, transcriptInst(t, "paused", chatsDir(t)))

	r := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{Of: readsOther}, 7) })
	require.NoError(t, r.Err)
	assert.Equal(t, readsOther, r.Turns.Conversation)
	require.Len(t, r.Turns.Turns, 1)
	assert.Equal(t, "judge it", r.Turns.Turns[0].Text)

	sub := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{Of: readsOther, Agent: "b2"}, 8) })
	require.NoError(t, sub.Err)
	require.NotNil(t, sub.Turns.Agent)
	assert.Equal(t, "b2", sub.Turns.Agent.ID)
	require.Len(t, sub.Turns.Turns, 1)
	assert.Equal(t, "Check the spec.", sub.Turns.Turns[0].Text)

	gone := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{Of: "11111111-2222-4333-8444-555555555555"}, 9) })
	assert.Error(t, gone.Err, "a conversation the dir does not hold")
}

func TestReadTurns_OfThatIsNoConversationIDIsRefused(t *testing.T) {
	m, id := servedInst(t, transcriptInst(t, "paused", chatsDir(t)))

	m.ReadTurns(id, transcript.Query{Of: "../x"}, 3)
	out := m.Drain()
	assert.Empty(t, out.Jobs, "refused on the loop, nothing read")
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.ErrorContains(t, rs[0].Err, "not a conversation id")
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
}

func TestReadTurns_OfWorksWithoutARecordedTranscript(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	inst, _ := worktreeInst(t, "tree")
	dir := filepath.Join(cfg, "projects", claudetmp.Names(inst.GetWorktreePath())[0].Value)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, readsOther+".jsonl"), []byte(
		`{"type":"user","timestamp":"2026-12-03T07:00:00.000Z","promptSource":"typed","message":{"role":"user","content":"found by the worktree"}}`+"\n"), 0o600))
	m, id := servedInst(t, inst)

	r := readOne(t, m, func() { m.ReadTurns(id, transcript.Query{Of: readsOther}, 4) })
	require.NoError(t, r.Err)
	require.Len(t, r.Turns.Turns, 1)
	assert.Equal(t, "found by the worktree", r.Turns.Turns[0].Text)
}

func TestExportChats_RepliesWithTheArchive(t *testing.T) {
	m, id := servedInst(t, transcriptInst(t, "paused", chatsDir(t)))

	r := readOne(t, m, func() { m.ExportChats(id, 5) })
	require.NoError(t, r.Err)
	assert.FileExists(t, r.ChatArchive.Path)
	assert.Equal(t, filepath.Base(r.ChatArchive.Path), r.ChatArchive.Name)
	assert.Positive(t, r.ChatArchive.Bytes)
}

func TestExportChats_NoChatsIsRefused(t *testing.T) {
	m, id := servedInst(t, statusInst(t, "fresh", session.Paused))

	r := readOne(t, m, func() { m.ExportChats(id, 6) })
	assert.ErrorContains(t, r.Err, "fresh has no chats to export")
	assert.Empty(t, r.ChatArchive.Path)
}

func TestViewOf_CarriesTheConversationAndItsTranscript(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	named := transcriptInst(t, "named", "/claude/projects/p/"+readsConv+".jsonl")
	fresh, err := session.FromInstanceData(session.InstanceData{Title: "fresh", Status: session.Paused, Program: "claude"}, t.TempDir())
	require.NoError(t, err)
	ws.add(named)
	ws.add(fresh)
	m.SetWorkspacesForTest(ws)

	v := m.viewOf(named)
	assert.Equal(t, readsConv, v.Conversation)
	assert.Equal(t, "/claude/projects/p/"+readsConv+".jsonl", v.TranscriptPath)

	v = m.viewOf(fresh)
	assert.Empty(t, v.Conversation, "no SessionStart has named a conversation")
	assert.Empty(t, v.TranscriptPath)
}
