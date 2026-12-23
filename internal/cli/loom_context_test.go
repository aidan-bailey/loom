package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loomContextFragments are the loom-context fragments that teach
// `loom job` ("Loom itself"), `loom session` ("Other sessions") and
// `loom flow` ("The agent flow") to every Claude session loom launches
// (session package, WriteLoomContextFiles), and a subagent's own.
var loomContextFragments = []string{"../../session/loom_context_shared.md", "../../session/loom_context_sessions.md", "../../session/loom_context_flow.md", loomContextSubagent}

// loomContextSubagent is the fragment only subagents get, which teaches them to
// wait for a job.
const loomContextSubagent = "../../session/loom_context_subagent.md"

// codeSpan is one inline code span: a run between single backticks.
var codeSpan = regexp.MustCompile("`([^`]+)`")

// Every `loom session <sub> …`, `loom job <sub> …`, `loom feedback <sub> …` or `loom flow <sub> …`
// span in the loom-context fragments names a real subcommand and flags it has
// (for a flow tool, which hands its flags to its script, flags the script's
// source names), and every span that is a bare flag one some subcommand of them has. An agent following
// a stale line fails on an unknown command or flag, and nothing else would
// notice.
func TestLoomContext_NamesRealSessionFlags(t *testing.T) {
	var text strings.Builder
	for _, path := range loomContextFragments {
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		text.Write(b)
	}
	roots := map[string]*cobra.Command{"session": newSessionCmd(), "job": newJobCmd(), "feedback": newFeedbackCmd(), "flow": newFlowCmd()}

	var commands, bare int
	for _, m := range codeSpan.FindAllStringSubmatch(text.String(), -1) {
		span := m[1]
		words := strings.Fields(span)
		switch {
		case len(words) >= 3 && words[0] == "loom" && roots[words[1]] != nil:
			commands++
			sub := subcommandNamed(roots[words[1]], words[2])
			if !assert.NotNil(t, sub, "`%s`: loom %s has no subcommand %q", span, words[1], words[2]) {
				continue
			}
			script := flowToolScript(words[1], words[2])
			for _, w := range words[3:] {
				f, ok := parseFlag(w)
				switch {
				case !ok:
				case script != "":
					src, err := os.ReadFile(filepath.Join("../../flow/lib", script))
					require.NoError(t, err)
					assert.Contains(t, string(src), `"`+f.word()+`"`, "`%s`: %s never reads the flag %s", span, script, w)
				default:
					assert.True(t, f.on(sub), "`%s`: loom %s %s has no flag %s", span, words[1], words[2], w)
				}
			}
		case strings.HasPrefix(span, "-"):
			bare++
			f, ok := parseFlag(words[0])
			assert.True(t, ok && (f.onAny(roots["session"]) || f.onAny(roots["job"]) || f.onAny(roots["feedback"])), "`%s`: no loom session, job or feedback subcommand has this flag", span)
		}
	}
	assert.Positive(t, commands, "no `loom session <subcommand>` or `loom job <subcommand>` span in %s", loomContextFragments)
	assert.Positive(t, bare, "no bare flag span in %s", loomContextFragments)
}

// flowToolScript is the script a `loom flow <name>` tool runs, or "" for
// another command: a tool parses no flags, so its script's are the ones
// a span may name.
func flowToolScript(root, name string) string {
	if root != "flow" {
		return ""
	}
	for _, tool := range flowTools {
		if tool.name == name {
			return tool.script
		}
	}
	return ""
}

// subcommandNamed is root's subcommand called name, or nil.
func subcommandNamed(root *cobra.Command, name string) *cobra.Command {
	for _, c := range root.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}

// flagRef is a flag a span names: a long name for "--x", a shorthand for
// "-x".
type flagRef struct {
	name  string
	short bool
}

// parseFlag is the flag word names, brackets and "=value" stripped
// ("[--wait]" is --wait), and whether it names one.
func parseFlag(word string) (flagRef, bool) {
	word = strings.Trim(word, "[]")
	switch {
	case strings.HasPrefix(word, "--") && len(word) > 2:
		name, _, _ := strings.Cut(word[2:], "=")
		return flagRef{name: name}, true
	case strings.HasPrefix(word, "-") && len(word) == 2 && word[1] != '-':
		return flagRef{name: word[1:], short: true}, true
	}
	return flagRef{}, false
}

// word is f as a command line writes it: "--name" or "-n".
func (f flagRef) word() string {
	if f.short {
		return "-" + f.name
	}
	return "--" + f.name
}

// on reports whether cmd has f, as its own flag or one it inherits (the
// session command's persistent -w/--workspace).
func (f flagRef) on(cmd *cobra.Command) bool {
	if f.short {
		return cmd.Flags().ShorthandLookup(f.name) != nil || cmd.InheritedFlags().ShorthandLookup(f.name) != nil
	}
	return cmd.Flags().Lookup(f.name) != nil || cmd.InheritedFlags().Lookup(f.name) != nil
}

// onAny reports whether some subcommand of root has f.
func (f flagRef) onAny(root *cobra.Command) bool {
	for _, c := range root.Commands() {
		if f.on(c) {
			return true
		}
	}
	return false
}

// An agent that stops its follower's background task never sees the
// follower's last line, so the context says what becomes of the job.
func TestLoomContext_SaysWhatStoppingAFollowerLeaves(t *testing.T) {
	b, err := os.ReadFile("../../session/loom_context_shared.md")
	require.NoError(t, err)
	assert.Contains(t, string(b), "An interrupt or stopping its background task ends the follower, never the job: `loom job wait N` follows it again, `loom job cancel N` cancels it. A Bash timeout can move the follower to the background, where it goes on.")
}

// The wait a subagent is told to make ends before the Bash timeout it is told to
// give it, which is the longest Claude Code lets a subagent's call run in the
// foreground, and is as long as a flow wait's (waitCap). The shared fragment has
// it too, for a fork, which never gets the subagent's.
func TestLoomContext_ASubagentsWaitFitsItsBashCall(t *testing.T) {
	for _, path := range []string{loomContextSubagent, "../../session/loom_context_shared.md"} {
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		m := regexp.MustCompile("`loom job wait N --for (\\d+)`, with Bash's `timeout` at (\\d+)").FindSubmatch(b)
		require.NotNil(t, m, path)
		wait, err := time.ParseDuration(string(m[1]) + "s")
		require.NoError(t, err)
		timeout, err := time.ParseDuration(string(m[2]) + "ms")
		require.NoError(t, err)
		assert.Less(t, wait, timeout)
		assert.Equal(t, waitCap, wait)
		assert.Equal(t, 3*time.Minute, timeout)
	}
	assert.Contains(t, newJobWaitCmd().Long, "--for 170 with Bash's timeout at 180000")
}

// The loom context names `fix`, `publish` and `close` as the user's, spelled
// as the commands, and `publish` is a real subcommand.
func TestLoomContext_NamesFeedbackPublish(t *testing.T) {
	b, err := os.ReadFile("../../session/loom_context_shared.md")
	require.NoError(t, err)
	for _, span := range []string{"`loom feedback fix`", "`loom feedback publish`", "`loom feedback close`"} {
		assert.Contains(t, string(b), span)
	}
	assert.NotNil(t, subcommandNamed(newFeedbackCmd(), "publish"))
}
