package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/sched"
)

// validateWorkspaceRemote refuses a setting the store should not hold: more
// than sched.MaxRemoteEnv env names or remote.MaxPatterns patterns, a name
// sched.ValidEnvName refuses, or a pattern remote.ValidPattern refuses. The
// counts are checked first, so a list a client sent by mistake is not walked.
func validateWorkspaceRemote(set WorkspaceRemote) error {
	if len(set.Env) > sched.MaxRemoteEnv {
		return fmt.Errorf("at most %d --env names", sched.MaxRemoteEnv)
	}
	for _, name := range set.Env {
		if err := sched.ValidEnvName(name); err != nil {
			return err
		}
	}
	if len(set.SecretPatterns) > remote.MaxPatterns {
		return fmt.Errorf("at most %d --secret patterns", remote.MaxPatterns)
	}
	for _, p := range set.SecretPatterns {
		if err := remote.ValidPattern(p); err != nil {
			return err
		}
	}
	return nil
}

// copyWorkspaceRemote is w with lists of its own, so a caller's edit never
// reaches the store and the store's never reaches a caller.
func copyWorkspaceRemote(w WorkspaceRemote) WorkspaceRemote {
	return WorkspaceRemote{On: w.On, Env: slices.Clone(w.Env), SecretPatterns: slices.Clone(w.SecretPatterns)}
}

// remoteKeyOf is the key the registered workspace called name is kept under
// in remote.json: the canonical path of its registered path. A name the
// registry does not hold is an error, and so is a registry entry with no
// absolute path.
func (m *Model) remoteKeyOf(name string) (string, error) {
	if m.registry == nil {
		return "", errors.New("the model has no workspace registry")
	}
	ws := m.registry.Get(name)
	if ws == nil {
		return "", fmt.Errorf("workspace %q is not registered", name)
	}
	key := config.CanonicalPath(ws.Path)
	if key == "" {
		return "", fmt.Errorf("workspace %q has no absolute path", name)
	}
	return key, nil
}

// setWorkspaceRemote keeps set as the setting of workspace name, whole, and
// returns it as stored. It refuses while remote.json is left alone (before
// anything else, so the text is the store's own), for an unknown name and for
// a setting validateWorkspaceRemote refuses. The state is changed first, only
// through setWorkspace, and put back when the write fails.
func (m *Model) setWorkspaceRemote(name string, set WorkspaceRemote) (WorkspaceRemote, error) {
	r := &m.remote
	if r.loadErr != "" {
		return WorkspaceRemote{}, r.leftAlone()
	}
	key, err := m.remoteKeyOf(name)
	if err != nil {
		return WorkspaceRemote{}, err
	}
	if err := validateWorkspaceRemote(set); err != nil {
		return WorkspaceRemote{}, err
	}
	prev, had := r.workspaces[key]
	r.setWorkspace(key, copyWorkspaceRemote(set))
	if err := m.saveRemote(); err != nil {
		if had {
			r.setWorkspace(key, prev)
		} else {
			delete(r.workspaces, key)
		}
		return WorkspaceRemote{}, fmt.Errorf("set remote jobs: %w", err)
	}
	log.For("remote").Info("remote.workspace_set", "workspace", key, "on", set.On, "env", len(set.Env), "patterns", len(set.SecretPatterns))
	return copyWorkspaceRemote(r.workspaces[key]), nil
}

// getWorkspaceRemote is the setting kept for workspace name: the zero one when
// none is. It refuses while remote.json is left alone, since an empty answer
// would read as off.
func (m *Model) getWorkspaceRemote(name string) (WorkspaceRemote, error) {
	r := &m.remote
	if r.loadErr != "" {
		return WorkspaceRemote{}, r.leftAlone()
	}
	key, err := m.remoteKeyOf(name)
	if err != nil {
		return WorkspaceRemote{}, err
	}
	return copyWorkspaceRemote(r.workspaces[key]), nil
}

// SetWorkspaceRemote sets a workspace's remote-jobs setting
// (Core.SetWorkspaceRemote) and answers with it as stored, or with the
// refusal. Loop goroutine only.
func (m *Model) SetWorkspaceRemote(name string, set WorkspaceRemote, req ReqID) {
	got, err := m.setWorkspaceRemote(name, set)
	if err != nil {
		m.refuse(req, 0, err)
		return
	}
	m.reply(req, Reply{WorkspaceRemote: got})
}

// GetWorkspaceRemote answers with a workspace's remote-jobs setting
// (Core.GetWorkspaceRemote), or with the refusal. Loop goroutine only.
func (m *Model) GetWorkspaceRemote(name string, req ReqID) {
	got, err := m.getWorkspaceRemote(name)
	if err != nil {
		m.refuse(req, 0, err)
		return
	}
	m.reply(req, Reply{WorkspaceRemote: got})
}

// mainWorktreePath is where cwd's folder sits in the main worktree of its
// repository: the main worktree's top (the parent of sched.FindRepo's common
// dir) joined with cwd's folder relative to its own worktree's top. "" when
// cwd is in no repository or its common dir is not a `.git` (a bare repository
// has no main worktree). A job in a lane's crates/x so maps to the main
// worktree's crates/x, which a workspace registered on that folder holds.
func mainWorktreePath(cwd string) string {
	common, folder, _, err := sched.FindRepo(cwd)
	if err != nil || filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Join(filepath.Dir(common), folder)
}

// workspaceRemoteFor is the setting of the workspace the registry finds
// holding cwd (FindByPath, which compares canonical paths and takes the deepest
// match), as a copy. When none holds cwd, it is the deepest workspace holding
// cwd's folder in the main worktree of its repository (mainWorktreePath), so a
// linked worktree elsewhere (a flow lane) belongs to the workspace its folder
// would have belonged to in the main worktree. False when there is no registry,
// no such workspace, or no setting kept for it. Placement at submit and Story
// 7's snapshot read it.
func (m *Model) workspaceRemoteFor(cwd string) (WorkspaceRemote, bool) {
	if m.registry == nil {
		return WorkspaceRemote{}, false
	}
	ws := m.registry.FindByPath(cwd)
	if ws == nil {
		// FindByPath("") would take the process's own directory: only a path
		// that was found is looked up.
		if path := mainWorktreePath(cwd); path != "" {
			ws = m.registry.FindByPath(path)
		}
	}
	if ws == nil {
		return WorkspaceRemote{}, false
	}
	w, ok := m.remote.workspaces[config.CanonicalPath(ws.Path)]
	if !ok {
		return WorkspaceRemote{}, false
	}
	return copyWorkspaceRemote(w), true
}

// remoteNewerWarning is submitRouted's warning when remote.json is from a newer
// loom: its settings can't be read, so a build job that isn't forced local
// runs locally, whatever its workspace has.
const remoteNewerWarning = "remote.json is from a newer loom; running locally"

// placeJob is the placement a submission gets, the environment names its
// offer will pass on, and the warning to tell its submitter. Only a build job
// is eligible: an agent or run job, and a job asking for PlaceLocal, are
// "". While remote.json is left alone no setting is known, so every other
// build job is "" with a warning: remoteNewerWarning for a newer loom's file,
// else "remote.json is left alone: <why>; running locally". Otherwise a job is PlaceRemote
// when it asks for it or its workspace (the one holding its folder, or its
// repository's main worktree: workspaceRemoteFor) has remote
// jobs on. The names are the workspace's, then the submission's, once each.
func (m *Model) placeJob(s sched.Submit) (placement string, env []string, warning string) {
	if s.Kind != "" || s.Placement == sched.PlaceLocal {
		return "", nil, ""
	}
	if m.remote.loadErr != "" {
		if m.remote.newer {
			return "", nil, remoteNewerWarning
		}
		return "", nil, fmt.Sprintf("remote.json is left alone: %s; running locally", m.remote.loadErr)
	}
	ws, known := m.workspaceRemoteFor(s.Cwd)
	if s.Placement != sched.PlaceRemote && !(known && ws.On) {
		return "", nil, ""
	}
	return sched.PlaceRemote, unionNames(ws.Env, s.RemoteEnv), ""
}

// unionNames is the names of each list in order, each once. nil for none.
func unionNames(lists ...[]string) []string {
	var out []string
	for _, list := range lists {
		for _, name := range list {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}
