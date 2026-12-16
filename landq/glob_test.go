package landq

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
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
	for _, ok := range []string{"go.mod", "flow/**", "**/*.md", "a/**/z", "**", strings.Repeat("a", 256)} {
		assert.NoError(t, ValidGlob(ok), ok)
	}
	for pattern, want := range map[string]string{
		"":                       "empty",
		"/flow/**":               "starts with",
		"a**":                    "whole segment",
		"**a/b":                  "whole segment",
		"a/b**/c":                "whole segment",
		strings.Repeat("a", 257): "257 bytes",
	} {
		err := ValidGlob(pattern)
		if assert.Error(t, err, pattern) {
			assert.Contains(t, err.Error(), want, pattern)
		}
	}
}
