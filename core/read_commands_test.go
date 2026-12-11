package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// touch writes an empty file at the slash-separated path under dir.
func touch(t *testing.T, dir, path string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(path))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, nil, 0o644))
}

// labelled is list's sources after labelCommands, by name.
func labelled(list []ModCommand, worktree, main, config string) map[string]string {
	out := map[string]string{}
	for _, c := range labelCommands(list, worktree, main, config) {
		out[c.Name] = c.Source
	}
	return out
}

func userCommands(names ...string) []ModCommand {
	var list []ModCommand
	for _, n := range names {
		list = append(list, ModCommand{Name: n, Source: "user"})
	}
	return list
}

// A user command is the project's when its file is in the project's .claude
// folder and not the person's: a command file, a skill, one in a subfolder
// (name:path), the person's winning a tie.
func TestLabelCommands(t *testing.T) {
	worktree, main, config := t.TempDir(), t.TempDir(), t.TempDir()
	touch(t, worktree, ".claude/commands/release.md")
	touch(t, worktree, ".claude/skills/ship/SKILL.md")
	touch(t, worktree, ".claude/commands/fe/button.md")
	touch(t, worktree, ".claude/commands/shared.md")
	touch(t, config, "commands/shared.md")
	touch(t, config, "skills/mine/SKILL.md")
	touch(t, config, "commands/theirs/deep.md")

	list := append(userCommands("release", "ship", "fe:button", "shared", "mine", "theirs:deep", "nowhere"),
		ModCommand{Name: "exit", Source: "builtin", Description: "Exit"},
		ModCommand{Name: "review:pr", Source: "plugin", Plugin: "review"},
		ModCommand{Name: "release", Source: "plugin", Plugin: "other"},
		ModCommand{Name: "server:prompt (MCP)", Source: "mcp"},
	)
	got := labelCommands(list, worktree, main, config)

	assert.Equal(t, []ModCommand{
		{Name: "release", Source: "project"},
		{Name: "ship", Source: "project"},
		{Name: "fe:button", Source: "project"},
		{Name: "shared", Source: "user"},
		{Name: "mine", Source: "user"},
		{Name: "theirs:deep", Source: "user"},
		{Name: "nowhere", Source: "user"},
		{Name: "exit", Source: "builtin", Description: "Exit"},
		{Name: "review:pr", Source: "plugin", Plugin: "review"},
		{Name: "release", Source: "plugin", Plugin: "other"},
		{Name: "server:prompt (MCP)", Source: "mcp"},
	}, got, "order, descriptions and every other source are kept")
	assert.Equal(t, "user", list[0].Source, "the list given is not changed")
}

// A worktree with no .claude/skills folder at its root reads the main
// checkout's, as Claude does; once it has the folder, only its own count.
func TestLabelCommands_AWorktreeWithoutTheFolderReadsTheMainCheckouts(t *testing.T) {
	worktree, main, config := t.TempDir(), t.TempDir(), t.TempDir()
	touch(t, main, ".claude/skills/borrowed/SKILL.md")
	touch(t, main, ".claude/commands/lent.md")

	assert.Equal(t, map[string]string{"borrowed": "project", "lent": "project"},
		labelled(userCommands("borrowed", "lent"), worktree, main, config))

	require.NoError(t, os.MkdirAll(filepath.Join(worktree, ".claude", "skills"), 0o755))
	assert.Equal(t, map[string]string{"borrowed": "user", "lent": "project"},
		labelled(userCommands("borrowed", "lent"), worktree, main, config),
		"the worktree's skills folder hides the main checkout's, its commands do not")

	require.NoError(t, os.MkdirAll(filepath.Join(worktree, ".claude", "commands"), 0o755))
	assert.Equal(t, map[string]string{"borrowed": "user", "lent": "user"},
		labelled(userCommands("borrowed", "lent"), worktree, main, config))
}

// With no config dir, loom can't have checked the person's own files, so
// nothing is the project's.
func TestLabelCommands_WithoutAConfigDirEveryUserEntryStaysUser(t *testing.T) {
	worktree, main := t.TempDir(), t.TempDir()
	touch(t, worktree, ".claude/commands/release.md")
	touch(t, main, ".claude/skills/ship/SKILL.md")

	assert.Equal(t, map[string]string{"release": "user", "ship": "user"},
		labelled(userCommands("release", "ship"), worktree, main, ""))
}

// A stat of the person's folders that fails for any reason but the file not
// being there leaves the entry user.
func TestLabelCommands_AFailedLookInThePersonsFoldersLeavesTheEntryUser(t *testing.T) {
	worktree, config := t.TempDir(), t.TempDir()
	touch(t, worktree, ".claude/commands/release.md")
	touch(t, worktree, ".claude/skills/ship/SKILL.md")
	require.NoError(t, os.WriteFile(filepath.Join(config, "skills"), nil, 0o644), "skills is a file: a stat under it is ENOTDIR")

	assert.Equal(t, map[string]string{"release": "user", "ship": "user"},
		labelled(userCommands("release", "ship"), worktree, "", config))
}

// A name that would leave the folders never makes loom look outside them:
// each of these would reach a file of the worktree if it were joined onto the
// folders as it is.
func TestLabelCommands_ANameThatLeavesTheFoldersIsLookedUpNowhere(t *testing.T) {
	root := t.TempDir()
	worktree, config := filepath.Join(root, "wt"), filepath.Join(root, "cfg")
	touch(t, worktree, ".claude/commands/real.md")
	touch(t, worktree, ".claude/skills/x/SKILL.md")
	touch(t, worktree, "escape.md")
	require.NoError(t, os.MkdirAll(config, 0o755))

	names := []string{"../../escape", "../skills/x", "a/b", `a\b`, ".", "..", "a::b", ":a"}
	got := labelled(userCommands(names...), worktree, "", config)
	for _, n := range names {
		assert.Equal(t, "user", got[n], n)
	}
	assert.Equal(t, "project", labelled(userCommands("real", "x"), worktree, "", config)["real"], "an ordinary name still labels")
	assert.Equal(t, "project", labelled(userCommands("real", "x"), worktree, "", config)["x"])
}

// A started Claude session whose worktree is where its project files go.
func commandsFixture(t *testing.T, list []ModCommand) (*Model, *session.Instance, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	withMod(t)
	m := NewForTest(Options{})
	inst := modInst(t, m, "x")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Commands: list}))
	m.Drain()
	wt := inst.GetWorktreePath()
	require.NotEmpty(t, wt, "fixture: a started session has a worktree")
	return m, inst, wt
}

// ReadCommands answers the list as the mod gave it, in its order, each entry
// labelled and ruled: a project file is project, a built-in loom doesn't run
// is refused, and a name a built-in and a user skill share is refused for
// both.
func TestReadCommands_AnswersTheListLabelledAndRuled(t *testing.T) {
	m, inst, wt := commandsFixture(t, []ModCommand{
		{Name: "compact", Source: "builtin", Description: "Keep a summary"},
		{Name: "model", Source: "builtin"},
		{Name: "clear", Source: "builtin"},
		{Name: "code-review", Source: "builtin", Description: "Review"},
		{Name: "code-review", Source: "user"},
		{Name: "release", Source: "user", Description: "Cut a release"},
		{Name: "review:pr", Source: "plugin", Description: "Review a PR", Plugin: "review"},
		{Name: "server:prompt (MCP)", Source: "mcp"},
	})
	touch(t, wt, ".claude/commands/release.md")

	m.ReadCommands(m.idOf(inst), 5)
	rs := replies(run(m, m.Drain()))

	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, ReqID(5), rs[0].Req)
	const builtin = " is a built-in loom doesn't run from a reply: it may open a menu or end the session"
	assert.Equal(t, []CommandEntry{
		{Name: "compact", Description: "Keep a summary", Source: "builtin", Args: "optional", Runnable: true},
		{Name: "model", Source: "builtin", Args: "required", Runnable: true},
		{Name: "clear", Source: "builtin", Args: "none", Runnable: true},
		{Name: "code-review", Description: "Review", Source: "builtin", Args: "optional", Refusal: "/code-review" + builtin},
		{Name: "code-review", Source: "user", Args: "optional", Refusal: "/code-review" + builtin},
		{Name: "release", Description: "Cut a release", Source: "project", Args: "optional", Runnable: true},
		{Name: "review:pr", Description: "Review a PR", Source: "plugin", Plugin: "review", Args: "optional", Runnable: true},
		{Name: "server:prompt (MCP)", Source: "mcp", Args: "optional", Refusal: "loom doesn't run an MCP server's prompt from a chat"},
	}, rs[0].Commands.Entries)
	listedAt := m.mods[inst].listedAt
	assert.False(t, listedAt.IsZero())
	assert.Equal(t, listedAt, rs[0].Commands.At, "when the mod's list was recorded")
}

// Whatever the list marks runnable, send runs, and whatever it marks
// otherwise, send refuses with the very text the list gives.
func TestReadCommands_RunnableAgreesWithSend(t *testing.T) {
	withMod(t)
	m := NewForTest(Options{})
	inst := commandInst(t, m)
	id := m.idOf(inst)

	m.ReadCommands(id, 4)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	require.Len(t, rs[0].Commands.Entries, len(sessionCommands))

	var runnable, refused int
	for i, e := range rs[0].Commands.Entries {
		text := "/" + e.Name
		if e.Args == "required" {
			text += " x"
		}
		req := ReqID(100 + i)
		m.Send(id, Message{Text: text, Origin: OriginWeb}, req)
		got := replies(m.Drain())
		if e.Runnable {
			runnable++
			assert.Empty(t, e.Refusal, e.Name)
			assert.Empty(t, got, "%s: send queues it", e.Name)
			// Queued is not enough: the message must be the mod's, as this
			// command. Its run is reported so the next entry starts clean.
			msgs, _, err := m.ModInbox("L1", "")
			require.NoError(t, err, e.Name)
			require.Len(t, msgs, 1, "%s: send hands the mod one message", e.Name)
			assert.Equal(t, e.Name, msgs[0].Command, e.Name)
			if e.Args == "required" {
				assert.Equal(t, "x", msgs[0].Args, e.Name)
			} else {
				assert.Empty(t, msgs[0].Args, e.Name)
			}
			require.NoError(t, m.ModEvents("L1", []ModEvent{{Kind: "queued", ID: msgs[0].ID}, {Kind: "complete", ID: msgs[0].ID}}), e.Name)
			m.Drain()
			continue
		}
		refused++
		require.Len(t, got, 1, e.Name)
		require.ErrorIs(t, got[0].Err, ErrRefused, e.Name)
		assert.EqualError(t, got[0].Err, "send to x: "+e.Refusal, e.Name)
	}
	assert.Positive(t, runnable)
	assert.Positive(t, refused)
}

// With no list there is none to show, and the refusal says why: a mod that
// has not said hello, one that predates slash commands, and a Claude that
// listed nothing.
func TestReadCommands_RefusesWithoutAList(t *testing.T) {
	for _, c := range []struct {
		name  string
		hello *ModHello
		want  string
	}{
		{"no hello", nil, "list the commands of x: this session's loom mod has not said hello yet: try again in a moment"},
		{"an older mod", &ModHello{Mod: 1}, "list the commands of x: this session's loom mod predates slash commands: pause and resume the session to update it"},
		{"an empty list", &ModHello{Mod: 1, Commands: []ModCommand{}}, "list the commands of x: this session's Claude has not listed its commands yet: try again in a moment"},
		{"a list of nothing loom can show", &ModHello{Mod: 1, Commands: []ModCommand{{Name: "odd", Source: "elsewhere"}}}, "list the commands of x: this session's Claude has not listed its commands yet: try again in a moment"},
	} {
		t.Run(c.name, func(t *testing.T) {
			withMod(t)
			m := NewForTest(Options{})
			inst := modInst(t, m, "x")
			if c.hello != nil {
				require.NoError(t, m.ModHello("L1", *c.hello))
				m.Drain()
			}

			m.ReadCommands(m.idOf(inst), 5)

			out := m.Drain()
			assert.Empty(t, out.Jobs, "nothing runs")
			rs := replies(out)
			require.Len(t, rs, 1)
			assert.ErrorIs(t, rs[0].Err, ErrRefused)
			assert.EqualError(t, rs[0].Err, c.want)
		})
	}
}

// A launch with no mod at all (the daemon serves none) is refused as send
// refuses it, in the phone's words.
func TestReadCommands_RefusesALaunchWithNoMod(t *testing.T) {
	m := NewForTest(Options{})
	inst := activeInst(t, m, "x")
	require.Empty(t, session.ModSocket(), "fixture: no mod socket")
	require.Equal(t, modAbsent, m.linkFor(inst).live, "fixture")

	m.ReadCommands(m.idOf(inst), 5)

	out := m.Drain()
	assert.Empty(t, out.Jobs)
	rs := replies(out)
	require.Len(t, rs, 1)
	assert.ErrorIs(t, rs[0].Err, ErrRefused)
	assert.EqualError(t, rs[0].Err, "list the commands of x: this loom daemon serves no loom mod, so it cannot deliver a reply")
}

// A session on an account loom can't name still answers, with every user
// entry user: the person's own files can't have been looked in.
func TestReadCommands_LabelsStayUserWhenTheAccountIsUnknown(t *testing.T) {
	m, inst, wt := commandsFixture(t, []ModCommand{{Name: "compact", Source: "builtin"}, {Name: "release", Source: "user"}})
	touch(t, wt, ".claude/commands/release.md")
	session.SetAccountDirs(map[string]string{}, nil)
	// (nil, nil) is what every test of this package restores: session has no
	// getter, and an empty published registry resolves a named account as the
	// unset default does (a *MissingAccountError).
	t.Cleanup(func() { session.SetAccountDirs(nil, nil) })
	inst.SetAccount("gone")
	_, err := inst.ClaudeConfigDir()
	var missing *session.MissingAccountError
	require.ErrorAs(t, err, &missing, "fixture")

	m.ReadCommands(m.idOf(inst), 5)
	rs := replies(run(m, m.Drain()))

	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	require.Len(t, rs[0].Commands.Entries, 2)
	assert.Equal(t, "user", rs[0].Commands.Entries[1].Source)
	assert.True(t, rs[0].Commands.Entries[1].Runnable)
}

// The same session on its default account labels the same file project, so
// the case above is the account's doing.
func TestReadCommands_ALabelNeedsTheConfigDirToBeKnown(t *testing.T) {
	m, inst, wt := commandsFixture(t, []ModCommand{{Name: "release", Source: "user"}})
	touch(t, wt, ".claude/commands/release.md")

	m.ReadCommands(m.idOf(inst), 5)
	rs := replies(run(m, m.Drain()))

	require.Len(t, rs, 1)
	require.Len(t, rs[0].Commands.Entries, 1)
	assert.Equal(t, "project", rs[0].Commands.Entries[0].Source)
}

// A failed job answers its error, and a result carries its list home.
func TestReadCommands_AResultReachesItsReply(t *testing.T) {
	m := NewForTest(Options{})
	id := m.idOf(activeInst(t, m, "x"))
	boom := errors.New("boom")
	view := CommandsView{Entries: []CommandEntry{{Name: "compact", Runnable: true}}, At: time.Now().Round(0)}

	m.Deliver(tracked{req: 5, id: id, result: CommandsResultForTest(CommandsView{}, boom)})
	m.Deliver(tracked{req: 6, id: id, result: CommandsResultForTest(view, nil)})

	rs := replies(m.Drain())
	require.Len(t, rs, 2)
	assert.Equal(t, boom, rs[0].Err)
	assert.Empty(t, rs[0].Commands.Entries)
	require.NoError(t, rs[1].Err)
	assert.Equal(t, view, rs[1].Commands)
}
