package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// placementModel is a model whose queue and remote.json load from a
// throwaway global dir (no remote.json yet), with one registered workspace,
// "alpha", at a fresh directory. It returns the model, that directory, and the
// key the workspace's setting is kept under: its canonical path.
func placementModel(t *testing.T) (m *Model, repo, key string) {
	t.Helper()
	m = wqModel(t)
	m.initRemote()
	repo = t.TempDir()
	m.SetRegistryForTest(&config.WorkspaceRegistry{Workspaces: []config.Workspace{{Name: "alpha", Path: repo}}})
	return m, repo, config.CanonicalPath(repo)
}

// setRemote asks m to set workspace name's setting as request 3 and returns
// the one Reply.
func setRemote(t *testing.T, m *Model, name string, set WorkspaceRemote) Reply {
	t.Helper()
	m.SetWorkspaceRemote(name, set, 3)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(3), rs[0].Req)
	return rs[0]
}

// getRemote asks m for workspace name's setting as request 5 and returns the
// one Reply.
func getRemote(t *testing.T, m *Model, name string) Reply {
	t.Helper()
	m.GetWorkspaceRemote(name, 5)
	rs := replies(m.Drain())
	require.Len(t, rs, 1)
	assert.Equal(t, ReqID(5), rs[0].Req)
	return rs[0]
}

// nameList is n distinct names, N0, N1, …: valid environment names, and valid
// patterns.
func nameList(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("N%d", i)
	}
	return out
}

func TestSetWorkspaceRemote_KeepsTheSettingByCanonicalPathAndWritesIt(t *testing.T) {
	m, _, key := placementModel(t)
	set := WorkspaceRemote{On: true, Env: []string{"RUST_LOG", "CI"}, SecretPatterns: []string{"*.token"}}

	r := setRemote(t, m, "alpha", set)

	require.NoError(t, r.Err)
	assert.Equal(t, set, r.WorkspaceRemote, "the reply carries what is stored")
	assert.Equal(t, map[string]WorkspaceRemote{key: set}, m.remote.workspaces)
	var f struct {
		Workspaces map[string]struct {
			RemoteJobs     bool     `json:"remote_jobs"`
			RemoteEnv      []string `json:"remote_env"`
			SecretPatterns []string `json:"secret_patterns"`
		} `json:"workspaces"`
	}
	require.NoError(t, json.Unmarshal(remoteFileBytes(t, m), &f))
	require.Contains(t, f.Workspaces, key, "written under the canonical path")
	assert.True(t, f.Workspaces[key].RemoteJobs)
	assert.Equal(t, []string{"RUST_LOG", "CI"}, f.Workspaces[key].RemoteEnv)
	assert.Equal(t, []string{"*.token"}, f.Workspaces[key].SecretPatterns)

	r = setRemote(t, m, "alpha", WorkspaceRemote{})
	require.NoError(t, r.Err)
	assert.Equal(t, map[string]WorkspaceRemote{key: {}}, m.remote.workspaces, "a setting is replaced whole, and an off one is still kept")
}

func TestSetWorkspaceRemote_AWorkspaceRegisteredBySymlinkIsKeptByItsRealPath(t *testing.T) {
	m, repo, key := placementModel(t)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(repo, link))
	m.SetRegistryForTest(&config.WorkspaceRegistry{Workspaces: []config.Workspace{{Name: "alpha", Path: link}}})

	require.NoError(t, setRemote(t, m, "alpha", WorkspaceRemote{On: true}).Err)

	assert.Contains(t, m.remote.workspaces, key, "the canonical path, not the link")
	assert.NotContains(t, m.remote.workspaces, link)
	got, ok := m.workspaceRemoteFor(filepath.Join(repo, "sub"))
	assert.True(t, ok, "a job under the real path finds it")
	assert.True(t, got.On)
}

func TestSetWorkspaceRemote_RefusesWhatItCannotKeepAndChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workspace string
		set       WorkspaceRemote
		want      string
	}{
		{"an unknown workspace", "nope", WorkspaceRemote{On: true}, `workspace "nope" is not registered`},
		{"an env assignment", "alpha", WorkspaceRemote{Env: []string{"A=b"}}, "--env takes a variable's name, not NAME=VALUE"},
		{"an empty env name", "alpha", WorkspaceRemote{Env: []string{""}}, "--env takes a variable's name, not NAME=VALUE"},
		{"too many env names", "alpha", WorkspaceRemote{Env: nameList(sched.MaxRemoteEnv + 1)}, fmt.Sprintf("at most %d --env names", sched.MaxRemoteEnv)},
		{"a malformed pattern", "alpha", WorkspaceRemote{SecretPatterns: []string{"["}}, "syntax error in pattern"},
		{"a pattern holding a slash", "alpha", WorkspaceRemote{SecretPatterns: []string{"a/b"}}, "/"},
		{"a pattern past 256 bytes", "alpha", WorkspaceRemote{SecretPatterns: []string{strings.Repeat("a", 257)}}, "a secret pattern is 257 bytes: at most 256"},
		{"too many patterns", "alpha", WorkspaceRemote{SecretPatterns: nameList(remote.MaxPatterns + 1)}, fmt.Sprintf("at most %d --secret patterns", remote.MaxPatterns)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _ := placementModel(t)

			r := setRemote(t, m, tc.workspace, tc.set)

			require.Error(t, r.Err)
			assert.ErrorIs(t, r.Err, ErrRefused)
			assert.Contains(t, r.Err.Error(), tc.want)
			assert.Empty(t, m.remote.workspaces)
			assert.NoFileExists(t, m.remote.path, "nothing was written")
		})
	}
}

func TestSetWorkspaceRemote_TakesTheLimitsThemselves(t *testing.T) {
	m, _, key := placementModel(t)
	set := WorkspaceRemote{On: true, Env: nameList(sched.MaxRemoteEnv), SecretPatterns: nameList(remote.MaxPatterns)}

	r := setRemote(t, m, "alpha", set)

	require.NoError(t, r.Err)
	assert.Equal(t, set, m.remote.workspaces[key])
}

func TestSetWorkspaceRemote_IsRefusedWhileTheFileIsLeftAlone(t *testing.T) {
	m, _, _ := placementModel(t)
	m.remote.loadErr, m.remote.newer = "remote.json is from a newer loom: version 2", true

	r := setRemote(t, m, "alpha", WorkspaceRemote{On: true})

	require.Error(t, r.Err)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Equal(t, "remote.json is left alone: remote.json is from a newer loom: version 2", r.Err.Error(), "refused before anything is changed, not by the failed save")
	assert.Empty(t, m.remote.workspaces)
}

func TestSetWorkspaceRemote_AFailedWriteKeepsTheOldSetting(t *testing.T) {
	m, _, key := placementModel(t)
	old := WorkspaceRemote{On: true, Env: []string{"A"}}
	require.NoError(t, setRemote(t, m, "alpha", old).Err)
	blockRemotePath(t, m)

	r := setRemote(t, m, "alpha", WorkspaceRemote{On: false})

	require.Error(t, r.Err)
	assert.ErrorContains(t, r.Err, "set remote jobs:")
	assert.Equal(t, map[string]WorkspaceRemote{key: old}, m.remote.workspaces, "the old setting is put back")

	fresh, _, _ := placementModel(t)
	blockRemotePath(t, fresh)
	r = setRemote(t, fresh, "alpha", WorkspaceRemote{On: true})
	require.Error(t, r.Err)
	assert.Empty(t, fresh.remote.workspaces, "and a first setting is taken back out")
}

func TestSetWorkspaceRemote_KeepsACopyOfTheLists(t *testing.T) {
	m, _, key := placementModel(t)
	env := []string{"A"}

	require.NoError(t, setRemote(t, m, "alpha", WorkspaceRemote{Env: env}).Err)
	env[0] = "Z"

	assert.Equal(t, []string{"A"}, m.remote.workspaces[key].Env)
}

func TestGetWorkspaceRemote_AnswersWithTheStoredSettingOrAnEmptyOne(t *testing.T) {
	m, _, _ := placementModel(t)

	r := getRemote(t, m, "alpha")
	require.NoError(t, r.Err)
	assert.Equal(t, WorkspaceRemote{}, r.WorkspaceRemote, "a workspace with no setting is off")

	set := WorkspaceRemote{On: true, Env: []string{"A"}, SecretPatterns: []string{"*.token"}}
	require.NoError(t, setRemote(t, m, "alpha", set).Err)
	r = getRemote(t, m, "alpha")
	require.NoError(t, r.Err)
	assert.Equal(t, set, r.WorkspaceRemote)

	r = getRemote(t, m, "nope")
	require.Error(t, r.Err)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), `workspace "nope" is not registered`)
}

func TestGetWorkspaceRemote_IsRefusedWhileTheFileIsLeftAlone(t *testing.T) {
	m, _, _ := placementModel(t)
	m.remote.loadErr, m.remote.newer = "remote.json is from a newer loom: version 2", true

	r := getRemote(t, m, "alpha")

	require.Error(t, r.Err)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "remote.json is left alone", "an empty answer would read as off")
}

func TestWorkspaceRemoteFor_FindsTheWorkspaceHoldingTheFolder(t *testing.T) {
	m, repo, _ := placementModel(t)
	sub := filepath.Join(repo, "crates", "x")
	_, ok := m.workspaceRemoteFor(sub)
	assert.False(t, ok, "a workspace with no stored entry")

	set := WorkspaceRemote{On: true, Env: []string{"A"}}
	require.NoError(t, setRemote(t, m, "alpha", set).Err)

	got, ok := m.workspaceRemoteFor(sub)
	assert.True(t, ok)
	assert.Equal(t, set, got)
	_, ok = m.workspaceRemoteFor(t.TempDir())
	assert.False(t, ok, "a folder outside every workspace")

	got.Env[0] = "Z"
	again, _ := m.workspaceRemoteFor(sub)
	assert.Equal(t, []string{"A"}, again.Env, "the answer is a copy")

	m.SetRegistryForTest(nil)
	_, ok = m.workspaceRemoteFor(sub)
	assert.False(t, ok, "no registry: no workspace")
}

func TestWorkspaceRemoteFor_ALinkedWorktreeOutsideTheWorkspaceBelongsToItsReposWorkspace(t *testing.T) {
	m, repo, _ := placementModel(t)
	// A repository at repo, and a linked worktree of it elsewhere, laid out as
	// git does: the worktree's .git file names <repo>/.git/worktrees/lane,
	// whose commondir names the repository's own .git.
	gitdir := filepath.Join(repo, ".git", "worktrees", "lane")
	require.NoError(t, os.MkdirAll(gitdir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0o644))
	lane := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(lane, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644))
	sub := filepath.Join(lane, "crates", "x")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	set := WorkspaceRemote{On: true, Env: []string{"A"}, SecretPatterns: []string{"*.token"}}
	require.NoError(t, setRemote(t, m, "alpha", set).Err)

	got, ok := m.workspaceRemoteFor(sub)

	assert.True(t, ok, "the lane's repository is the workspace's")
	assert.Equal(t, set, got, "with the workspace's own Env and patterns")
	placement, env, _ := m.placeJob(sched.Submit{Cwd: sub})
	assert.Equal(t, sched.PlaceRemote, placement, "a job in the lane is placed by the workspace's setting")
	assert.Equal(t, []string{"A"}, env)

	_, ok = m.workspaceRemoteFor(t.TempDir())
	assert.False(t, ok, "a folder in no repository is still in no workspace")
	other := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(other, ".git"), 0o755))
	_, ok = m.workspaceRemoteFor(other)
	assert.False(t, ok, "a repository no workspace holds")
}

func TestWorkspaceRemoteFor_ALaneFolderBelongsToTheDeepestWorkspaceOfItsMainWorktreePath(t *testing.T) {
	m, repo, _ := placementModel(t)
	inner := filepath.Join(repo, "crates", "x")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	m.SetRegistryForTest(&config.WorkspaceRegistry{Workspaces: []config.Workspace{
		{Name: "alpha", Path: repo}, {Name: "beta", Path: inner},
	}})
	gitdir := filepath.Join(repo, ".git", "worktrees", "lane")
	require.NoError(t, os.MkdirAll(gitdir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0o644))
	lane := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(lane, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644))
	laneInner := filepath.Join(lane, "crates", "x")
	require.NoError(t, os.MkdirAll(laneInner, 0o755))
	require.NoError(t, setRemote(t, m, "alpha", WorkspaceRemote{On: true, Env: []string{"A"}}).Err)
	require.NoError(t, setRemote(t, m, "beta", WorkspaceRemote{On: true, Env: []string{"B"}}).Err)

	got, ok := m.workspaceRemoteFor(laneInner)

	require.True(t, ok)
	assert.Equal(t, []string{"B"}, got.Env, "the lane's crates/x is the main worktree's crates/x: the deeper workspace's")
	got, ok = m.workspaceRemoteFor(lane)
	require.True(t, ok)
	assert.Equal(t, []string{"A"}, got.Env, "the lane's top is the repository's own workspace")
}

func TestReply_TheWorkspaceRemoteCrossesTheWire(t *testing.T) {
	in := Reply{Req: 4, WorkspaceRemote: WorkspaceRemote{On: true, Env: []string{"A"}, SecretPatterns: []string{"*.token"}}}

	data, err := json.Marshal(in)
	require.NoError(t, err)

	var out Reply
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in.WorkspaceRemote, out.WorkspaceRemote, "a Reply has a wire form of its own (replyJSON): a field it does not list reads as zero")
}

func TestPlaceJob_FollowsTheWorkspaceAndTheFlags(t *testing.T) {
	on, off := &WorkspaceRemote{On: true}, &WorkspaceRemote{Env: []string{"A"}}
	for _, tc := range []struct {
		name      string
		entry     *WorkspaceRemote // the workspace's stored setting; nil for none
		outside   bool             // the job runs outside every workspace
		kind      string
		placement string
		want      string
	}{
		{"opted in, no flag", on, false, "", "", sched.PlaceRemote},
		{"opted in, --local", on, false, "", sched.PlaceLocal, ""},
		{"opted in, --remote", on, false, "", sched.PlaceRemote, sched.PlaceRemote},
		{"opted in, an agent job", on, false, sched.KindAgent, "", ""},
		{"opted in, a run job", on, false, sched.KindRun, "", ""},
		{"opted out, no flag", off, false, "", "", ""},
		{"opted out, --remote", off, false, "", sched.PlaceRemote, sched.PlaceRemote},
		{"no setting kept, no flag", nil, false, "", "", ""},
		{"no setting kept, --remote", nil, false, "", sched.PlaceRemote, sched.PlaceRemote},
		{"outside every workspace, no flag", on, true, "", "", ""},
		{"outside every workspace, --remote", on, true, "", sched.PlaceRemote, sched.PlaceRemote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, repo, key := placementModel(t)
			if tc.entry != nil {
				m.remote.setWorkspace(key, *tc.entry)
			}
			cwd := repo
			if tc.outside {
				cwd = t.TempDir()
			}

			got, _, warning := m.placeJob(sched.Submit{Cwd: cwd, Kind: tc.kind, Placement: tc.placement})

			assert.Equal(t, tc.want, got)
			assert.Empty(t, warning)
		})
	}
}

func TestPlaceJob_TheEnvNamesAreTheWorkspacesThenTheSubmissionsWithoutRepeats(t *testing.T) {
	m, repo, key := placementModel(t)
	m.remote.setWorkspace(key, WorkspaceRemote{On: true, Env: []string{"A", "B"}})

	placement, env, _ := m.placeJob(sched.Submit{Cwd: repo, RemoteEnv: []string{"B", "C"}})

	assert.Equal(t, sched.PlaceRemote, placement)
	assert.Equal(t, []string{"A", "B", "C"}, env)

	_, env, _ = m.placeJob(sched.Submit{Cwd: t.TempDir(), Placement: sched.PlaceRemote, RemoteEnv: []string{"C"}})
	assert.Equal(t, []string{"C"}, env, "a job outside the workspace has only its own names")

	placement, env, _ = m.placeJob(sched.Submit{Cwd: repo, Placement: sched.PlaceLocal, RemoteEnv: []string{"C"}})
	assert.Empty(t, placement)
	assert.Empty(t, env, "a local job carries no names")
}

func TestPlaceJob_ANewerRemoteFileRunsEveryBuildJobLocallyAndSaysSo(t *testing.T) {
	m, repo, key := placementModel(t)
	m.remote.setWorkspace(key, WorkspaceRemote{On: true})
	m.remote.loadErr, m.remote.newer = "remote.json is from a newer loom: version 2", true // as the store sets both
	const warning = "remote.json is from a newer loom; running locally"
	for _, tc := range []struct {
		name, kind, placement, warning string
	}{
		{"a build job in an opted-in workspace", "", "", warning},
		{"--remote", "", sched.PlaceRemote, warning},
		{"--local", "", sched.PlaceLocal, ""},
		{"an agent job", sched.KindAgent, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, env, w := m.placeJob(sched.Submit{Cwd: repo, Kind: tc.kind, Placement: tc.placement, RemoteEnv: []string{"A"}})

			assert.Empty(t, got)
			assert.Empty(t, env)
			assert.Equal(t, tc.warning, w)
		})
	}
}

func TestPlaceJob_ARemoteFileLeftAloneForAnyReasonRunsEveryBuildJobLocallyAndSaysSo(t *testing.T) {
	const reason = "remote.json holds an invalid value: env name \"A=B\""
	m, repo, key := placementModel(t)
	m.remote.setWorkspace(key, WorkspaceRemote{On: true})
	m.remote.loadErr = reason // left alone, but not for being newer
	want := "remote.json is left alone: " + reason + "; running locally"
	for _, tc := range []struct {
		name, kind, placement, warning string
	}{
		{"a build job in an opted-in workspace", "", "", want},
		{"--remote", "", sched.PlaceRemote, want},
		{"--local", "", sched.PlaceLocal, ""},
		{"an agent job", sched.KindAgent, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, env, w := m.placeJob(sched.Submit{Cwd: repo, Kind: tc.kind, Placement: tc.placement, RemoteEnv: []string{"A"}})

			assert.Empty(t, got)
			assert.Empty(t, env)
			assert.Equal(t, tc.warning, w)
		})
	}

	m.remote.newer = true
	_, _, w := m.placeJob(sched.Submit{Cwd: repo})
	assert.Equal(t, remoteNewerWarning, w, "a newer file keeps its own warning")

	m.remote.loadErr, m.remote.newer = "", false
	got, _, w := m.placeJob(sched.Submit{Cwd: repo})
	assert.Equal(t, sched.PlaceRemote, got, "a clean store still places remote")
	assert.Empty(t, w)
}

func TestSubmitJob_RecordsThePlacementAndTheEnvNamesAndSavesThem(t *testing.T) {
	m, repo, _ := placementModel(t)
	require.NoError(t, setRemote(t, m, "alpha", WorkspaceRemote{On: true, Env: []string{"A", "B"}}).Err)
	// The prerequisite keeps the dependent held, so no admission pass moves
	// it: what is asserted is what submitJob wrote.
	prereq := wqSubmit(t, m, "sleep", "30")
	sub := wqJob(t, "true")
	sub.Cwd, sub.After, sub.RemoteEnv = repo, prereq, []string{"B", "C"}

	id, warning, err := m.submitJob(sub)

	require.NoError(t, err)
	assert.Empty(t, warning)
	rec := wqRecord(t, m, id)
	require.Equal(t, sched.Held, rec.State, "fixture: held behind its prerequisite")
	assert.Equal(t, sched.PlaceRemote, rec.Placement)
	assert.Equal(t, []string{"A", "B", "C"}, rec.RemoteEnv)
	assert.Empty(t, wqRecord(t, m, prereq).Placement, "a job outside the workspace, with no flag, is local")
	saved, err := sched.LoadStore(m.queue.dir)
	require.NoError(t, err)
	require.Len(t, saved.Jobs, 2)
	assert.Equal(t, sched.PlaceRemote, saved.Jobs[1].Placement, "written to jobs.json")
	assert.Equal(t, []string{"A", "B", "C"}, saved.Jobs[1].RemoteEnv)

	local := wqJob(t, "true")
	local.Cwd, local.After, local.Placement = repo, prereq, sched.PlaceLocal
	id, _, err = m.submitJob(local)
	require.NoError(t, err)
	assert.Empty(t, wqRecord(t, m, id).Placement, "--local wins over the workspace")
}

func TestSubmitJob_ANewerRemoteFileWarnsBesideTheUnknownLaunchWarning(t *testing.T) {
	m, repo, _ := placementModel(t)
	m.remote.loadErr, m.remote.newer = "remote.json is from a newer loom: version 2", true // as the store sets both
	sub := wqJob(t, "true")
	sub.Cwd = repo

	id, warning, err := m.submitJob(sub)

	require.NoError(t, err)
	assert.Equal(t, "remote.json is from a newer loom; running locally", warning)
	assert.Empty(t, wqRecord(t, m, id).Placement)

	sub = wqJob(t, "true")
	sub.Cwd, sub.Launch = repo, "nope"
	id, warning, err = m.submitJob(sub)

	require.NoError(t, err)
	assert.Contains(t, warning, "isn't one the daemon serves", "the unknown launch's text first")
	assert.Contains(t, warning, "; remote.json is from a newer loom; running locally")
	assert.Empty(t, wqRecord(t, m, id).Placement)
}
