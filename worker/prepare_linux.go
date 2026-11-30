package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
)

// The names the daemon gives a snapshot's parts; the worker keeps them under
// the same ones.
const (
	bundleName = "head.bundle"
	patchName  = "changes.patch"
)

// validateOffer refuses an offer whose paths would leave the work directory
// or the checkout, or that names nothing to run.
func validateOffer(o wire.Offer) error {
	switch {
	case len(o.Argv) == 0:
		return errors.New("the offer has no command")
	case o.Repo == "" || o.Repo == "." || o.Repo == ".." || strings.ContainsAny(o.Repo, "/\x00"):
		return fmt.Errorf("the repo key %q is not one path element", o.Repo)
	case o.Folder != "" && !filepath.IsLocal(filepath.FromSlash(o.Folder)):
		return fmt.Errorf("the folder %q is not inside the checkout", o.Folder)
	}
	return nil
}

// startJob prepares o and starts it (stateDir is the worker's state directory,
// where allowTraverse stops changing modes): under prepareLimit it makes workDir,
// fetches the snapshot's parts through fetch into a fresh directory beside
// the spool (sourceDir) that the job user can enter but not write, applies
// them to the checkout <workDir>/<o.Repo> as the job user and runs direnv
// allow there. It then runs o's argv as u in the offer's folder,
// in its own process group, with the environment jobEnv builds. startJob
// blocks until the process has started; an error means the job is refused and
// its text is the reason. ctx bounds preparing only: a running job ends by
// Cancel, by jobCap, whose clock starts at this call, or by the spool's limit.
//
// fetch is given no context, so it must bound its own time: when the cap or
// ctx ends preparing, startJob stops waiting for it, and removes the download
// directory once it has returned.
func startJob(ctx context.Context, u jobUser, stateDir string, workDir string, spoolDir string, o wire.Offer, jobCap time.Duration, fetch func(part string, dst string) error) (*jobRun, error) {
	begin := time.Now()
	if err := validateOffer(o); err != nil {
		return nil, err
	}
	workDir, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the work directory: %w", err)
	}
	checkout := filepath.Join(workDir, o.Repo)
	dir := filepath.Join(checkout, filepath.FromSlash(o.Folder))

	pctx, cancel := context.WithTimeout(ctx, prepareLimit)
	defer cancel()
	if err := prepareCheckout(pctx, u, stateDir, workDir, sourceDir(spoolDir), checkout, dir, o, fetch); err != nil {
		return nil, preparingErr(ctx, pctx, err)
	}
	env := jobEnv(u, o, runtime.NumCPU())
	direnv, note := direnvFor(pctx, u, env, checkout, dir)
	if err := pctx.Err(); err != nil {
		return nil, preparingErr(ctx, pctx, err)
	}

	sp, err := newSpool(spoolDir, spoolLimit)
	if err != nil {
		return nil, err
	}
	if note != "" {
		_, _ = sp.Write([]byte(note + "\n"))
	}
	argv := o.Argv
	if direnv != "" {
		argv = append([]string{direnv, "exec", dir}, argv...)
	}
	run := launch(u, dir, argv, env, sp, o)
	run.armCap(jobCap, begin)
	return run, nil
}

// preparingErr is the refusal for a failed step of preparing: the cap's, the
// caller's cancellation, or the step's own error.
func preparingErr(parent, pctx context.Context, err error) error {
	if perr := pctx.Err(); perr != nil {
		if parent.Err() != nil {
			return fmt.Errorf("preparing was cancelled: %w", parent.Err())
		}
		return fmt.Errorf("preparing took longer than %s: %w", prepareLimit, perr)
	}
	return err
}

// prepareCheckout makes the work directory, brings the checkout to o's
// snapshot and checks that the offer's folder is in it.
func prepareCheckout(ctx context.Context, u jobUser, stateDir, workDir, srcDir, checkout, dir string, o wire.Offer, fetch func(part string, dst string) error) error {
	if err := u.ensureWorkDir(workDir); err != nil {
		return fmt.Errorf("make the work directory: %w", err)
	}
	if err := fetchAndApply(ctx, u, stateDir, workDir, srcDir, checkout, o, fetch); err != nil {
		return err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("the folder %q is not in the checkout", o.Folder)
	}
	return nil
}

// sourceDir is where a job's snapshot parts are downloaded: a directory beside
// its spool, under the worker's state directory and never under the work
// directory, which the job user writes and the worker (root) must not trust.
func sourceDir(spoolDir string) string { return spoolDir + ".src" }

// fetchAndApply downloads the snapshot's parts into srcDir, applies them to
// the checkout as the job user, and removes what it downloaded. srcDir is made
// fresh with Mkdir, so a path that already exists (a link the job user planted
// there included) is refused rather than written through; the worker makes
// every part itself, and the job user can enter the directory and read a part
// by name but not list or write it. It removes only the files and the
// directory it made, by name, and never a tree.
func fetchAndApply(ctx context.Context, u jobUser, stateDir, workDir, srcDir, checkout string, o wire.Offer, fetch func(part string, dst string) error) error {
	if err := os.MkdirAll(filepath.Dir(srcDir), 0o700); err != nil {
		return fmt.Errorf("make the download directory: %w", err)
	}
	if err := os.Mkdir(srcDir, 0o700); err != nil {
		return fmt.Errorf("make the download directory: %w", err)
	}
	type part struct{ name, dst string }
	snap := remote.Snapshot{Commit: o.Commit, Patch: filepath.Join(srcDir, patchName)}
	var parts []part
	if o.Bundle {
		snap.Bundle = filepath.Join(srcDir, bundleName)
		parts = append(parts, part{"bundle", snap.Bundle})
	}
	parts = append(parts, part{"patch", snap.Patch})
	// A fetch that preparing stopped waiting for may still be writing its part:
	// the removal waits for it, on a goroutine, so startJob still returns at
	// the cap and the part is not left behind, or recreated into a directory
	// that is gone.
	var abandoned <-chan struct{}
	defer func() {
		remove := func() {
			for _, p := range parts {
				_ = os.Remove(p.dst)
			}
			_ = os.Remove(srcDir)
		}
		if abandoned == nil {
			remove()
			return
		}
		go func() {
			<-abandoned
			remove()
		}()
	}()
	if !u.isCurrent() {
		// The job user's git reads the parts by path: it needs to pass
		// through every directory above them, and no more.
		if err := allowTraverse(u, srcDir, stateDir); err != nil {
			return fmt.Errorf("let the job user reach the downloads: %w", err)
		}
	}
	for _, p := range parts {
		returned, err := fetchWithin(ctx, fetch, p.name, p.dst)
		if err != nil {
			abandoned = returned
			return fmt.Errorf("fetch the %s: %w", p.name, err)
		}
		if err := shareFile(p.dst); err != nil {
			return fmt.Errorf("share the %s with the job user: %w", p.name, err)
		}
	}
	return remote.ApplySnapshot(ctx, checkout, snap, asJobUser(u, workDir))
}

// shareFile makes a part the worker downloaded readable by everyone, through
// the open file: it opens path without following a link, checks that it is a
// regular file of this process's own user, and changes the mode on the
// descriptor. The job user can then read the part, and cannot replace or edit
// it: the file is not theirs and the directory is not theirs to write.
func shareFile(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not a regular file the worker wrote", path)
	}
	return unix.Fchmod(fd, 0o644)
}

// allowTraverse lets the job user u reach a part by path: it walks up from dir
// to the root, and each directory must be one u can pass through (the execute
// bit for its owner when u owns it, else for its group when u's group does,
// else for others). The bit lets a user pass through a directory, not list or
// write it. A directory at or below stop that lacks the bit for others and is
// this process's own gets it; nothing above stop is ever changed, and a
// directory u cannot pass through, there or below stop, refuses the job with
// its name. When u is this process's own user (--no-bootstrap) no mode is
// changed and nothing is refused. dir and stop are resolved first, and each
// directory is opened without following a link and changed through the open
// descriptor.
func allowTraverse(u jobUser, dir, stop string) error {
	if int(u.UID) == os.Geteuid() {
		return nil
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	stop, err = filepath.EvalSymlinks(stop)
	if err != nil {
		return err
	}
	for {
		if err := openToTraverse(u, dir, within(dir, stop)); err != nil {
			return err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// within reports whether dir is stop or below it.
func within(dir, stop string) bool {
	rel, err := filepath.Rel(stop, dir)
	return err == nil && filepath.IsLocal(rel)
}

// openToTraverse checks that u can pass through the directory dir, and when it
// cannot and mayChange is set and the directory is this process's own, adds the
// execute bit for others.
func openToTraverse(u jobUser, dir string, mayChange bool) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if mayChange && st.Mode&0o001 == 0 && int(st.Uid) == os.Geteuid() {
		return unix.Fchmod(fd, st.Mode&0o7777|0o001)
	}
	bit := uint32(0o001)
	switch {
	case st.Uid == u.UID:
		bit = 0o100
	case st.Gid == u.GID:
		bit = 0o010
	}
	if st.Mode&bit != 0 {
		return nil
	}
	if mayChange {
		return fmt.Errorf("%s is not the worker's and others cannot enter it", dir)
	}
	return fmt.Errorf("%s is above the worker's state directory and the job user cannot enter it", dir)
}

// fetchWithin runs fetch and stops waiting for it when ctx ends. The fetch
// itself is not interrupted: when ctx ends first, the channel it returns is
// closed once the fetch has returned, and is nil when the fetch has.
func fetchWithin(ctx context.Context, fetch func(part string, dst string) error, part, dst string) (<-chan struct{}, error) {
	res := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		res <- fetch(part, dst)
	}()
	select {
	case err := <-res:
		return nil, err
	case <-ctx.Done():
		return returned, ctx.Err()
	}
}

// asJobUser is the prep that runs a git command as u: the command's
// environment becomes u's base, with the locale pins GitCommand put on it and
// what the caller appended after them (GIT_OPTIONAL_LOCKS, GIT_INDEX_FILE)
// kept, and its credential u's. The worker's own HOME and XDG_* variables
// would send git to config the job user cannot read, and a root git in a
// checkout the job user can write would run that user's .git/config as root.
// A command with no working directory gets workDir, since the worker's own
// may be unreadable to u. For another user git is the one the job's own PATH
// finds, not the one GitCommand found on the worker's: a git that lives only
// in the job user's Nix profile, or somewhere the job user cannot enter,
// would fail every prepare.
func asJobUser(u jobUser, workDir string) func(*exec.Cmd) {
	return func(c *exec.Cmd) {
		// GitCommand's environment ends with LC_MESSAGES=C; whatever follows
		// it was appended by the caller.
		split := len(c.Env)
		for i := len(c.Env) - 1; i >= 0; i-- {
			if c.Env[i] == "LC_MESSAGES=C" {
				split = i + 1
				break
			}
		}
		var pins []string
		for _, e := range c.Env[:split] {
			if strings.HasPrefix(e, "LC_") {
				pins = append(pins, e)
			}
		}
		c.Env = append(append(baseEnv(u), pins...), c.Env[split:]...)
		if cred := u.credential(); cred != nil {
			c.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
			if path, err := sched.ResolveCommand("git", baseEnv(u), workDir); err == nil {
				c.Path, c.Err = path, nil
			}
		}
		if c.Dir == "" {
			c.Dir = workDir
		}
	}
}

// direnvFor decides whether the job runs under direnv exec. It does when
// direnv is on the job's PATH and the folder, or a parent up to the checkout,
// holds an .envrc, and direnv allow, run as the job user, succeeds. It
// returns direnv's path then. A machine with no direnv, or a folder with no
// .envrc, gets "" and no note: the job may never use either. A failing
// direnv allow gets "" and the note for the job's output, since direnv exec on
// a blocked .envrc would only fail the job.
func direnvFor(ctx context.Context, u jobUser, env []string, checkout, dir string) (path, note string) {
	if !hasEnvrc(checkout, dir) {
		return "", ""
	}
	path, err := sched.ResolveCommand("direnv", env, dir)
	if err != nil {
		return "", ""
	}
	cmd := exec.CommandContext(ctx, path, "allow")
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: u.credential()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.Join(strings.Fields(string(out)), " ")
		if msg == "" {
			msg = err.Error()
		}
		return "", "loom worker: direnv allow: " + msg
	}
	return path, ""
}

// hasEnvrc reports whether dir, or a parent of it up to the checkout, holds
// an .envrc.
func hasEnvrc(checkout, dir string) bool {
	for d := dir; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(filepath.Join(d, ".envrc")); err == nil && fi.Mode().IsRegular() {
			return true
		}
		if d == checkout || d == filepath.Dir(d) {
			return false
		}
	}
}
