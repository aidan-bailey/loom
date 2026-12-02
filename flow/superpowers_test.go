package flow

import (
	"bufio"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The checks on loom's copy of superpowers (superpowers/, spec
// docs/superpowers/specs/2026-12-02-claude-specialised-superpowers-design.md).
// They read the source tree, by slash paths from this package's dir.

// skillSizeCap is where Claude Code cuts a skill it re-attaches after a
// compaction (about 5,000 tokens); a rule past it is lost for the rest of the
// session.
const skillSizeCap = 20000

// skillSizeTargets are tighter caps, by skill name, leaving room for flow's
// later injections.
var skillSizeTargets = map[string]int{}

// substitutionAllowed counts the intended $N and $ARGUMENTS in a SKILL.md, by
// path: Claude Code substitutes them when the skill loads.
var substitutionAllowed = map[string]int{}

// removedFiles are files loom deleted from upstream; no shipped file may name
// one.
var removedFiles = []string{
	"codex-tools.md", "gemini-tools.md", "pi-tools.md", "antigravity-tools.md", "hermes-tools.md", "muse-tools.md",
	"run-hook.cmd", "hooks-cursor.json", "gemini-extension.json",
}

// shippedDirs are the parts of superpowers/ that flow.Write ships.
var shippedDirs = []string{"superpowers/.claude-plugin", "superpowers/agents", "superpowers/hooks", "superpowers/skills"}

// shippedFiles is every file flow.Write ships from superpowers/, by slash path
// from this package's dir, sorted.
func shippedFiles(t *testing.T) []string {
	t.Helper()
	out := []string{"superpowers/LICENSE"}
	for _, dir := range shippedDirs {
		err := filepath.WalkDir(filepath.FromSlash(dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				out = append(out, filepath.ToSlash(p))
			}
			return nil
		})
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
	}
	sort.Strings(out)
	return out
}

// read is a source file's text.
func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(p))
	require.NoError(t, err)
	return string(b)
}

// frontmatter is a Markdown file's YAML front matter as top-level keys (a list
// value joined with ", ") and the body after it.
func frontmatter(t *testing.T, p string) (map[string]string, string) {
	t.Helper()
	text := read(t, p)
	rest, ok := strings.CutPrefix(text, "---\n")
	require.True(t, ok, "%s has no front matter", p)
	fm, body, ok := strings.Cut(rest, "\n---\n")
	require.True(t, ok, "%s's front matter is unterminated", p)
	out := map[string]string{}
	var key string
	sc := bufio.NewScanner(strings.NewReader(fm))
	for sc.Scan() {
		line := sc.Text()
		if item, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok && key != "" && strings.HasPrefix(line, " ") {
			if out[key] != "" {
				out[key] += ", "
			}
			out[key] += item
			continue
		}
		if strings.HasPrefix(line, " ") || !strings.Contains(line, ":") {
			continue
		}
		k, v, _ := strings.Cut(line, ":")
		key = k
		out[k] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return out, body
}

// skillFiles is every superpowers/skills/<name>/SKILL.md, by name.
func skillFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.FromSlash("superpowers/skills/*/SKILL.md"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	out := map[string]string{}
	for _, p := range paths {
		p = filepath.ToSlash(p)
		out[path.Base(path.Dir(p))] = p
	}
	return out
}

func TestSuperpowers_SkillsFitTheCompactionCut(t *testing.T) {
	for name, p := range skillFiles(t) {
		n := utf8.RuneCountInString(read(t, p))
		limit := skillSizeCap
		if target, ok := skillSizeTargets[name]; ok {
			limit = target
		}
		t.Logf("%-36s %6d characters, %6d to spare under %d", name, n, limit-n, limit)
		assert.LessOrEqual(t, n, limit, "%s is past %d characters", p, limit)
	}
}

// mdLink is a Markdown link's target.
var mdLink = regexp.MustCompile(`\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)

func TestSuperpowers_RelativeLinksResolve(t *testing.T) {
	for _, p := range shippedFiles(t) {
		if !strings.HasSuffix(p, ".md") {
			continue
		}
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
				if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "#") {
					continue
				}
				target, _, _ = strings.Cut(target, "#")
				resolved := path.Join(path.Dir(p), target)
				_, err := os.Stat(filepath.FromSlash(resolved))
				assert.NoError(t, err, "%s:%d links %q, which doesn't exist", p, i+1, m[1])
			}
		}
	}
}

// substitution is what Claude Code replaces in a SKILL.md as it loads.
var substitution = regexp.MustCompile(`\$[0-9]|\$ARGUMENTS`)

func TestSuperpowers_NoUnintendedSubstitution(t *testing.T) {
	for _, p := range skillFiles(t) {
		got := len(substitution.FindAllString(read(t, p), -1))
		assert.Equal(t, substitutionAllowed[p], got, "%s holds %d of $N or $ARGUMENTS, which Claude Code would substitute", p, got)
	}
}

func TestSuperpowers_NoMentionOfRemovedFiles(t *testing.T) {
	for _, p := range shippedFiles(t) {
		text := read(t, p)
		for _, gone := range removedFiles {
			assert.NotContains(t, text, gone, "%s names %s, which loom removed", p, gone)
		}
	}
}

// The names loom's context (session/loom_context_flow.md), flow's dispatch
// guide and loom flow's skeleton tools rely on.
func TestSuperpowers_NamesLoomReliesOn(t *testing.T) {
	plans := read(t, "superpowers/skills/writing-plans/SKILL.md")
	for _, want := range []string{"Subagent-driven", "Native", "**Spec:**", "## Global Constraints", "## Review Focus", "docs/superpowers/plans/"} {
		assert.Contains(t, plans, want, "writing-plans")
	}
	brainstorming := read(t, "superpowers/skills/brainstorming/SKILL.md")
	for _, want := range []string{"A small change", "A project", "Builder check", "docs/superpowers/specs/"} {
		assert.Contains(t, brainstorming, want, "brainstorming")
	}
}
