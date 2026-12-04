package memsync

import (
	"context"
	"fmt"
	"sort"
	"strings"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
)

// gitRemotes is the default Options.Remotes: the fetch URLs `git remote -v`
// lists. Its error never quotes git's output, which may hold a credential.
func gitRemotes(ctx context.Context, repoPath string) ([]string, error) {
	out, err := internalexec.GitCommand(ctx, repoPath, "remote", "-v").Output()
	if err != nil {
		return nil, fmt.Errorf("git remote -v: %w", err)
	}
	var urls []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[2] == "(fetch)" {
			urls = append(urls, fields[1])
		}
	}
	return urls, nil
}

// mapRepo finds the Weaver repository of a launch's repository: its
// remotes, normalised, against the repository list (cached up to 60 s),
// with a tiebreak on the workspace name among several of one URL. When
// the remotes or the list can't be had it falls back to the persisted
// mapping. With persist, a match is written to paths.json and the
// record's remote, and a definite miss forgets the path's old mapping.
func (w *worker) mapRepo(req LaunchRequest, persist bool) string {
	if w.client == nil {
		return ""
	}
	root := physicalRoot(req.RepoPath)
	persisted := func() string {
		if id := w.index[root]; w.repos[id] != nil {
			return id
		}
		return ""
	}
	if w.paused {
		return persisted()
	}
	ctx, cancel := w.call()
	remotes, err := w.s.o.Remotes(ctx, req.RepoPath)
	cancel()
	if err != nil {
		logger().Warn("memory_sync.remotes_failed", "repo_path", req.RepoPath, "err", err)
		return persisted()
	}
	list, err := w.repositories()
	if err != nil {
		w.failed(nil, err)
		return persisted()
	}
	workspace := ""
	if w.s.o.WorkspaceName != nil {
		workspace = w.s.o.WorkspaceName(req.ConfigDir)
	}
	id, url, why := match(remotes, list, workspace)
	if id == "" {
		logger().Info("memory_sync.unmapped", "repo_path", req.RepoPath, "why", why)
		if persist && w.index[root] != "" {
			delete(w.index, root)
			w.saveIndex()
		}
		return ""
	}
	if !persist {
		return id
	}
	r, ok := w.repoFor(id, url)
	if !ok {
		return ""
	}
	if r.st.Remote != url {
		r.st.Remote = url
		w.save(r)
	}
	if w.index[root] != id {
		w.index[root] = id
		w.saveIndex()
	}
	return id
}

// repositories is Weaver's repository list, fetched again when older
// than 60 s.
func (w *worker) repositories() ([]Repository, error) {
	if !w.listAt.IsZero() && w.now().Sub(w.listAt) <= listTTL {
		return w.list, nil
	}
	ctx, cancel := w.call()
	defer cancel()
	list, err := w.client.Repositories(ctx)
	if err != nil {
		return nil, err
	}
	w.list, w.listAt = list, w.now()
	return list, nil
}

// match picks the one repository the remotes name. Every repository whose
// URL equals a normalised remote (case-insensitively) is a candidate.
// Candidates with different URLs (two remotes on two repositories) map to
// nothing; several with one URL (one per namespace) keep the one whose
// loom_workspace is the session's workspace, and map to nothing unless
// exactly one does. Never a guess: why says what failed.
func match(remotes []string, list []Repository, workspace string) (id, url, why string) {
	var norms []string
	for _, r := range remotes {
		if n, err := NormalizeRemote(r); err == nil {
			norms = append(norms, n)
		}
	}
	if len(norms) == 0 {
		return "", "", "the repository has no remote Weaver can match"
	}
	var cands []Repository
	urls := map[string]bool{}
	for _, repo := range list {
		for _, n := range norms {
			if strings.EqualFold(repo.URL, n) {
				cands = append(cands, repo)
				urls[strings.ToLower(repo.URL)] = true
				break
			}
		}
	}
	switch {
	case len(cands) == 0:
		return "", "", "no Weaver repository the Loom Agent can see has remote " + strings.Join(norms, ", ")
	case len(urls) > 1:
		return "", "", "remotes match different Weaver repositories: " + candidateIDs(cands)
	}
	if len(cands) > 1 {
		var kept []Repository
		for _, c := range cands {
			if workspace != "" && c.LoomWorkspace == workspace {
				kept = append(kept, c)
			}
		}
		if len(kept) != 1 {
			return "", "", "several Weaver repositories have this remote and the workspace picks none of them: " + candidateIDs(cands)
		}
		cands = kept
	}
	if !validRepoID(cands[0].ID) {
		return "", "", "the Weaver repository's ID is not a safe path element"
	}
	return cands[0].ID, cands[0].URL, ""
}

func candidateIDs(cands []Repository) string {
	ids := make([]string, len(cands))
	for i, c := range cands {
		ids[i] = c.ID
	}
	sort.Strings(ids)
	return strings.Join(ids, ", ")
}
