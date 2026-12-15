package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landInst is a Running session on a worktree of repo, branched at main with
// one commit of its own; it returns the instance and the tree's tip.
func landInst(t *testing.T, repo, title string) (*session.Instance, string) {
	t.Helper()
	base := revParse(t, repo, "main")
	tree := filepath.Join(t.TempDir(), title)
	runGit(t, repo, "worktree", "add", "-q", "-b", "b-"+title, tree)
	require.NoError(t, os.WriteFile(filepath.Join(tree, "l.txt"), []byte("landed\n"), 0o644))
	runGit(t, tree, "add", "l.txt")
	runGit(t, tree, "commit", "-qm", "land me")
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: tree, SessionName: title, BranchName: "b-" + title, BaseCommitSHA: base},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	return inst, revParse(t, tree, "HEAD")
}

func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", rev).Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func landModel(t *testing.T, inst *session.Instance) (*Model, InstanceID) {
	t.Helper()
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)
	return m, m.idOf(inst)
}

func TestLand_RepliesWithTheLanding(t *testing.T) {
	repo := gitRepo(t)
	inst, tip := landInst(t, repo, "lander")
	m, id := landModel(t, inst)

	m.Land(id, "", 7)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, ReqID(7), rs[0].Req)
	assert.Equal(t, id, rs[0].ID)
	assert.Equal(t, git.Landing{Base: "main", Head: tip}, rs[0].Landing)
	assert.Equal(t, tip, revParse(t, repo, "main"))
}

func TestLand_ARefusalRepliesAndIsANotice(t *testing.T) {
	repo := gitRepo(t)
	inst, tip := landInst(t, repo, "lander")
	m, id := landModel(t, inst)
	require.NoError(t, os.WriteFile(filepath.Join(inst.GetWorktreePath(), "stray.txt"), []byte("x"), 0o644))
	before := revParse(t, repo, "main")

	m.Land(id, "", 8)
	out := run(m, m.Drain())
	const text = "land lander: the worktree has 1 uncommitted file: commit or push them first"
	rs := replies(out)
	require.Len(t, rs, 1)
	require.EqualError(t, rs[0].Err, text)
	assert.Equal(t, git.Landing{}, rs[0].Landing)
	var notices []string
	for _, ev := range out.Events {
		if n, ok := ev.(Notice); ok && n.Err != nil {
			notices = append(notices, n.Err.Error())
		}
	}
	assert.Equal(t, []string{text}, notices)
	assert.Equal(t, before, revParse(t, repo, "main"), "a refusal moves nothing")
	assert.NotEqual(t, tip, before)
}

// TestLand_AHeadThatIsNotTheTipIsRefused: the head a request carries reaches
// the landing, which refuses a branch that moved since it was reviewed.
func TestLand_AHeadThatIsNotTheTipIsRefused(t *testing.T) {
	repo := gitRepo(t)
	inst, reviewed := landInst(t, repo, "lander")
	tree := inst.GetWorktreePath()
	require.NoError(t, os.WriteFile(filepath.Join(tree, "later.txt"), []byte("later\n"), 0o644))
	runGit(t, tree, "add", "later.txt")
	runGit(t, tree, "commit", "-qm", "later")
	tip := revParse(t, tree, "HEAD")
	m, id := landModel(t, inst)
	before := revParse(t, repo, "main")

	m.Land(id, reviewed, 9)
	rs := replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.EqualError(t, rs[0].Err, "land lander: the branch moved since it was reviewed: its tip is "+tip[:12]+", not "+reviewed[:12])
	assert.Equal(t, before, revParse(t, repo, "main"), "a refusal moves nothing")

	m.Land(id, tip, 10)
	rs = replies(run(m, m.Drain()))
	require.Len(t, rs, 1)
	require.NoError(t, rs[0].Err)
	assert.Equal(t, git.Landing{Base: "main", Head: tip}, rs[0].Landing)
}

// TestDeliverLand_ASuccessIsNoNotice: Deliver knows a landing (it logs no
// unknown result for one), a success raises no notice, and a failure raises
// its error.
func TestDeliverLand_ASuccessIsNoNotice(t *testing.T) {
	path := log.LogFilePath()
	require.NotEmpty(t, path, "the test log")
	var before int64
	if fi, err := os.Stat(path); err == nil {
		before = fi.Size()
	}
	m := NewForTest(Options{})

	m.Deliver(landResult{landing: git.Landing{Base: "main", Head: "x"}})
	assert.Empty(t, m.Drain().Events)

	m.Deliver(landResult{err: errors.New("land x: refused")})
	var notices []string
	for _, ev := range m.Drain().Events {
		if n, ok := ev.(Notice); ok && n.Err != nil {
			notices = append(notices, n.Err.Error())
		}
	}
	assert.Equal(t, []string{"land x: refused"}, notices, "a failed landing is a notice")

	logged, err := os.ReadFile(path)
	require.NoError(t, err)
	if int64(len(logged)) >= before {
		logged = logged[before:]
	}
	for _, line := range strings.Split(string(logged), "\n") {
		if strings.Contains(line, "deliver.unknown_result") {
			assert.NotContains(t, line, "landResult", "Deliver has a case for a landing")
		}
	}
}
