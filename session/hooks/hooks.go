package hooks

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Layout of an instance's hooks folder.
const (
	settingsFile = "settings.json"
	launchIDFile = "launch-id"
	eventsSubdir = "events"
	briefFile    = "subagent-context.json"
)

// SettingsPath is the file passed to claude --settings.
func SettingsPath(dir string) string { return filepath.Join(dir, settingsFile) }

// EventsDir is where hooks write one file per event.
func EventsDir(dir string) string { return filepath.Join(dir, eventsSubdir) }

// BriefPath is the file briefCommand prints: the SubagentStart hook output
// that hands a subagent loom's context.
func BriefPath(dir string) string { return filepath.Join(dir, briefFile) }

func launchIDPath(dir string) string { return filepath.Join(dir, launchIDFile) }

// SafePath reports whether p can be embedded in the single-quoted hook
// command and the single-quoted --settings flag.
func SafePath(p string) bool { return !strings.ContainsRune(p, '\'') }

// HookCommand returns the shell command every hook runs. It writes the
// payload Claude pipes on stdin to a new file in eventsDir, first as .tmp
// and then renamed, so a reader never sees a partial file. It always exits
// 0 and always reads its whole input, including when eventsDir is gone or
// the disk is full, so Claude never reports a hook error or fails writing
// the payload. The name is <unix-nanos>-<pid>; macOS date prints a literal
// N for %N, so there the pid alone keeps names unique and the scan orders
// by modification time. eventsDir must satisfy SafePath.
func HookCommand(eventsDir string) string {
	return `f='` + eventsDir + `/'"$(date +%s%N)-$$"; ` +
		`{ cat > "$f.tmp" && mv "$f.tmp" "$f.json"; } 2>/dev/null || cat >/dev/null`
}

// briefMatcher matches every agent type but a fork, which already holds
// its parent's whole prompt. Claude Code reads a matcher holding any
// character but letters, digits, _, -, spaces, "," and "|" as an
// unanchored JavaScript regex; Go's regexp has no lookahead, so only the
// opt-in TestRealClaude_SubagentBrief can pin what it matches.
const briefMatcher = "^(?!fork$)"

// briefCommand returns the shell command that hands a subagent the brief
// at briefPath, which holds the whole hook output. Like HookCommand it
// reads its whole input first and always exits 0, so Claude never fails
// writing the payload or reports a hook error; with the file gone it
// prints nothing, and the subagent starts unbriefed. briefPath must
// satisfy SafePath.
func briefCommand(briefPath string) string {
	return `cat >/dev/null; cat '` + briefPath + `' 2>/dev/null; exit 0`
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
	Async   bool   `json:"async,omitempty"`
}

// The git guard's entry (flow in loom spec §5.3): a PreToolUse hook on
// Bash, Write and Edit, with the 10 s timeout flow's agents' own hook had.
const (
	eventPreToolUse = "PreToolUse"
	guardMatcher    = "Bash|Write|Edit"
	guardTimeout    = 10
)

// The memory hook's entry: an async PostToolUse hook on Write and Edit,
// running `loom memory hook`, which reports a write inside the launch's
// managed memory dir to the daemon. It is async so a slow daemon never
// holds Claude's turn; the timeout bounds the process.
const (
	// EventPostToolUse is the event the memory hook registers under. It is
	// not in HookEvents: the recorder doesn't record tool calls.
	EventPostToolUse  = "PostToolUse"
	memoryMatcher     = "Write|Edit"
	memoryHookTimeout = 10
)

// MemoryHook asks for the memory hook: Exe is the loom binary it runs and
// Dir the launch's managed memory dir. Both must satisfy SafePath.
type MemoryHook struct{ Exe, Dir string }

// MemoryHookCommand returns the shell command of the memory hook for a
// launch: `'<exe>' memory hook --launch <launchID> --dir '<dir>'`. exe and
// dir must satisfy SafePath; launchID is hex.
func MemoryHookCommand(exe, launchID, dir string) string {
	return "'" + exe + "' memory hook --launch " + launchID + " --dir '" + dir + "'"
}

type hookMatcher struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

// loomAllow is the Bash permission rules every launch's settings carry: the
// loom commands its context tells the agent to use freely, which reach only
// the loom daemon. Claude Code settles an allowed call before auto mode's
// classifier, which reads neither loom's appended context nor the daemon's
// role, and blocked `loom session send` and `loom feedback add` as
// unsanctioned communication. A rule here must name a command that runs
// nothing it is handed: `loom job submit` and `loom job run` run the command
// after their --, so allowing them would allow any command; `loom session
// new` costs the owner a session, which the context says to start only when
// asked. Each rule comes bare and with " *" for its arguments.
var loomAllow = func() []string {
	var rules []string
	for _, c := range []string{
		"loom session send", "loom session list",
		"loom feedback add", "loom feedback list", "loom feedback show",
		"loom job list",
	} {
		rules = append(rules, "Bash("+c+")", "Bash("+c+" *)")
	}
	return rules
}()

type permissionsDoc struct {
	Allow []string `json:"allow"`
}

type settingsDoc struct {
	Hooks               map[string][]hookMatcher `json:"hooks"`
	Permissions         permissionsDoc           `json:"permissions"`
	AutoMemoryDirectory string                   `json:"autoMemoryDirectory,omitempty"`
}

// SettingsJSON returns the settings file registering HookCommand for every
// event in HookEvents. Claude adds these hooks to the user's own. A
// non-empty autoMemoryDir also sets Claude's autoMemoryDirectory, which
// outranks the user's own settings for this launch. A non-empty briefPath
// adds a second SubagentStart entry, for every agent type but a fork
// (briefMatcher), running briefCommand on it. A non-empty guardCommand adds
// a PreToolUse entry on Bash, Write and Edit running it: loom's git guard for
// flow's agents (`loom flow guard`), the one hook here that may exit
// non-zero, to block a call. Every file allows loomAllow's commands, which
// Claude adds to the user's own rules.
func SettingsJSON(eventsDir, autoMemoryDir, briefPath, guardCommand string) ([]byte, error) {
	return settingsJSON(eventsDir, autoMemoryDir, briefPath, guardCommand, "")
}

// settingsJSON is SettingsJSON with the memory hook's command: a non-empty
// memoryCommand adds an async PostToolUse entry on Write and Edit running
// it.
func settingsJSON(eventsDir, autoMemoryDir, briefPath, guardCommand, memoryCommand string) ([]byte, error) {
	cmd := HookCommand(eventsDir)
	doc := settingsDoc{
		Hooks:               make(map[string][]hookMatcher, len(HookEvents)),
		Permissions:         permissionsDoc{Allow: loomAllow},
		AutoMemoryDirectory: autoMemoryDir,
	}
	for _, name := range HookEvents {
		doc.Hooks[name] = []hookMatcher{{Hooks: []hookCommand{{Type: "command", Command: cmd}}}}
	}
	if briefPath != "" {
		doc.Hooks[EventSubagentStart] = append(doc.Hooks[EventSubagentStart], hookMatcher{
			Matcher: briefMatcher,
			Hooks:   []hookCommand{{Type: "command", Command: briefCommand(briefPath)}},
		})
	}
	if guardCommand != "" {
		doc.Hooks[eventPreToolUse] = append(doc.Hooks[eventPreToolUse], hookMatcher{
			Matcher: guardMatcher,
			Hooks:   []hookCommand{{Type: "command", Command: guardCommand, Timeout: guardTimeout}},
		})
	}
	if memoryCommand != "" {
		doc.Hooks[EventPostToolUse] = append(doc.Hooks[EventPostToolUse], hookMatcher{
			Matcher: memoryMatcher,
			Hooks:   []hookCommand{{Type: "command", Command: memoryCommand, Timeout: memoryHookTimeout, Async: true}},
		})
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep the command's > readable
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("hooks: encode settings: %w", err)
	}
	return buf.Bytes(), nil
}

// Prepare empties dir and writes a fresh settings.json (with
// autoMemoryDir, when set), events folder and launch-id for a new launch,
// returning the launch ID. A non-empty brief is what each subagent of the
// launch but a fork is told at its start: Prepare writes it as the hook
// output briefCommand prints (BriefPath) and registers that command.
// Events from an earlier launch describe agents that no longer exist, so
// nothing is kept. launch-id is written last, so a concurrent scan never
// sees a new ID without its settings.
func Prepare(dir, autoMemoryDir, brief string) (string, error) {
	return PrepareGuarded(dir, autoMemoryDir, brief, "")
}

// PrepareGuarded is Prepare with flow's git guard: a non-empty guardCommand
// is registered as SettingsJSON's PreToolUse entry.
func PrepareGuarded(dir, autoMemoryDir, brief, guardCommand string) (string, error) {
	return PrepareMemory(dir, autoMemoryDir, brief, guardCommand, nil)
}

// PrepareMemory is PrepareGuarded with the memory hook: a non-nil mem is
// registered as an async PostToolUse entry on Write and Edit running
// `loom memory hook` for this launch (MemoryHookCommand). The launch ID is
// minted before the settings are written, since the command names it;
// launch-id is still written last. An Exe or Dir of mem that fails SafePath
// is an error.
func PrepareMemory(dir, autoMemoryDir, brief, guardCommand string, mem *MemoryHook) (string, error) {
	if !SafePath(dir) {
		return "", fmt.Errorf("hooks: hooks folder %q contains a single quote", dir)
	}
	if mem != nil && (!SafePath(mem.Exe) || !SafePath(mem.Dir)) {
		return "", fmt.Errorf("hooks: the memory hook's binary or folder contains a single quote")
	}
	id, err := newLaunchID()
	if err != nil {
		return "", err
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("hooks: clear hooks folder: %w", err)
	}
	if err := os.MkdirAll(EventsDir(dir), 0o700); err != nil {
		return "", fmt.Errorf("hooks: create hooks folder: %w", err)
	}
	briefPath := ""
	if brief != "" {
		briefPath = BriefPath(dir)
		if err := writeBrief(briefPath, brief); err != nil {
			return "", err
		}
	}
	memoryCommand := ""
	if mem != nil {
		memoryCommand = MemoryHookCommand(mem.Exe, id, mem.Dir)
	}
	settings, err := settingsJSON(EventsDir(dir), autoMemoryDir, briefPath, guardCommand, memoryCommand)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(SettingsPath(dir), settings, 0o600); err != nil {
		return "", fmt.Errorf("hooks: write settings: %w", err)
	}
	if err := os.WriteFile(launchIDPath(dir), []byte(id), 0o600); err != nil {
		return "", fmt.Errorf("hooks: write launch-id: %w", err)
	}
	return id, nil
}

// writeBrief writes path as the SubagentStart hook output whose
// additionalContext is brief.
func writeBrief(path, brief string) error {
	type output struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	}
	b, err := json.Marshal(struct {
		HookSpecificOutput output `json:"hookSpecificOutput"`
	}{output{EventSubagentStart, brief}})
	if err != nil {
		return fmt.Errorf("hooks: encode subagent brief: %w", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("hooks: write subagent brief: %w", err)
	}
	return nil
}

func newLaunchID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("hooks: launch id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
