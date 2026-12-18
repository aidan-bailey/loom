package git

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landQueueGitFile is the one file whose push may carry a lease: the leased
// delete of a landed branch, which names the commit it expects.
const landQueueGitFile = "session/git/land_queue.go"

// pushBaseCaller is the one production file that may call git.PushBase.
const pushBaseCaller = "core/landq_actions.go"

// walkProductionGo parses every non-test Go file of the repository outside
// vendor/ and the dot-dirs (.git, and .loom, whose worktrees are other
// checkouts of this repo) and hands each to visit with its slash path from
// the root. Tests are exempt: the hazard is the shipped binary, and test
// code builds fixtures.
func walkProductionGo(t *testing.T, visit func(rel string, fset *token.FileSet, file *ast.File)) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(root, "go.mod"))
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != root && (d.Name() == "vendor" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(rel), fset, file)
		return nil
	})
	require.NoError(t, err)
}

// pushFlag is a flag literal found in a call that also names "push".
type pushFlag struct {
	pos  token.Pos
	flag string
}

// forbiddenPushFlags returns, for every call in file with the string literal
// "push" among its arguments (or among the elements of a slice literal
// argument), each argument that starts with a literal --force, -f,
// --no-verify, --force-with-lease (bare, or with =<ref>:<sha>),
// --force-if-includes, --mirror or "+" (a forced refspec). An argument built
// as "--force-with-lease="+x or "+"+x counts by its leading literal.
func forbiddenPushFlags(file *ast.File) []pushFlag {
	var found []pushFlag
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var lits []ast.Expr
		for _, a := range call.Args {
			if cl, ok := a.(*ast.CompositeLit); ok {
				lits = append(lits, cl.Elts...)
			} else {
				lits = append(lits, a)
			}
		}
		pushes := false
		for _, a := range lits {
			if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING && lit.Value == `"push"` {
				pushes = true
			}
		}
		if !pushes {
			return true
		}
		for _, a := range lits {
			s, ok := leadingLiteral(a)
			if !ok {
				continue
			}
			if s == "--force" || s == "-f" || s == "--no-verify" || s == "--force-with-lease" || strings.HasPrefix(s, "--force-with-lease=") ||
				s == "--force-if-includes" || s == "--mirror" || strings.HasPrefix(s, "+") {
				found = append(found, pushFlag{pos: a.Pos(), flag: s})
			}
		}
		return true
	})
	return found
}

// leadingLiteral is the string literal an expression starts with: the
// literal itself, or the leftmost operand of a chain of "+".
func leadingLiteral(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		return s, err == nil
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return leadingLiteral(x.X)
		}
	case *ast.ParenExpr:
		return leadingLiteral(x.X)
	}
	return "", false
}

// TestNoPushIsForcedOrUnverified fails on any call in production source with
// the literal "push" among its arguments that also carries a literal
// --force, -f, --no-verify, a bare --force-with-lease, --force-if-includes,
// --mirror or a "+" refspec: a forced push
// overwrites what another session or the owner put on origin, and
// --no-verify skips the pre-push hook the owner relies on. A
// --force-with-lease=<ref>:<sha> is allowed in session/git/land_queue.go
// alone, where DeleteRemoteBranch names the commit it expects.
//
// It reads names, not types, and only a call's own literal arguments: a flag
// appended to an args slice elsewhere, or routed through a variable or a
// constant, is not seen.
func TestNoPushIsForcedOrUnverified(t *testing.T) {
	var offenders []string
	leased := false
	walkProductionGo(t, func(rel string, fset *token.FileSet, file *ast.File) {
		for _, f := range forbiddenPushFlags(file) {
			if rel == landQueueGitFile && strings.HasPrefix(f.flag, "--force-with-lease=") {
				leased = true
				continue
			}
			offenders = append(offenders, fset.Position(f.pos).String()+" "+f.flag)
		}
	})
	assert.Empty(t, offenders, "no push is forced or skips hooks; the one lease is DeleteRemoteBranch's, in "+landQueueGitFile)
	assert.True(t, leased, "the allowance for %s matches nothing: remove it or restore the lease", landQueueGitFile)
}

func TestForbiddenPushFlags_Detection(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"a forced push", `c("push", "--force", "origin")`, []string{"--force"}},
		{"a short force", `c("push", "-f")`, []string{"-f"}},
		{"no-verify", `c(ctx, dir, "push", "--porcelain", "--no-verify")`, []string{"--no-verify"}},
		{"a bare lease", `c("push", "--force-with-lease", "origin")`, []string{"--force-with-lease"}},
		{"a named lease", `c("push", "--force-with-lease=refs/heads/x:"+sha, "origin")`, []string{"--force-with-lease="}},
		{"flags in a slice literal", `c(append([]string{"push", "--force"}, more...))`, []string{"--force"}},
		{"a forced refspec", `c("push", "origin", "+refs/heads/x:refs/heads/x")`, []string{"+"}},
		{"a forced refspec built by +", `c("push", "origin", "+"+sha+":refs/heads/x")`, []string{"+"}},
		{"force-if-includes", `c("push", "--force-if-includes", "origin")`, []string{"--force-if-includes"}},
		{"a mirror", `c("push", "--mirror", "origin")`, []string{"--mirror"}},
		{"a plain push", `c("push", "--porcelain", "origin", sha+":refs/heads/x")`, nil},
		{"a delete", `c("push", "--porcelain", "origin", ":refs/heads/x")`, nil},
		{"force on a command that is no push", `c("worktree", "remove", "-f", "--force")`, nil},
		{"push only as a flag's tail", `c("fetch", "--no-verify", "x"+"push")`, nil},
		{"push held in a variable", `c(verb, "--force")`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() { "+tc.src+" }", 0)
			require.NoError(t, err)
			var got []string
			for _, f := range forbiddenPushFlags(file) {
				flag := f.flag
				if strings.HasPrefix(flag, "--force-with-lease=") {
					flag = "--force-with-lease="
				}
				if strings.HasPrefix(flag, "+") {
					flag = "+"
				}
				got = append(got, flag)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// gitImportName is the name file binds the session/git import to: the
// package's own name unless renamed. "" means the file imports it under no
// usable name (not at all, or blank), and dot reports a dot import.
func gitImportName(file *ast.File) (name string, dot bool) {
	for _, imp := range file.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != "github.com/aidan-bailey/loom/session/git" {
			continue
		}
		switch {
		case imp.Name == nil:
			return path.Base("session/git"), false
		case imp.Name.Name == ".":
			return "", true
		case imp.Name.Name == "_":
			return "", false
		}
		return imp.Name.Name, false
	}
	return "", false
}

// pushBaseUses returns the positions where file names PushBase through its
// session/git import, and whether it dot-imports the package, which hides
// the call from a selector scan.
func pushBaseUses(file *ast.File) (uses []token.Pos, dotImport bool) {
	local, dot := gitImportName(file)
	if dot {
		return nil, true
	}
	if local == "" {
		return nil, false
	}
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "PushBase" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == local {
			uses = append(uses, sel.Pos())
		}
		return true
	})
	return uses, false
}

// TestOnlyTheLandQueueCallsPushBase fails when production source other than
// core/landq_actions.go names git.PushBase: the base branch moves only
// through the land queue's reviewed, checked, serialized path, and a second
// caller would push it around the queue. The import name is resolved per
// file, so an aliased import is caught and a dot import is refused outright.
//
// It reads names, not types: a function value taken from PushBase and
// passed elsewhere is only seen where it is taken.
func TestOnlyTheLandQueueCallsPushBase(t *testing.T) {
	var offenders []string
	walkProductionGo(t, func(rel string, fset *token.FileSet, file *ast.File) {
		if strings.HasPrefix(rel, "session/git/") {
			return // the package's own definition and tests
		}
		uses, dot := pushBaseUses(file)
		if dot {
			offenders = append(offenders, rel+": dot-imports session/git, which hides calls of PushBase")
		}
		if rel == pushBaseCaller {
			return
		}
		for _, pos := range uses {
			offenders = append(offenders, fset.Position(pos).String())
		}
	})
	assert.Empty(t, offenders, "only the land queue pushes the base: call git.PushBase from "+pushBaseCaller+" alone")
}

func TestPushBaseUses_Detection(t *testing.T) {
	const imp = `import "github.com/aidan-bailey/loom/session/git"`
	for _, tc := range []struct {
		name, src string
		uses      int
		dot       bool
	}{
		{"a call", imp + "\nfunc f() { git.PushBase(a, b, c, nil) }", 1, false},
		{"an alias", `import g "github.com/aidan-bailey/loom/session/git"` + "\nfunc f() { g.PushBase() }", 1, false},
		{"a function value", imp + "\nvar f = git.PushBase", 1, false},
		{"a dot import", `import . "github.com/aidan-bailey/loom/session/git"` + "\nfunc f() { PushBase() }", 0, true},
		{"another selector named git", `import "os"` + "\nfunc f() { git.PushBase() }", 0, false},
		{"another function of the package", imp + "\nfunc f() { git.PushBranch() }", 0, false},
		{"another package's PushBase", imp + "\nfunc f() { other.PushBase() }", 0, false},
		{"an alias hides the package name", `import g "github.com/aidan-bailey/loom/session/git"` + "\nfunc f() { git.PushBase() }", 0, false},
		{"a blank import", `import _ "github.com/aidan-bailey/loom/session/git"` + "\nfunc f() { git.PushBase() }", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+tc.src, 0)
			require.NoError(t, err)
			uses, dot := pushBaseUses(file)
			assert.Len(t, uses, tc.uses)
			assert.Equal(t, tc.dot, dot)
		})
	}
}
