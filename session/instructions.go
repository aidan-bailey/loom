package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/config"
	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/tmux"
)

// A session's instructions are text its creator gives it for its whole
// life: every launch composes them, after loom's own context when the
// workspace has that on, into the one file its --append-system-prompt-file
// names. Claude reads only the last of several such flags, so a session
// with instructions gets the composed file's flag and not loom's own. The
// record holds only that it has them (InstanceData.Instructions); the text
// is a file, never logged and never part of an error.

// MaxInstructionsBytes is the longest a session's instructions may be, in
// bytes: the first prompt's limit.
const MaxInstructionsBytes = 64 << 10

const (
	instructionsDir       = "instructions"
	instructionsExt       = ".md"
	instructionsPromptExt = ".prompt.md"
)

// ValidateInstructions checks a create's instructions: at most
// MaxInstructionsBytes of valid UTF-8 with no NUL. "" is valid (a create
// without them). No error quotes the text.
func ValidateInstructions(text string) error {
	if len(text) > MaxInstructionsBytes {
		return fmt.Errorf("instructions: want at most %d bytes", MaxInstructionsBytes)
	}
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("instructions: want valid UTF-8 text with no NUL")
	}
	return nil
}

// promptFileFlag is Claude's flag naming a file appended to its system
// prompt. Claude reads only the last one on its command line.
const promptFileFlag = "--append-system-prompt-file"

// HasPromptFileFlag reports whether program is a Claude program that names
// a system-prompt file of its own. A create refuses instructions for such a
// program: one of the two files would be dropped without a word.
func HasPromptFileFlag(program string) bool {
	if !IsClaudeProgram(program) {
		return false
	}
	for _, p := range strings.Fields(program)[1:] {
		if p == promptFileFlag || strings.HasPrefix(p, promptFileFlag+"=") {
			return true
		}
	}
	return false
}

// TakesInstructions reports whether a session running program can be given
// instructions: a Claude program that names no system-prompt file of its
// own.
func TakesInstructions(program string) bool {
	return IsClaudeProgram(program) && !HasPromptFileFlag(program)
}

// InstructionsPath is the file holding the instructions of the session
// titled title as its create gave them: one path segment under
// <configDir>/instructions/, named as its hooks folder is.
func InstructionsPath(configDir, title string) string {
	return filepath.Join(configDir, instructionsDir, hooksFolderName(title)+instructionsExt)
}

// InstructionsPromptPath is the file a launch of that session points Claude
// at: loom's context and the instructions, composed anew at every launch.
func InstructionsPromptPath(configDir, title string) string {
	return filepath.Join(configDir, instructionsDir, hooksFolderName(title)+instructionsPromptExt)
}

// HasInstructionsFile reports whether the session titled title has an
// instructions file under configDir.
func HasInstructionsFile(configDir, title string) bool {
	if configDir == "" {
		return false
	}
	info, err := os.Stat(InstructionsPath(configDir, title))
	return err == nil && info.Mode().IsRegular()
}

// WriteInstructions writes text as the instructions of the session titled
// title: 0600 in a 0700 directory, replaced atomically. A refused dir
// (empty, or one holding a single quote, which the launch flag could not
// quote) writes nothing. Errors name the step and the path, never the text.
func WriteInstructions(configDir, title, text string) error {
	if configDir == "" {
		return errors.New("write instructions: no config dir")
	}
	path := InstructionsPath(configDir, title)
	if !hooks.SafePath(InstructionsPromptPath(configDir, title)) {
		return fmt.Errorf("write instructions: %s cannot be quoted in a launch flag", path)
	}
	if err := ensureInstructionsDir(filepath.Dir(path)); err != nil {
		return err
	}
	if err := config.AtomicWriteFile(path, []byte(text), 0o600); err != nil {
		return fmt.Errorf("write instructions: write %s: %w", path, err)
	}
	return nil
}

func ensureInstructionsDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("write instructions: create %s: %w", dir, err)
	}
	// The dir may predate this write, or the umask may have narrowed the mode.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("write instructions: chmod %s: %w", dir, err)
	}
	return nil
}

// HasInstructions reports whether the session has instructions of its own.
func (i *Instance) HasInstructions() bool {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.instructions
}

// SetInstructions records whether the session has instructions of its own.
// Its create sets it once the file is written (WriteInstructions).
func (i *Instance) SetInstructions(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.instructions = on
}

// instructionsProgram is program with the flag of the session's composed
// prompt, and whether the session gets one: it has instructions, a config
// dir and a Claude program. A real launch (launching) composes the file
// first; a reattach runs no program and writes nothing. A program that
// names a prompt file of its own gets loom's flag last, so it wins.
//
// It fails closed. When the instructions cannot be read or the prompt
// written, the prompt file is removed and the flag still names it, so
// Claude refuses to start ("Append system prompt file not found") and the
// session never runs without them; the cause is logged, by path.
func (i *Instance) instructionsProgram(program string, launching bool) (string, bool) {
	if !i.HasInstructions() {
		return "", false
	}
	if i.ConfigDir == "" || !IsClaudeProgram(program) {
		// A create refuses both; only a program changed since reaches here.
		i.getLogger().Error("instructions.not_carried", "claude", IsClaudeProgram(program), "config_dir", i.ConfigDir != "")
		return "", false
	}
	prompt := InstructionsPromptPath(i.ConfigDir, i.Title)
	if launching {
		if err := i.composeInstructions(prompt); err != nil {
			i.getLogger().Error("instructions.compose_failed", "prompt", prompt, "err", err.Error())
			if rmErr := os.Remove(prompt); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				i.getLogger().Error("instructions.stale_prompt_kept", "prompt", prompt, "err", rmErr.Error())
			}
		}
	}
	if HasPromptFileFlag(program) {
		// A create refuses such a program, so it gained the flag since.
		// Claude reads the last file only: loom's goes last, so the
		// session keeps its instructions and the program's own file is the
		// one dropped.
		i.getLogger().Warn("instructions.displaces_program_prompt_file", "prompt", prompt)
		return strings.TrimSpace(program) + " " + promptFileFlag + " '" + prompt + "'", true
	}
	return BuildLoomContextCommand(program, prompt), true
}

// composeInstructions writes prompt: loom's context for this session, when
// its config dir has that on and the file exists, a blank line, then the
// instructions. The errors hold paths only.
func (i *Instance) composeInstructions(prompt string) error {
	text, err := os.ReadFile(InstructionsPath(i.ConfigDir, i.Title))
	if err != nil {
		return fmt.Errorf("read instructions: %w", err)
	}
	var out []byte
	if contextPath, ok := loomContextPath(i.ConfigDir, i.IsWorkspaceTerminal); ok {
		context, err := os.ReadFile(contextPath)
		if err != nil {
			return fmt.Errorf("read loom context: %w", err)
		}
		out = append(append(out, context...), '\n')
	}
	out = append(append(out, text...), '\n')
	if err := ensureInstructionsDir(filepath.Dir(prompt)); err != nil {
		return err
	}
	if err := config.AtomicWriteFile(prompt, out, 0o600); err != nil {
		return fmt.Errorf("write prompt %s: %w", prompt, err)
	}
	return nil
}

// removeInstructions removes the files of a record that has instructions.
// A missing file is not an error; any other failure is logged and the next
// load's sweep retries. Kill calls it last, beside removeMCPConfig and under
// its conditions.
func (i *Instance) removeInstructions() {
	if i.ConfigDir == "" || !i.HasInstructions() {
		return
	}
	for _, path := range []string{InstructionsPath(i.ConfigDir, i.Title), InstructionsPromptPath(i.ConfigDir, i.Title)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.For("session").Debug("instructions.remove_failed", "title", i.Title, "err", err)
		}
	}
}

// RemoveUnstartedInstructions removes the instruction files of an instance
// that never started, or whose start failed, under
// RemoveUnstartedMCPConfig's rule: a started instance keeps them (Kill owns
// them), and so does one whose tmux session is not confirmed Dead.
func (i *Instance) RemoveUnstartedInstructions() {
	if i.isStarted() {
		return
	}
	if ts := i.getTmuxSession(); ts != nil && ts.SessionLiveness() != tmux.LivenessDead {
		return
	}
	i.removeInstructions()
}

// SweepInstructions removes instruction files under configDir that no
// instance claims and whose tmux session is not running, as SweepMCPConfigs
// removes MCP configs.
func SweepInstructions(configDir string, claimedTitles map[string]bool, cmdExec internalexec.Executor) {
	if configDir == "" {
		return
	}
	sweepTitleFiles(filepath.Join(configDir, instructionsDir), []string{instructionsExt, instructionsPromptExt}, claimedTitles, cmdExec, "instructions.sweep_failed")
}
