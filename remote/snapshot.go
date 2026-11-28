package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
)

// The snapshot's bounds: a bundle over MaxBundleBytes or changes over
// MaxPatchBytes are not shipped, and the job runs locally instead.
const (
	MaxBundleBytes = 2 << 30
	MaxPatchBytes  = 256 << 20
)

// maxBundleBytes and maxPatchBytes are the bounds TakeSnapshot applies; the
// tests lower them, since a real bundle of 2 GiB is not worth making.
var (
	maxBundleBytes int64 = MaxBundleBytes
	maxPatchBytes  int64 = MaxPatchBytes
)

const (
	// bundleName and patchName are the files TakeSnapshot writes in its
	// output directory; the daemon serves them to the worker by these names.
	bundleName = "head.bundle"
	patchName  = "changes.patch"
	// indexName is the temporary index the patch is built in.
	indexName = "index.tmp"
	// lastRef is the ref a worker keeps at the last commit it ran, so git gc
	// keeps the commit and the worker can report it as the one it holds.
	lastRef = "refs/loom/last"
)

// noLocks keeps git from taking optional locks, the checkout's index.lock
// among them, while it only reads.
var noLocks = []string{"GIT_OPTIONAL_LOCKS=0"}

// Snapshot is a checkout's state ready to ship to a worker. Commit is the
// checkout's HEAD. Bundle is the path of a git bundle holding Commit, or ""
// when the worker already has it. Patch is the path of a binary patch of the
// uncommitted and untracked changes, an empty file when nothing changed.
type Snapshot struct {
	Commit string
	Bundle string
	Patch  string
}

// SecretFileError is TakeSnapshot's refusal of a checkout with an untracked
// file whose name looks like a secret (SecretFile).
type SecretFileError struct {
	Path string
}

func (e *SecretFileError) Error() string {
	return "an untracked file looks like a secret: " + e.Path
}

// ErrTooBig is wrapped, with which part and how large, by the error
// TakeSnapshot returns for a snapshot over its bounds.
var ErrTooBig = errors.New("the snapshot is too big to ship")

// runGitTo runs git in dir (no -C for "") through internalexec.GitCommand,
// with env appended to its environment and prep, when non-nil, applied last
// (the worker's way to run git as the job user). Stdout goes to stdout. A
// cancelled or timed-out ctx gives an error that wraps ctx.Err(); any other
// failure wraps the *exec.ExitError (gitExit reads it) and names git's
// stderr.
func runGitTo(ctx context.Context, dir string, prep func(*exec.Cmd), env []string, stdout io.Writer, args ...string) error {
	cmd := internalexec.GitCommand(ctx, dir, args...)
	cmd.Env = append(cmd.Env, env...)
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	if prep != nil {
		prep(cmd)
	}
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("git %s: %w", gitVerb(args), ctxErr)
		}
		return fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// runGit is runGitTo with stdout collected and returned.
func runGit(ctx context.Context, dir string, prep func(*exec.Cmd), env []string, args ...string) (string, error) {
	var out bytes.Buffer
	err := runGitTo(ctx, dir, prep, env, &out, args...)
	return out.String(), err
}

// gitVerb is the subcommand of args, past any leading -c name=value pairs.
func gitVerb(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// gitExit is the exit code of the git process err wraps, or -1 when err is
// not one.
func gitExit(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// HeldCommit is the commit refs/loom/last names in checkout: the one a worker
// holds for the repo. It is "" when the checkout, its .git or the ref is
// absent. prep, when non-nil, is applied to the git command before it runs.
func HeldCommit(ctx context.Context, checkout string, prep func(*exec.Cmd)) (string, error) {
	if _, err := os.Stat(filepath.Join(checkout, ".git")); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("look for %s's .git: %w", checkout, err)
	}
	out, err := runGit(ctx, checkout, prep, noLocks, "rev-parse", "--verify", "--quiet", lastRef+"^{commit}")
	if err != nil {
		if gitExit(err) == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(out), nil
}
