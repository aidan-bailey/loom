package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/sched"
)

// envClaudePID names Claude's own process in the environment of its Bash
// commands. A job's processes inherit it though Claude is no ancestor of
// theirs.
const envClaudePID = "CLAUDE_PID"

// clockTicks is how many of a process's start times (/proc/<pid>/stat) make a
// second: USER_HZ, which is 100 on every architecture loom builds for.
const clockTicks = 100

// maxAncestors bounds the walk to Claude's shell: the processes on the way can
// end while it reads them, and a process ID can be used again.
const maxAncestors = 256

// bashCaller is the Bash command of Claude's this process runs in, read from
// the shell Claude started for it; nil when there is none to be sure of.
func bashCaller() *sched.Caller {
	return callerOf("/proc", os.Getpid(), os.Getenv(envClaudePID))
}

// callerOf is bashCaller for the process self under proc, where claude is
// Claude's process ID as the environment gives it. Claude's shell is the
// ancestor of self that is Claude's direct child, and its script the last of
// its arguments. Anything it doesn't expect on the way gives nil, and so does
// a command longer than the daemon takes.
func callerOf(proc string, self int, claude string) *sched.Caller {
	want, err := strconv.Atoi(claude)
	if err != nil || want < 1 {
		return nil
	}
	pid := self
	for range maxAncestors {
		parent, started, ok := procStat(proc, pid)
		switch {
		case !ok:
			return nil
		case parent != want:
			pid = parent
			continue
		case pid == self:
			return nil // loom in the shell's place: its arguments are loom's own
		}
		command, ok := callerIn(lastArg(proc, pid))
		at, known := wallMS(proc, started)
		if !ok || !known || len(command) > sched.MaxCallerBytes {
			return nil
		}
		return &sched.Caller{Command: command, StartedMS: at}
	}
	return nil
}

// procStat is process pid's parent, and when it started in clockTicks since
// the host did. The process's name, in parentheses, can hold anything, a
// parenthesis included.
func procStat(proc string, pid int) (parent int, started int64, ok bool) {
	b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, 0, false
	}
	nameEnd := bytes.LastIndexByte(b, ')')
	fields := strings.Fields(string(b[nameEnd+1:])) // from the third, the state
	if nameEnd < 0 || len(fields) < 20 {
		return 0, 0, false
	}
	parent, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, false
	}
	started, err = strconv.ParseInt(fields[19], 10, 64)
	return parent, started, err == nil
}

// lastArg is the last argument of process pid, "" when it shows none.
func lastArg(proc string, pid int) string {
	b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return ""
	}
	args := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	return args[len(args)-1]
}

// wallMS is started, in clockTicks since the host did, on the wall clock, in
// Unix milliseconds; false when the host doesn't say how long it has been up, or
// says less than that. Both counts take in the time the host slept. The time is
// fixed here, so nothing the command waits for later moves it.
func wallMS(proc string, started int64) (int64, bool) {
	b, err := os.ReadFile(filepath.Join(proc, "uptime"))
	now := time.Now().UnixMilli()
	if err != nil {
		return 0, false
	}
	up, _, _ := strings.Cut(string(b), " ")
	seconds, err := strconv.ParseFloat(up, 64)
	if err != nil {
		return 0, false
	}
	// Both are whole hundredths of a second, which a float only comes near.
	age := (int64(seconds*clockTicks+0.5) - started) * (1000 / clockTicks)
	return now - age, age >= 0
}

// callerIn is the word after the shell script's own `eval`, unquoted; "" and
// false for a script it can't read to the letter.
//
// Claude runs a Bash command as `<preamble> && eval '<command>' && pwd -P …`.
// The preamble holds evals of its own, and any shell text a SessionStart hook
// wrote to $CLAUDE_ENV_FILE. So the eval is the one that follows an `&&` outside
// any group and has one word, quoted as Claude quotes it, and then Claude's tail
// up to the end of the script (isTail); any other is walked past. A here
// document or a `$'…'` on the way gives none, since the walk doesn't read those
// as a shell does, and so does a script wrapped in one more word
// (CLAUDE_CODE_SHELL_PREFIX).
func callerIn(script string) (string, bool) {
	var groups []byte // the '{' and '(' not yet closed
	closes := func(open byte) {
		if n := len(groups); n > 0 && groups[n-1] == open {
			groups = groups[:n-1]
		}
	}
	afterAnd := false
	for i := 0; i < len(script); {
		switch {
		case isBlank(script[i]):
			i++
			continue
		case script[i] == '#': // a comment, to the end of its line
			n := strings.IndexByte(script[i:], '\n')
			if n < 0 {
				return "", false
			}
			i += n
			continue
		case strings.HasPrefix(script[i:], "<<"):
			return "", false
		case strings.HasPrefix(script[i:], "&&"):
			afterAnd = true
			i += 2
			continue
		case isOperator(script[i]):
			switch script[i] {
			case '(':
				groups = append(groups, '(')
			case ')': // one that closes none ends a case's pattern
				closes('(')
			}
			afterAnd = false
			i++
			continue
		}
		end, ok := wordEnd(script, i)
		if !ok {
			return "", false
		}
		switch script[i:end] {
		case "{":
			groups = append(groups, '{')
		case "}":
			closes('{')
		case "eval":
			if !afterAnd || len(groups) > 0 {
				break
			}
			word, tail, ok := claudeWord(script[end:])
			if ok && isTail(tail) {
				return word, true
			}
		}
		afterAnd = false
		i = end
	}
	return "", false
}

// isBlank reports whether c separates words of a shell script. A newline is
// counted as one: it doesn't end a list after an `&&`, and of what else one
// could end callerIn looks only at comments.
func isBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// isOperator reports whether c, unquoted, ends a word and is none itself.
func isOperator(c byte) bool { return strings.IndexByte("&|;<>()", c) >= 0 }

// wordEnd is the index past the shell word that starts at script[i], false
// when a quote in it is never closed or is a `$'…'`.
func wordEnd(script string, i int) (int, bool) {
	for i < len(script) && !isBlank(script[i]) && !isOperator(script[i]) {
		switch script[i] {
		case '$':
			if strings.HasPrefix(script[i+1:], "'") {
				return 0, false
			}
		case '\'':
			n := strings.IndexByte(script[i+1:], '\'')
			if n < 0 {
				return 0, false
			}
			i += n + 1
		case '"':
			for i++; i < len(script) && script[i] != '"'; i++ {
				if script[i] == '\\' {
					i++
				}
			}
		case '\\':
			i++
		}
		i++
	}
	return i, i <= len(script)
}

// claudeWord is the word that script starts with, after a space, as the shell
// passes it on, and what follows it. It takes only the two ways in which Claude
// writes a command: all of it in single quotes, with each quote of its own as
// '"'"', or as it is when no shell treats a character of it specially.
func claudeWord(script string) (word, rest string, ok bool) {
	const quote = `'"'"'`
	script, ok = strings.CutPrefix(script, " ")
	if !ok {
		return "", "", false
	}
	end, ok := wordEnd(script, 0)
	if !ok {
		return "", "", false
	}
	word, rest = script[:end], script[end:]
	if shellWord(word) == word {
		return word, rest, true
	}
	text := strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(word, "'"), "'"), quote, "'")
	return text, rest, "'"+strings.ReplaceAll(text, "'", quote)+"'" == word
}

// isTail reports whether script is what Claude's own ends with after the
// command: it keeps the directory the command ended in, in a file.
func isTail(script string) bool {
	file, ok := strings.CutPrefix(strings.TrimPrefix(script, " < /dev/null"), " && pwd -P >| ")
	if !ok {
		return false
	}
	end, ok := wordEnd(file, 0)
	return ok && end > 0 && strings.TrimLeft(file[end:], " \t\n") == ""
}
