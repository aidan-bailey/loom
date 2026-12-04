package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/session/agent"
)

const (
	genericPendingPrompt = "Proceed? (y/n)"
	genericTrustPrompt   = "Trust this folder? (y/n)"
	usage                = "commands: work N | ask | trust | bell | title TEXT | edit | write PATH TEXT | commit | crash | exit"
	// clearScreen wipes the visible screen after a prompt is answered so
	// the pattern stops matching loom's scan, the way a real agent redraws.
	clearScreen = "\x1b[2J\x1b[H"
)

// persona is the agent fakeagent impersonates. It is resolved through
// loom's own adapter registry, so prompt texts cannot drift from what loom
// scans for.
type persona struct {
	name          string
	pendingPrompt string
	trustPrompt   string
}

func personaFor(argv0 string) persona {
	ad := agent.DefaultRegistry().Lookup(argv0)
	p := persona{name: ad.Name(), pendingPrompt: ad.PendingPromptPattern(), trustPrompt: genericTrustPrompt}
	if p.pendingPrompt == "" {
		p.pendingPrompt = genericPendingPrompt
	}
	if pats := ad.TrustPromptPatterns(); len(pats) > 0 {
		p.trustPrompt = pats[0]
	}
	return p
}

type fakeAgent struct {
	p  persona
	in *bufio.Scanner
	// lines carries stdin's lines (readStdin), and closes at EOF: a mod
	// message can then arrive while the agent waits for one.
	lines chan string
	out   io.Writer
	dir   string
	sleep func(time.Duration)
	git   func(dir string, args ...string) error
	edits int
	// hooks fires loom's hooks the way Claude does; nil without --settings.
	hooks *hookEmitter
	// trustFirst makes run show the trust prompt and wait for its answer
	// before the banner, as an agent in a folder it has not been told to
	// trust does on launch (--trust-first).
	trustFirst bool
	// mod plays the loom mod; nil without LOOM_MOD_SOCKET and LOOM_LAUNCH.
	mod *modClient
}

func newFakeAgent(p persona, in io.Reader, out io.Writer, dir string) *fakeAgent {
	a := &fakeAgent{p: p, in: bufio.NewScanner(in), lines: make(chan string), out: out, dir: dir, sleep: time.Sleep, git: runGit}
	go a.readStdin()
	return a
}

// readStdin feeds stdin's lines to a.lines and closes it at EOF.
func (a *fakeAgent) readStdin() {
	for a.in.Scan() {
		a.lines <- a.in.Text()
	}
	close(a.lines)
}

func runGit(dir string, args ...string) error {
	cmd := internalexec.GitCommand(context.Background(), dir, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return nil
}

// run executes stdin commands, and the mod's messages, until exit, crash,
// or EOF and returns the process exit code.
func (a *fakeAgent) run() int {
	if a.trustFirst {
		a.await(a.p.trustPrompt, "trusted")
	}
	a.hooks.sessionStart()
	fmt.Fprintf(a.out, "fakeagent: %s persona\n%s\n", a.p.name, usage)
	// The mod polls until the agent exits.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var mods <-chan modMsg // nil without a mod: never ready
	if a.mod != nil {
		mods = a.mod.out
		go a.mod.run(ctx)
	}
	for {
		fmt.Fprint(a.out, "> ")
		// A typed line and a mod message ready together run in either
		// order (select picks at random), where Claude runs its queue in
		// order: a test must not depend on which goes first.
		select {
		case line, ok := <-a.lines:
			if !ok {
				a.hooks.emit("SessionEnd", map[string]any{"reason": "other"})
				return 0
			}
			if code, done := a.runLine(strings.TrimSpace(line)); done {
				return code
			}
		case m := <-mods:
			if code, done := a.runModMessage(ctx, m); done {
				return code
			}
		}
	}
}

// runModMessage runs a mod message as a prompt, as Claude runs a prompt the
// mod submitted once the session is idle, reporting its turn started and
// complete; the answer is what the Stop hook reports.
func (a *fakeAgent) runModMessage(ctx context.Context, m modMsg) (code int, done bool) {
	turn := newTurnID()
	a.mod.report(ctx, map[string]any{"kind": "started", "id": m.ID, "turnId": turn})
	fmt.Fprintln(a.out, m.Text)
	code, done = a.runLine(strings.TrimSpace(m.Text))
	a.mod.report(ctx, map[string]any{"kind": "complete", "id": m.ID, "turnId": turn, "text": "fakeagent finished: " + m.Text, "reason": "answer"})
	return code, done
}

func (a *fakeAgent) runLine(line string) (code int, done bool) {
	cmd, arg, _ := strings.Cut(line, " ")
	switch cmd {
	case "", "crash":
	case "exit":
		a.hooks.emit("SessionEnd", map[string]any{"reason": "prompt_input_exit"})
	default:
		// Every other line is a prompt: Claude fires UserPromptSubmit when
		// it arrives and Stop when the turn ends. The Stop's message is
		// never printed, so a card showing it proves it came from a hook.
		a.hooks.emit("UserPromptSubmit", map[string]any{"prompt": line})
		defer a.hooks.emit("Stop", map[string]any{
			"last_assistant_message": "fakeagent finished: " + line,
			"background_tasks":       []any{},
			"stop_hook_active":       false,
		})
	}
	switch cmd {
	case "":
	case "work":
		a.work(arg)
	case "ask":
		a.hooks.emit("PermissionRequest", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "true"}})
		a.await(a.p.pendingPrompt, "answered")
	case "trust":
		a.await(a.p.trustPrompt, "trusted")
	case "bell":
		fmt.Fprint(a.out, "\a")
	case "title":
		fmt.Fprintf(a.out, "\x1b]2;%s\x07", arg)
	case "edit":
		a.edit()
	case "write":
		a.write(arg)
	case "commit":
		a.commit()
	case "crash":
		fmt.Fprintln(a.out, "fakeagent: crashing")
		return 1, true
	case "exit":
		return 0, true
	default:
		fmt.Fprintf(a.out, "unknown command %q; %s\n", cmd, usage)
	}
	return 0, false
}

func (a *fakeAgent) work(arg string) {
	secs, err := strconv.Atoi(arg)
	if err != nil || secs < 0 {
		fmt.Fprintf(a.out, "work: want a non-negative number of seconds, got %q\n", arg)
		return
	}
	ticks := secs * 10
	for i := 1; i <= ticks; i++ {
		fmt.Fprintf(a.out, "working %d/%d\n", i, ticks)
		a.sleep(100 * time.Millisecond)
	}
	fmt.Fprintln(a.out, "work done")
}

// await shows prompt and waits for stdin's answer. Only stdin answers it: a
// mod message waits in its channel, as a submitted prompt never answers
// Claude's dialog.
func (a *fakeAgent) await(prompt, verb string) {
	fmt.Fprintln(a.out, prompt)
	line, ok := <-a.lines
	if !ok {
		return
	}
	fmt.Fprintf(a.out, "%s%s: %q\n", clearScreen, verb, line)
}

func (a *fakeAgent) edit() {
	a.edits++
	path := filepath.Join(a.dir, "fakeagent.txt")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		fmt.Fprintf(a.out, "edit: %v\n", err)
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintf(f, "edit %d\n", a.edits); err != nil {
		fmt.Fprintf(a.out, "edit: %v\n", err)
		return
	}
	fmt.Fprintf(a.out, "edited %s\n", path)
}

// write plays Claude's Write tool: it writes TEXT and a newline to PATH
// (relative to the agent's directory unless absolute, creating parent
// directories) and fires PostToolUse for it.
func (a *fakeAgent) write(arg string) {
	path, text, ok := strings.Cut(arg, " ")
	if !ok || path == "" {
		fmt.Fprintln(a.out, "write: want PATH TEXT")
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(a.dir, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(a.out, "write: %v\n", err)
		return
	}
	if err := os.WriteFile(path, []byte(text+"\n"), 0o644); err != nil {
		fmt.Fprintf(a.out, "write: %v\n", err)
		return
	}
	a.hooks.emit("PostToolUse", map[string]any{
		"tool_name":     "Write",
		"tool_input":    map[string]any{"file_path": path, "content": text},
		"tool_response": map[string]any{"type": "create", "filePath": path},
	})
	fmt.Fprintf(a.out, "fakeagent wrote %s\n", path)
}

func (a *fakeAgent) commit() {
	for _, args := range [][]string{{"add", "-A"}, {"commit", "--no-verify", "-m", "fakeagent: commit"}} {
		if err := a.git(a.dir, args...); err != nil {
			fmt.Fprintf(a.out, "commit: %v\n", err)
			return
		}
	}
	fmt.Fprintln(a.out, "committed")
}
