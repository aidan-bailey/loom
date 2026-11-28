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

// mainWorktreeTop is the top of the main worktree of the repository cwd is in
// (the parent of sched.FindRepo's common dir), "" when cwd is in no repository
// or its common dir is not a `.git` (a bare repository has no main worktree).
func mainWorktreeTop(cwd string) string {
	common, _, _, err := sched.FindRepo(cwd)
	if err != nil || filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Dir(common)
}

// workspaceRemoteFor is the setting of the workspace the registry finds
// holding cwd (FindByPath, which compares canonical paths and takes the deepest
// match), as a copy. When none holds cwd, it is the workspace holding the main
// worktree's top of cwd's repository, so a linked worktree elsewhere (a flow
// lane) belongs to its repository's workspace. False when there is no registry,
// no such workspace, or no setting kept for it. Placement at submit and Story
// 7's snapshot read it.
func (m *Model) workspaceRemoteFor(cwd string) (WorkspaceRemote, bool) {
	if m.registry == nil {
		return WorkspaceRemote{}, false
	}
	ws := m.registry.FindByPath(cwd)
	if ws == nil {
		// FindByPath("") would take the process's own directory: only a top
		// that was found is looked up.
		if top := mainWorktreeTop(cwd); top != "" {
			ws = m.registry.FindByPath(top)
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
