package session

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteLoomContextFiles(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, WriteLoomContextFiles(dir, false))

	wt := filepath.Join(dir, "claude-loom-context.md")
	ws := filepath.Join(dir, "claude-loom-context-workspace.md")
	// Each written file is its variant's head, the shared fragment, then the
	// sessions fragment; every fragment ends in exactly one newline, so each
	// seam is one blank line.
	for _, frag := range [][]byte{loomContextWorktreeHead, loomContextMainHead, loomContextShared, loomContextSessions, loomContextSubagentHead} {
		assert.True(t, bytes.HasSuffix(frag, []byte("\n")) && !bytes.HasSuffix(frag, []byte("\n\n")),
			"a loom-context fragment must end in exactly one newline")
	}
	for path, head := range map[string][]byte{wt: loomContextWorktreeHead, ws: loomContextMainHead} {
		b, err := os.ReadFile(path)
		assert.NoError(t, err)
		assert.Contains(t, string(b), "Loom session context")
		assert.Equal(t, string(head)+"\n"+string(loomContextShared)+"\n"+string(loomContextSessions), string(b), path)
	}

	// skip-if-current: a second write with already-current content must not
	// rewrite the file. AtomicWriteFile renames a fresh temp into place, so a
	// real rewrite yields a new inode regardless of mtime resolution; assert
	// via os.SameFile (inode-robust) plus an mtime-unchanged signal.
	before, err := os.Stat(ws)
	assert.NoError(t, err)
	assert.NoError(t, WriteLoomContextFiles(dir, false))
	after, err := os.Stat(ws)
	assert.NoError(t, err)
	assert.True(t, os.SameFile(before, after),
		"WriteLoomContextFiles rewrote an up-to-date file (inode changed)")
	assert.Equal(t, before.ModTime(), after.ModTime(),
		"WriteLoomContextFiles rewrote an up-to-date file (mtime changed)")

	// stale content is rewritten
	assert.NoError(t, os.WriteFile(wt, []byte("stale"), 0o644))
	assert.NoError(t, WriteLoomContextFiles(dir, false))
	b, _ := os.ReadFile(wt)
	assert.NotEqual(t, "stale", string(b))

	// empty configDir is a no-op (no error)
	assert.NoError(t, WriteLoomContextFiles("", false))
}

// TestLoomContext_SaysWhereScratchGoes: every launch names a temp dir of the
// session's own in TMPDIR, on disk, and a kill removes it. An agent told
// only "a temp directory" spells /tmp, which a host may hold in RAM and
// which nothing cleans.
func TestLoomContext_SaysWhereScratchGoes(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteLoomContextFiles(dir, false))
	b, err := os.ReadFile(filepath.Join(dir, "claude-loom-context.md"))
	require.NoError(t, err)

	assert.Contains(t, string(b), "in the directory `$TMPDIR` names")
	assert.Contains(t, string(b), "Don't spell a path under `/tmp`")
	assert.NotContains(t, string(b), "in your scratchpad or a temp directory")
}

// The main session works in the checkout a raw merge would change, so its own
// head sends it to the command, which checks before it moves the base.
func TestLoomContext_TheMainSessionLandsRatherThanMerges(t *testing.T) {
	assert.Contains(t, string(loomContextMainHead),
		"When the user asks to merge a session's branch into the base, use `loom session land` (below) rather than merging in this checkout.")
	assert.NotContains(t, string(loomContextMainHead), "Merge a session's branch into this checkout")
}

func TestLoomContextProgram(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, WriteLoomContextFiles(dir, false))
	wtPath := filepath.Join(dir, "claude-loom-context.md")
	wsPath := filepath.Join(dir, "claude-loom-context-workspace.md")

	// disabled => unchanged
	SetLoomContextEnabled(dir, false)
	assert.Equal(t, "claude", loomContextProgram("claude", dir, false))

	SetLoomContextEnabled(dir, true)

	// worktree instance => worktree file
	assert.Equal(t,
		"claude --append-system-prompt-file '"+wtPath+"'",
		loomContextProgram("claude", dir, false))

	// workspace terminal => workspace file
	assert.Equal(t,
		"claude --append-system-prompt-file '"+wsPath+"'",
		loomContextProgram("claude", dir, true))

	// non-claude program => unchanged
	assert.Equal(t, "aider", loomContextProgram("aider", dir, false))

	// empty configDir => unchanged
	assert.Equal(t, "claude", loomContextProgram("claude", "", false))

	// missing file => unchanged (fail-safe)
	assert.Equal(t, "claude", loomContextProgram("claude", t.TempDir(), false))
}

// Each workspace has its own config, and several are loaded at once: a
// launch reads the toggle of its own config dir, not the last one set.
func TestLoomContextProgram_ReadsItsOwnConfigDirsToggle(t *testing.T) {
	on, off := t.TempDir(), t.TempDir()
	assert.NoError(t, WriteLoomContextFiles(on, false))
	assert.NoError(t, WriteLoomContextFiles(off, false))
	SetLoomContextEnabled(on, true)
	SetLoomContextEnabled(off, false)

	assert.Contains(t, loomContextProgram("claude", on, false), "--append-system-prompt-file")
	assert.Equal(t, "claude", loomContextProgram("claude", off, false))
	assert.Equal(t, "claude", loomContextProgram("claude", t.TempDir(), false), "a dir never set reads as off")
}

// A subagent's cut is the subagent head, then its parent's head and the
// shared fragment. The sessions fragment is the parent's alone: messaging
// and starting sessions is its job.
func TestSubagentContext_IsTheParentsWithoutOtherSessions(t *testing.T) {
	for name, head := range map[string][]byte{"worktree": loomContextWorktreeHead, "workspace": loomContextMainHead} {
		parent := string(loomContextFile(head, false))
		cut := string(subagentContextFile(head, false))

		assert.Equal(t, string(loomContextSubagentHead)+"\n"+string(head)+"\n"+string(loomContextShared), cut, name)
		assert.Contains(t, cut, "**Heavy work goes through loom's work queue.**", name)
		assert.Contains(t, parent, "## Other sessions", name)
		assert.NotContains(t, cut, "## Other sessions", name)
		assert.NotContains(t, cut, "loom session send", name)
	}
}

// A subagent that ends its turn to wait has reported: its cut alone says how to
// wait inside the turn, before the shared fragment it takes that from.
func TestSubagentContext_SaysHowToWaitForAJob(t *testing.T) {
	section := string(loomContextSubagentHead)
	at := strings.Index(section, "\n## Waiting for a job\n")
	require.GreaterOrEqual(t, at, 0)
	section = section[at:]
	for _, want := range []string{
		"**Stay in your turn until the job has ended:** `loom job wait N --for 170`, with Bash's `timeout` at 180000,",
		"**Never end your turn to wait**, neither for a job nor for a command in the background,",
		"**A `[loom] job N` message tells you nothing new** when a wait has shown you that job's end. " +
			"If such a message wakes you after your report, nothing has changed: say so in one line, and if you are asked for your report again, hand back that line alone. If no wait has shown you the job's end, the message is news: finish the work and report.",
	} {
		assert.Contains(t, section, want)
	}
	for _, withFlow := range []bool{false, true} {
		for name, head := range map[string][]byte{"worktree": loomContextWorktreeHead, "workspace": loomContextMainHead} {
			assert.Equal(t, 1, strings.Count(string(subagentContextFile(head, withFlow)), section), name)
			assert.NotContains(t, string(loomContextFile(head, withFlow)), "Waiting for a job", name)
		}
	}
}

// The shared fragment says how a subagent waits, since a fork has its parent's
// context and no cut of its own, promises no agent that it may end its turn, and
// says what a Bash timeout does to a follower.
func TestLoomContextShared_WhoFollowsAJobAndHow(t *testing.T) {
	shared := string(loomContextShared)
	assert.Contains(t, shared, "- **Or follow it:** in the main conversation, `loom job run -d \"<what>\" -- <cmd>` with Bash's `run_in_background`,")
	assert.Contains(t, shared, "the message goes back to whoever did, a subagent included. A result loom can't place")
	assert.Contains(t, shared, "A Bash timeout can move the follower to the background, where it goes on. "+
		"A subagent, a fork included, waits in its turn instead: `loom job wait N --for 170`, with Bash's `timeout` at 180000, again until the job has ended.\n")
	assert.NotContains(t, shared, "end its turn")
	assert.NotContains(t, shared, "A timeout, an interrupt")
}

// Claude passes a SubagentStart hook's additionalContext inline only up to
// 10,000 characters; past that it writes the text to a file and hands the
// subagent a 2,000-character preview. A byte count bounds the characters.
func TestSubagentContext_FitsClaudesInlineCap(t *testing.T) {
	for name, head := range map[string][]byte{"worktree": loomContextWorktreeHead, "workspace": loomContextMainHead} {
		assert.Less(t, len(subagentContextFile(head, true)), 10000, name+", with the flow fragment")
	}
}

// A launch's subagents get the cut of the prompt the launch itself gets,
// and none when it gets none: the feature off, its file missing, or a
// program other than Claude.
func TestSubagentBrief_FollowsTheParentsContext(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, WriteLoomContextFiles(dir, false))
	SetLoomContextEnabled(dir, true)

	assert.Equal(t, string(subagentContextFile(loomContextWorktreeHead, false)), subagentBrief("claude", dir, false))
	assert.Equal(t, string(subagentContextFile(loomContextMainHead, false)), subagentBrief("claude", dir, true))
	assert.Empty(t, subagentBrief("aider", dir, false))

	missing := t.TempDir()
	SetLoomContextEnabled(missing, true)
	assert.Empty(t, subagentBrief("claude", missing, false), "no prompt file, no flag, no brief")

	SetLoomContextEnabled(dir, false)
	assert.Empty(t, subagentBrief("claude", dir, false))
}

func TestLoomContextFlow_TeachesSubmitAndNamesNoRemovedSkill(t *testing.T) {
	text := string(loomContextFlow)
	for _, want := range []string{"loom flow submit", "loom flow run start", "/flow:init", "/flow:retro"} {
		assert.Contains(t, text, want)
	}
	for _, gone := range []string{"/flow:draft", "/flow:run", "/clear"} {
		assert.NotContains(t, text, gone)
	}
}

func TestLoomContext_TheFlowFragmentFollowsTheSetting(t *testing.T) {
	on, off := t.TempDir(), t.TempDir()
	require.NoError(t, WriteLoomContextFiles(on, true))
	require.NoError(t, WriteLoomContextFiles(off, false))
	for _, name := range []string{loomContextFileWorktree, loomContextFileWorkspace} {
		withFlow, err := os.ReadFile(filepath.Join(on, name))
		require.NoError(t, err)
		without, err := os.ReadFile(filepath.Join(off, name))
		require.NoError(t, err)
		assert.Contains(t, string(withFlow), "## The agent flow", name)
		assert.NotContains(t, string(without), "## The agent flow", name)
	}
	SetLoomContextEnabled(on, true)
	SetFlowEnabled(on, true)
	t.Cleanup(func() { SetLoomContextEnabled(on, false); SetFlowEnabled(on, false) })
	assert.Contains(t, subagentBrief("claude", on, false), "## The agent flow")
	SetFlowEnabled(on, false)
	assert.NotContains(t, subagentBrief("claude", on, false), "## The agent flow")
}

// The flow fragment keeps only what is general to flow: loom's superpowers
// carries the design steps (writing-plans' Supervised offer, the builder
// check, brainstorming's spike) and flow's design-session guide the
// procedure, both loaded only when used (the flow injections design).
func TestLoomContext_TheFlowFragmentKeepsOnlyWhatIsGeneralToFlow(t *testing.T) {
	flow := string(loomContextFlow)
	for _, want := range []string{"the owner's to type", "loom flow check-plan", "loom flow path docs/dispatch.md"} {
		assert.Contains(t, flow, want)
	}
	for _, gone := range []string{"**Supervised**", "Subagent-driven", "builder-check", "skeleton", "spike", "loom flow estimate", "## Delivery"} {
		assert.NotContains(t, flow, gone)
	}
}

// An agent told that a kill deletes everything, or nothing, acts on it: both
// texts that name a kill say what it keeps and what it doesn't.
func TestLoomContext_SaysWhatAKillKeeps(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteLoomContextFiles(dir, false))
	b, err := os.ReadFile(filepath.Join(dir, "claude-loom-context.md"))
	require.NoError(t, err)
	text := string(b)

	assert.Contains(t, text, "ignored files are lost, and work never committed or merged stays for 30 days under a git ref.")
	assert.Contains(t, text, "removes that session's worktree, ignored files included, and the branch loom made for it, and keeps uncommitted and unmerged work under a git ref for 30 days;")
	assert.NotContains(t, text, "whatever was never merged or pushed")
}
