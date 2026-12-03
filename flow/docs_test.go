package flow

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
)

// headingSlugs is the set of anchors GitHub gives text's headings: each
// heading lowercased, with every rune that isn't a letter, digit, space or
// hyphen dropped and each space turned into a hyphen.
func headingSlugs(text string) map[string]bool {
	slugs := map[string]bool{}
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		heading := strings.TrimLeft(line, "#")
		if fenced || heading == line || !strings.HasPrefix(heading, " ") {
			continue
		}
		var b strings.Builder
		for _, r := range strings.ToLower(strings.TrimSpace(heading)) {
			switch {
			case r == ' ':
				b.WriteRune('-')
			case r == '-' || unicode.IsLetter(r) || unicode.IsDigit(r):
				b.WriteRune(r)
			}
		}
		slugs[b.String()] = true
	}
	return slugs
}

// Flow's guides link into each other's sections, and a section that moves
// between them leaves a link that lands nowhere, silently.
func TestFlowDocs_LinksAndAnchorsResolve(t *testing.T) {
	docs, err := filepath.Glob(filepath.FromSlash("plugin/docs/*.md"))
	assert.NoError(t, err)
	assert.NotEmpty(t, docs)
	for _, doc := range docs {
		p := filepath.ToSlash(doc)
		fenced := false
		for i, line := range strings.Split(read(t, p), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				fenced = !fenced
				continue
			}
			if fenced {
				continue
			}
			for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
				target := strings.Trim(m[1], "<>")
				if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
					continue
				}
				file, anchor, _ := strings.Cut(target, "#")
				resolved := p
				if file != "" {
					resolved = path.Join(path.Dir(p), file)
				}
				if _, err := os.Stat(filepath.FromSlash(resolved)); err != nil {
					assert.NoError(t, err, "%s:%d links %q, which doesn't exist", p, i+1, m[1])
					continue
				}
				if anchor != "" && strings.HasSuffix(resolved, ".md") {
					assert.True(t, headingSlugs(read(t, resolved))[anchor], "%s:%d links %q, but %s has no heading #%s", p, i+1, m[1], resolved, anchor)
				}
			}
		}
	}
}

// A heading glued to the line above it is what a section moved between the
// guides leaves at its seam, and some renderers then show it as text.
func TestFlowDocs_HeadingsFollowABlankLine(t *testing.T) {
	docs, err := filepath.Glob(filepath.FromSlash("plugin/docs/*.md"))
	assert.NoError(t, err)
	for _, doc := range docs {
		p := filepath.ToSlash(doc)
		fenced, prev := false, ""
		for i, line := range strings.Split(read(t, p), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				fenced = !fenced
			}
			if !fenced && i > 0 && strings.HasPrefix(line, "#") && strings.HasPrefix(strings.TrimLeft(line, "#"), " ") {
				assert.Empty(t, strings.TrimSpace(prev), "%s:%d: %q follows a line that isn't blank", p, i+1, line)
			}
			prev = line
		}
	}
}
