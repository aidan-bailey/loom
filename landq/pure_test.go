package landq

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const loomModule = "github.com/aidan-bailey/loom/"

// forbiddenImports are the imports of a production file of this package that
// break its rules: a process or the network (any file), another loom package
// but config (any file), and (for the rule table's two files) the filesystem
// and config too. A file that imports a path under another name, or blank, is
// still importing it, so the path alone is looked at; what the scan can't see
// is I/O through a package it allows (a value from config that opens a file).
func forbiddenImports(file *ast.File, ruleTable bool) []string {
	var bad []string
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case p == "os/exec", p == "net", p == "net/http", strings.HasPrefix(p, "net/"):
			bad = append(bad, p)
		case strings.HasPrefix(p, loomModule) && p != loomModule+"config":
			bad = append(bad, p)
		case ruleTable && (p == "os" || p == "io" || p == "io/fs" || p == "io/ioutil" || p == loomModule+"config"):
			bad = append(bad, p)
		}
	}
	return bad
}

// TestLandqImportsNoIOBeyondTheQueueFile scans every production file of the
// package: none imports a process, the network or another loom package but
// config, and decide.go and apply.go (the rule table) import no os, io or
// config. It sees imports, not calls: a call through an allowed package is
// invisible to it.
func TestLandqImportsNoIOBeyondTheQueueFile(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	fset := token.NewFileSet()
	var scanned int
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		require.NoError(t, err, name)
		scanned++
		ruleTable := name == "decide.go" || name == "apply.go"
		assert.Empty(t, forbiddenImports(f, ruleTable), "%s: the package stays pure: no process, network or other loom package, and no file I/O beyond LoadQueue and SaveQueue (queue.go)", name)
	}
	_, err = os.Stat("decide.go")
	require.NoError(t, err, "the scan must see the rule table")
	require.GreaterOrEqual(t, scanned, 5)
}

func TestForbiddenImports_Detection(t *testing.T) {
	tests := []struct {
		name      string
		imports   string
		ruleTable bool
		want      []string
	}{
		{"os/exec", `import "os/exec"`, false, []string{"os/exec"}},
		{"os/exec aliased", `import x "os/exec"`, false, []string{"os/exec"}},
		{"os/exec blank", `import _ "os/exec"`, false, []string{"os/exec"}},
		{"net", `import "net"`, false, []string{"net"}},
		{"net/http", `import "net/http"`, false, []string{"net/http"}},
		{"net/url is network too", `import "net/url"`, false, []string{"net/url"}},
		{"core", `import "github.com/aidan-bailey/loom/core"`, false, []string{"github.com/aidan-bailey/loom/core"}},
		{"session/git", `import "github.com/aidan-bailey/loom/session/git"`, false, []string{"github.com/aidan-bailey/loom/session/git"}},
		{"config is allowed in the queue file", `import "github.com/aidan-bailey/loom/config"`, false, nil},
		{"os is allowed in the queue file", `import "os"`, false, nil},
		{"the standard library's pure packages", `import ("fmt"; "slices"; "time"; "strings")`, true, nil},
		{"os in the rule table", `import "os"`, true, []string{"os"}},
		{"io in the rule table", `import "io"`, true, []string{"io"}},
		{"io/fs in the rule table", `import "io/fs"`, true, []string{"io/fs"}},
		{"config in the rule table", `import "github.com/aidan-bailey/loom/config"`, true, []string{"github.com/aidan-bailey/loom/config"}},
		{"a similarly named path outside the module", `import "example.com/github.com/aidan-bailey/loom/core"`, false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x; "+tc.imports, parser.ImportsOnly)
			require.NoError(t, err)
			assert.Equal(t, tc.want, forbiddenImports(f, tc.ruleTable))
		})
	}
}
