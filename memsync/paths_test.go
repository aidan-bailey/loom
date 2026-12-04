package memsync

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidPath(t *testing.T) {
	for _, ok := range []string{"a.md", "topic/x.md", "a/b/c/d.md", "sub/MEMORY.md", "_x.md", "a-b.c_d.md", strings.Repeat("a", 252) + ".md"} {
		assert.True(t, ValidPath(ok), ok)
	}
	for _, bad := range []string{
		"", "MEMORY.md", "memory.MD", "Memory.md", ".hidden.md", "a b.md", "a.txt", "/a.md", "a//b.md",
		"../a.md", "a/b/c/d/e.md", `a\b.md`, "a/", "a.md/", "-a.md", "é.md", "a\x00.md",
		strings.Repeat("a", 253) + ".md",
	} {
		assert.False(t, ValidPath(bad), bad)
	}
	assert.Equal(t, 255, len(strings.Repeat("a", 252)+".md"))
}
