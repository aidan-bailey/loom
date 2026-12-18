package landq

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatchPath(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"flow/**", "flow/lib/test.sh", true},
		{"flow/**", "flow", false},
		{"flow/**", "flowx/a", false},
		{"**/*.md", "README.md", true},
		{"**/*.md", "docs/a/b.md", true},
		{"*.md", "docs/a.md", false},
		{"docs/*", "docs/a/b.md", false},
		{"a/**/z", "a/z", true},
		{"a/**/z", "a/b/c/z", true},
		{"internal/web/ui/**", "internal/web/ui/src/a b.ts", true},
		{"go.mod", "go.mod", true},
		{"go.mod", "x/go.mod", false},
		// beyond the brief's table: "*" inside a segment, "**" alone, and the
		// characters other globs make special.
		{"a*c", "abc", true},
		{"a*c", "ac", true},
		{"a*c", "ab", false},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "acb", false},
		{"*", "", false},
		{"**", "a/b", true},
		{"a?c", "abc", false},
		{"a?c", "a?c", true},
		{"[ab]", "a", false},
		{"a/**/z", "a/b/y", false},
	} {
		assert.Equal(t, tc.want, MatchPath(tc.pattern, tc.path), "%q against %q", tc.pattern, tc.path)
	}
}

func TestValidGlob(t *testing.T) {
	for _, ok := range []string{"go.mod", "flow/**", "**/*.md", "a/**/z", "**", ".github/**", "a/..b", strings.Repeat("a", 256)} {
		assert.NoError(t, ValidGlob(ok), ok)
	}
	for pattern, want := range map[string]string{
		"":                       "empty",
		"/flow/**":               "starts with",
		"a**":                    "whole segment",
		"**a/b":                  "whole segment",
		"a/b**/c":                "whole segment",
		strings.Repeat("a", 257): "257 bytes",
		"flow/":                  `"flow/" has an empty segment`,
		"a//b":                   `"a//b" has an empty segment`,
		"./flow/**":              `"./flow/**" has a "." segment`,
		"flow/./x":               `"flow/./x" has a "." segment`,
		"../flow/**":             `"../flow/**" has a ".." segment`,
		"a/../b":                 `"a/../b" has a ".." segment`,
	} {
		err := ValidGlob(pattern)
		if assert.Error(t, err, pattern) {
			assert.Contains(t, err.Error(), want, pattern)
		}
	}
}

func TestMatchPath_ManyDoubleStarsDoNotBlowUp(t *testing.T) {
	path := strings.Repeat("a/", 30) + "y" // 31 segments, none of them "x"
	for name, pattern := range map[string]string{
		"adjacent":     strings.Repeat("**/", 20) + "x",
		"non-adjacent": strings.Repeat("**/a/", 20) + "x",
		"widest":       strings.Repeat("**/", 85) + "x",
	} {
		require.NoError(t, ValidGlob(pattern), name)
		done := make(chan bool, 1)
		go func() { done <- MatchPath(pattern, path) }()
		select {
		case got := <-done:
			assert.False(t, got, name)
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: MatchPath did not finish in 5s", name)
		}
	}
	// the same shapes still match when they should
	assert.True(t, MatchPath(strings.Repeat("**/", 20)+"y", path))
	assert.True(t, MatchPath(strings.Repeat("**/a/", 20)+"y", path))
	assert.False(t, MatchPath("**/a/**/a/**/b", path))
}
