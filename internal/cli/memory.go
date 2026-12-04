package cli

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/spf13/cobra"
)

// hookInputCap bounds what `loom memory hook` reads of Claude's payload: a
// PostToolUse payload carries the tool's whole input and output, and the
// path sits near its front. The rest is drained, so Claude's write never
// fails.
const hookInputCap = 16 << 20

// MemoryCmd is `loom memory`: what Claude's hooks run to report memory
// writes to the daemon. It is hidden: it is not for people. main attaches
// it.
var MemoryCmd = newMemoryCmd()

func newMemoryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "memory",
		Short:  "Memory sync commands that Claude's hooks run",
		Hidden: true,
	}
	cmd.AddCommand(newMemoryHookCmd())
	return cmd
}

// newMemoryHookCmd builds `loom memory hook --launch <id> --dir <dir>`,
// the async PostToolUse hook on Write and Edit (session/hooks): it reads
// Claude's payload from stdin and, when the tool wrote a memory file in dir,
// casts a ReportMemoryWrite to the running daemon. It dials a daemon that
// runs and never starts or joins one, and it always exits 0 quietly:
// Claude runs it after every Write and Edit, and a daemon that is down, a
// payload it can't read or a refused cast must not show as a hook error.
// It never logs or stores the payload.
func newMemoryHookCmd() *cobra.Command {
	var launch, dir string
	cmd := &cobra.Command{
		Use:           "hook",
		Short:         "Report a memory write (a Claude hook)",
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(c *cobra.Command, _ []string) error {
			runMemoryHook(c.InOrStdin(), launch, dir, func(dir, rel, agent string) error {
				if Dial == nil {
					return nil
				}
				rc, err := Dial()
				if err != nil {
					return err
				}
				defer rc.Close()
				rc.ReportMemoryWrite(launch, dir, rel, agent)
				// The command exits next, and a cast has no reply: a request
				// after it, waited for, has the cast reach the daemon first.
				rc.ReloadAccounts()
				return nil
			})
			return nil
		},
	}
	// A flag Claude never passes would otherwise exit 1.
	cmd.SetFlagErrorFunc(func(*cobra.Command, error) error { return nil })
	cmd.Flags().StringVar(&launch, "launch", "", "The launch ID (the hooks folder's launch-id)")
	cmd.Flags().StringVar(&dir, "dir", "", "The launch's managed memory directory")
	return cmd
}

// hookPayload is the part of a PostToolUse payload the hook reads.
type hookPayload struct {
	Cwd       string `json:"cwd"`
	AgentType string `json:"agent_type"`
	ToolInput struct {
		FilePath string `json:"file_path"`
	} `json:"tool_input"`
	// ToolResponse is a JSON string when the call failed (the error's
	// text); for a write that went through it is an object.
	ToolResponse json.RawMessage `json:"tool_response"`
}

// runMemoryHook reads Claude's PostToolUse payload from in (at most
// hookInputCap, then drains the rest) and, when the tool wrote a valid
// memory file inside dir, calls report with dir, the file's "/"-separated
// path under it and the agent type ("" for Claude's main thread). It
// reports nothing for a failed call, a path outside dir, MEMORY.md or a
// name Weaver would refuse, and ignores report's error: the poll finds
// what a lost report missed.
func runMemoryHook(in io.Reader, launch, dir string, report func(dir, rel, agent string) error) {
	data, _ := io.ReadAll(io.LimitReader(in, hookInputCap))
	_, _ = io.Copy(io.Discard, in)
	if launch == "" || dir == "" {
		return
	}
	var p hookPayload
	if json.Unmarshal(data, &p) != nil {
		return
	}
	if t := strings.TrimSpace(string(p.ToolResponse)); strings.HasPrefix(t, `"`) {
		return // a failed call: nothing was written
	}
	path := p.ToolInput.FilePath
	if path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		if p.Cwd == "" {
			return
		}
		path = filepath.Join(p.Cwd, path)
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return
	}
	rel = filepath.ToSlash(rel)
	if !memsync.ValidPath(rel) {
		return
	}
	_ = report(dir, rel, p.AgentType)
}
