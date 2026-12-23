package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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
		age := ageMS(proc, started)
		if !ok || age < 0 || len(command) > sched.MaxCallerBytes {
			return nil
		}
		return &sched.Caller{Command: command, AgeMS: age}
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

// ageMS is how long ago started was, in milliseconds; -1 when the host doesn't
// say how long it has been up, or says less than that.
func ageMS(proc string, started int64) int64 {
	b, err := os.ReadFile(filepath.Join(proc, "uptime"))
	if err != nil {
		return -1
	}
	up, _, _ := strings.Cut(string(b), " ")
	seconds, err := strconv.ParseFloat(up, 64)
	if err != nil {
		return -1
	}
	// Both are whole hundredths of a second, which a float only comes near.
	return max(-1, (int64(seconds*clockTicks+0.5)-started)*(1000/clockTicks))
}

// callerIn is the word after the shell script's own `eval`, unquoted; "" and
// false for a script it can't read to the letter.
//
// Claude runs a Bash command as `<preamble> && eval '<command>' && pwd -P …`.
// The preamble holds quoted evals of its own and groups with an `&&` inside,
// so the eval is the first unquoted one that follows an `&&` outside any
// group. A script wrapped in one more word (CLAUDE_CODE_SHELL_PREFIX) has none.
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
			if afterAnd && len(groups) == 0 {
				return wordAt(script, end)
			}
		}
		afterAnd = false
		i = end
	}
	return "", false
}

// isBlank reports whether c separates words of a shell script. A newline is
// counted as one: it doesn't end a list after an `&&`, and callerIn looks at
// nothing else that one could end.
func isBlank(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// isOperator reports whether c, unquoted, ends a word and is none itself.
func isOperator(c byte) bool { return strings.IndexByte("&|;<>()", c) >= 0 }

// wordEnd is the index past the shell word that starts at script[i], false
// when a quote in it is never closed.
func wordEnd(script string, i int) (int, bool) {
	for i < len(script) && !isBlank(script[i]) && !isOperator(script[i]) {
		switch script[i] {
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

// wordAt is the word after the blanks at script[i], as the shell passes it on.
// It is false when there is none, and when the shell would expand anything in
// it or joins two lines: outside quotes it takes only characters no shell
// treats specially.
func wordAt(script string, i int) (string, bool) {
	for i < len(script) && isBlank(script[i]) {
		i++
	}
	end, ok := wordEnd(script, i)
	if !ok || end == i {
		return "", false
	}
	var word strings.Builder
	for i < end {
		c := script[i]
		i++
		switch {
		case c == '\'':
			n := strings.IndexByte(script[i:], '\'')
			word.WriteString(script[i : i+n])
			i += n + 1
		case c == '"':
			for ; script[i] != '"'; i++ {
				switch {
				case script[i] == '$' || script[i] == '`' || strings.HasPrefix(script[i:], "\\\n"):
					return "", false
				case script[i] == '\\' && strings.IndexByte("$`\"\\", script[i+1]) >= 0:
					i++
				}
				word.WriteByte(script[i])
			}
			i++
		case c == '\\' && script[i] != '\n':
			word.WriteByte(script[i])
			i++
		case plainWordRune(rune(c)):
			word.WriteByte(c)
		default:
			return "", false
		}
	}
	return word.String(), true
}
