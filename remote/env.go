// Package remote holds the code the daemon and a worker share for remote job
// workers: the allowlist of environment a job's offer carries, the check for
// secret files, and the repo key, which are pure, and the wire frames in
// remote/wire.
package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultSecretPatterns are the base-name patterns (path.Match) of the
// files a snapshot never ships: SecretFile always applies them, and a
// workspace's own patterns add to them.
var DefaultSecretPatterns = []string{".env*", "*.pem", "*.key", "id_*", "credentials*"}

// MaxPatterns is how many secret patterns, and maxPatternBytes how long one,
// a workspace may name.
const (
	MaxPatterns     = 64
	maxPatternBytes = 256
)

// The environment names a worker's job receives without being asked for:
// those that start with one of envPrefixes, less the ones that end with one
// of envSuffixes, start with one of envExceptedPrefixes or are one of
// envExcepted. Those name a place, a program or a credential of the
// submitter's, which the worker's own would be wrong to inherit and a
// worker nobody watches must not be given.
var (
	envPrefixes         = []string{"CARGO_", "RUST", "NEXTEST_"}
	envSuffixes         = []string{"_HOME", "_DIR", "_PATH", "_WRAPPER", "_LINKER", "_RUNNER", "_TOKEN", "_ROOT"}
	envExceptedPrefixes = []string{"CARGO_REGISTRY_", "CARGO_REGISTRIES_", "CARGO_HTTP_"}
	envExcepted         = []string{"RUSTC", "RUSTDOC", "CARGO", "CARGO_BUILD_RUSTC", "CARGO_BUILD_RUSTDOC", "RUSTUP_TOOLCHAIN"}
)

// Env is the part of env, the submitter's NAME=value entries, that a worker's
// job receives: in order, the entries whose name starts with CARGO_, RUST or
// NEXTEST_ (except a name ending _HOME, _DIR, _PATH, _WRAPPER, _LINKER,
// _RUNNER, _TOKEN or _ROOT, a name starting CARGO_REGISTRY_, CARGO_REGISTRIES_
// or CARGO_HTTP_, and RUSTC, RUSTDOC, CARGO, CARGO_BUILD_RUSTC,
// CARGO_BUILD_RUSTDOC and RUSTUP_TOOLCHAIN, which name the submitter's own
// paths, tools and credentials), is TERM, or is one of names, exactly (which
// passes an excepted name too). It is an allowlist: every other entry,
// ANTHROPIC_*, GH_TOKEN and SSH_AUTH_SOCK among them, is left out by
// construction. An entry with no "=" or an empty name is dropped.
func Env(env []string, names []string) []string {
	var out []string
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			continue
		}
		if slices.Contains(names, name) || defaultEnvName(name) {
			out = append(out, entry)
		}
	}
	return out
}

// defaultEnvName reports whether name is passed with no request: TERM, or a
// name with an allowed prefix that is not one of the exceptions (an excepted
// name, prefix or ending).
func defaultEnvName(name string) bool {
	if name == "TERM" {
		return true
	}
	prefixed := false
	for _, p := range envPrefixes {
		prefixed = prefixed || strings.HasPrefix(name, p)
	}
	if !prefixed || slices.Contains(envExcepted, name) {
		return false
	}
	for _, p := range envExceptedPrefixes {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	for _, s := range envSuffixes {
		if strings.HasSuffix(name, s) {
			return false
		}
	}
	return true
}

// ValidPattern reports whether p can be a secret pattern: at most 256 bytes,
// no "/" (SecretFile matches a base name, which never holds one, so such a
// pattern would match nothing and ship what it names), and well formed for
// path.Match, which reads a backslash as an escape on every OS.
func ValidPattern(p string) error {
	if len(p) > maxPatternBytes {
		return fmt.Errorf("a secret pattern is %d bytes: at most %d", len(p), maxPatternBytes)
	}
	if strings.Contains(p, "/") {
		return fmt.Errorf("secret pattern %q holds a \"/\": a pattern matches a file's base name", p)
	}
	if _, err := path.Match(p, ""); err != nil {
		return fmt.Errorf("secret pattern %q: %w", p, err)
	}
	return nil
}

// SecretFile returns the first of paths whose base name matches
// DefaultSecretPatterns or one of patterns, and whether there is one. paths
// are slash paths, as git prints them. The defaults always apply: patterns
// add to them and never replace them. A pattern that cannot be evaluated
// (ValidPattern refuses it, so one that got here was not checked) counts as
// matching: no snapshot is shipped on a guess.
func SecretFile(paths []string, patterns []string) (string, bool) {
	all := slices.Concat(DefaultSecretPatterns, patterns)
	for _, p := range paths {
		base := path.Base(p)
		for _, pattern := range all {
			if ok, err := path.Match(pattern, base); ok || err != nil {
				return p, true
			}
		}
	}
	return "", false
}

// RepoKey names a repo's checkout on a worker: the root's base name, a dash,
// and the first 8 hex digits of the SHA-256 of root. root is a canonical
// path, and its callers pass the main worktree's top, so every worktree of
// a repo shares one key.
func RepoKey(root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Base(root) + "-" + hex.EncodeToString(sum[:4])
}
