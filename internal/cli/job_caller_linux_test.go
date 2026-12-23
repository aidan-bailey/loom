package cli

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session/claudemod"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The commands of the recorded scripts, as they were typed.
const (
	plainCommand  = `mkdir -p /tmp/rec; cp /proc/$$/cmdline /tmp/rec/plain; D=/tmp/x; echo loom job submit -d "gate" -- $D/gate.sh`
	trickyCommand = "  mkdir -p /tmp/rec; cp /proc/$$/cmdline /tmp/rec/tricky; " +
		`s() { echo "$@" 'it'\''s' "naïve → ok" \\ $'a\tb' ` + "`echo eval`; }; s 1 && eval 'echo two' # it's a comment\n" +
		"cat <<'EOF'\ndon't \"$X\" && eval 'no'\nEOF\n\n\n"
)

// recordedScript is testdata/claude-shell/name.txt: the last argument of a
// shell that Claude Code 2.1.355 started for a Bash command, with the user's
// paths replaced.
func recordedScript(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "claude-shell", name+".txt"))
	require.NoError(t, err)
	return string(b)
}

// recordedPreamble is what the recorded script name runs before the command,
// up to the `&&` in front of its own eval.
func recordedPreamble(t *testing.T, name string) string {
	t.Helper()
	before, _, ok := strings.Cut(recordedScript(t, name), " && eval '")
	require.True(t, ok)
	require.Contains(t, before, `'eval' 'case `, "today's preamble holds a quoted eval of its own")
	return before
}

// claudeQuoted is command in single quotes, as Claude quotes it for its eval.
func claudeQuoted(command string) string {
	return "'" + strings.ReplaceAll(command, "'", `'"'"'`) + "'"
}

// claudeTail is what Claude's script runs after the command: it keeps the
// directory the command ended in.
const claudeTail = " && pwd -P >| /tmp/claude-0a1b-cwd"

// hooked is a recorded preamble in a session with a SessionStart hook that wrote
// text to $CLAUDE_ENV_FILE: Claude puts it in as it is, after the shell
// snapshot.
func hooked(t *testing.T, preamble, text string) string {
	t.Helper()
	snapshot, rest, ok := strings.Cut(preamble, " || true && ")
	require.True(t, ok)
	return snapshot + " || true && " + text + " && " + rest
}

// callerIn reads the command back to the letter, or not at all.
func TestCallerIn(t *testing.T) {
	plain, tricky := recordedScript(t, "plain"), recordedScript(t, "tricky")
	require.Contains(t, plain, "' < /dev/null && pwd -P")
	require.NotContains(t, tricky, "/dev/null && pwd -P")
	const copied = "loom job submit -- x && eval 'ls' < /dev/null" + claudeTail
	for _, tc := range []struct{ name, script, want string }{
		{"recorded, with < /dev/null after the command", plain, plainCommand},
		{"recorded, with quotes, a here document, blanks at both ends and no < /dev/null", tricky, trickyCommand},
		{"no blanks around the operators before it", `true&&eval 'ls -l'` + claudeTail, "ls -l"},
		{"a case pattern and a subshell before it", `{ case x in 'a'|'b') :;; esac; } && (cd /; ls) && eval 'ls'` + claudeTail, "ls"},
		{"a new line after the operator", "true &&\n eval 'ls'" + claudeTail, "ls"},
		{"a comment after the operator", "true && # it's\n eval 'ls'" + claudeTail, "ls"},
		{"a # inside a word", `echo a#b ${#x} && eval 'ls'` + claudeTail, "ls"},
		{"a word Claude leaves unquoted", `true && eval /tmp/gate.sh < /dev/null` + claudeTail, "/tmp/gate.sh"},
		{"a new line at the end", `true && eval 'ls'` + claudeTail + " \n", "ls"},
		{"a quoted file at the end", `true && eval 'ls' && pwd -P >| '/tmp/a b'`, "ls"},
		{"a command that ends in a copy of the tail", "true && eval " + claudeQuoted(copied) + " < /dev/null" + claudeTail, copied},
	} {
		got, ok := callerIn(tc.script)
		assert.True(t, ok, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}

	for name, script := range map[string]string{
		"empty":                                 "",
		"the preamble alone":                    recordedPreamble(t, "tricky") + claudeTail,
		"the whole script in one more word":     "/opt/audit " + claudeQuoted(plain),
		"no eval":                               "true && ls" + claudeTail,
		"a quoted eval":                         `true && 'eval' 'ls'` + claudeTail,
		"an eval after no &&":                   `eval 'ls'` + claudeTail,
		"an eval after a word that follows &&":  `true && builtin eval 'ls'` + claudeTail,
		"an eval after a semicolon":             `true; eval 'ls'` + claudeTail,
		"an eval in a group":                    `true && { true && eval 'ls'` + claudeTail,
		"an eval in a subshell":                 `true && ( true && eval 'ls'` + claudeTail,
		"one in a group after a case pattern":   `{ case x in y) :;; esac; true && eval 'ls'` + claudeTail,
		"an eval with nothing after it":         `true && eval` + claudeTail,
		"an eval at the end":                    `true && eval`,
		"an unclosed single quote":              `true && eval 'ls` + claudeTail,
		"an unclosed double quote":              `true && eval "ls` + claudeTail,
		"an unclosed quote before it":           `echo "a && eval 'ls'` + claudeTail,
		"a backslash at the end":                `true && eval ls\`,
		"a variable":                            `true && eval $C` + claudeTail,
		"a command":                             "true && eval `x`" + claudeTail,
		"a pattern":                             `true && eval ls*` + claudeTail,
		"a line joined to the next":             "true && eval l\\\ns" + claudeTail,
		"a dollar quote":                        `true && eval $'ls'` + claudeTail,
		"double quotes, which Claude never has": `true && eval "ls"` + claudeTail,
		"a backslash, which it never has":       `true && eval a\ b` + claudeTail,
		"quotes around a part of it":            `true && eval 'ls'-l` + claudeTail,
		"a quote written another way":           `true && eval 'it'\''s'` + claudeTail,
		"an option before it":                   `true && eval -- 'ls'` + claudeTail,
		"two words":                             `true && eval 'ls' 'two'` + claudeTail,
		"a comment to the end of the script":    `true # a && eval 'ls'` + claudeTail,
		"a here document before it":             "cat <<EOF\nx\nEOF\ntrue && eval 'ls'" + claudeTail,
		"a dollar quote before it":              `export A=$'a' && eval 'ls'` + claudeTail,

		"no tail":                       `true && eval 'ls'`,
		"no tail after < /dev/null":     `true && eval 'ls' < /dev/null`,
		"another file read":             `true && eval 'ls' < /dev/zero` + claudeTail,
		"a tail after another operator": `true && eval 'ls'; pwd -P >| /tmp/c`,
		"a tail cut short":              `true && eval 'ls' && pwd -P`,
		"a tail with no file":           `true && eval 'ls' && pwd -P >| `,
		"a tail cut in a quoted file":   `true && eval 'ls' && pwd -P >| '/tmp`,
		"one cut in double quotes":      `true && eval 'ls' && pwd -P >| "/tmp`,
		"another word after the tail":   `true && eval 'ls'` + claudeTail + " x",
		"a command after the tail":      `true && eval 'ls'` + claudeTail + "; ls",
		"a line after the tail":         `true && eval 'ls'` + claudeTail + "\nls",
	} {
		got, ok := callerIn(script)
		assert.False(t, ok, name)
		assert.Empty(t, got, name)
	}
}

// A hook's text is any shell text, with an eval, a comment or a quote of its
// own. callerIn finds Claude's eval behind it, or none: a wrong text would hide
// the call from the daemon, or be another agent's command.
func TestCallerIn_BehindAHooksText(t *testing.T) {
	const (
		command  = "loom job submit -- ls"
		withEval = `cd x && eval "ls"; loom job submit -- y`
	)
	for _, tc := range []struct{ name, text, command, want string }{
		{"an eval", `eval 'export FOO=1'`, command, command},
		{"an eval after a test", `[ -d /x ] && eval 'ulimit -n 4096'`, command, command},
		{"an eval in a comment", "# was: true && eval 'old'\nexport A=1", command, command},
		{"an apostrophe in a comment", "# don't touch\nexport A=1", withEval, withEval},
		{"an apostrophe in a comment at a line's end", "export A=1 # don't touch\nexport B=1", withEval, withEval},
		{"direnv", `eval "$(direnv export bash)"`, command, command},
		{"nvm", `export NVM_DIR="$([ -z "${XDG-}" ] && printf %s "${HOME}/.nvm")" && [ -s "$NVM_DIR/nvm.sh" ] && \. "$NVM_DIR/nvm.sh"`, withEval, withEval},
		{"a dollar quote", `export A=$'it\'s'; export B=1`, withEval, ""},
		{"a here document", "cat > /tmp/x <<EOF\nit's\nEOF\nexport A=1", withEval, ""},
		{"a comment that takes in the rest of the line", "# export A=1", command, ""},
	} {
		got, ok := callerIn(hooked(t, recordedPreamble(t, "plain"), tc.text) + " && eval " + claudeQuoted(tc.command) + " < /dev/null" + claudeTail)
		assert.Equal(t, tc.want != "", ok, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}

	// The walk doesn't know a quote nested in "$(…)" and reads the rest inside
	// out: Claude's quotes close where they open, and an eval of the command's
	// own stands before Claude's tail. It isn't quoted as Claude quotes.
	got, ok := callerIn(`true && export A="$(echo "it's")" && echo 'x' && eval ` + claudeQuoted(`cd x && eval it\'s`) + claudeTail)
	assert.False(t, ok)
	assert.Empty(t, got)
}

// fakeProc is a /proc of made-up processes, on a host that has been up for
// 1000.5 s.
type fakeProc struct {
	t   *testing.T
	dir string
}

func newFakeProc(t *testing.T) fakeProc {
	p := fakeProc{t: t, dir: t.TempDir()}
	p.write("uptime", "1000.50 7000.12\n")
	return p
}

func (p fakeProc) write(name, text string) {
	p.t.Helper()
	path := filepath.Join(p.dir, name)
	require.NoError(p.t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(p.t, os.WriteFile(path, []byte(text), 0o600))
}

// process adds pid, a child of parent named name, that started start
// hundredths of a second after the host and runs argv.
func (p fakeProc) process(pid, parent int, name string, start int, argv ...string) {
	p.t.Helper()
	p.write(fmt.Sprintf("%d/stat", pid), fmt.Sprintf("%d (%s) S %d 50 50 0 -1 4194304 411 1473 0 0 1 2 3 4 20 0 1 0 %d 12473536 9834\n", pid, name, parent, start))
	p.write(fmt.Sprintf("%d/cmdline", pid), strings.Join(argv, "\x00")+"\x00")
}

// The Bash command is that of Claude's own child among this process's
// ancestors, however far up, and there is none unless everything on the way
// reads as expected: a wrong text would be worse than none.
func TestCallerOf(t *testing.T) {
	const (
		self, shell, claude = 100, 50, 40
		command             = "D=/x; loom job submit -- $D/gate.sh"
		script              = "true && eval '" + command + "' < /dev/null" + claudeTail
	)
	// tree is a process of loom's, between ancestors below Claude's shell.
	tree := func(t *testing.T, between int) fakeProc {
		p := newFakeProc(t)
		p.process(claude, 1, "claude", 10, "claude")
		p.process(shell, claude, "zsh", 99816, "/bin/zsh", "-c", script)
		up := shell
		for pid := shell + 1; pid <= shell+between; pid++ {
			p.process(pid, up, "sh", 99900, "sh", "-c", "true && eval 'not this'"+claudeTail)
			up = pid
		}
		p.process(self, up, "loom", 99950, "loom", "job", "submit", "--", "true && eval 'nor this'"+claudeTail)
		return p
	}
	// found asserts that callerOf reads the command from p, and the shell's
	// start on the wall clock: the host has been up 1000.50 s, the time it
	// slept included, and the shell started at 998.16 s of that.
	found := func(t *testing.T, p fakeProc, msg string) {
		t.Helper()
		before := time.Now().UnixMilli()
		got := callerOf(p.dir, self, "40")
		after := time.Now().UnixMilli()
		require.NotNil(t, got, msg)
		assert.Equal(t, command, got.Command, msg)
		assert.GreaterOrEqual(t, got.StartedMS, before-2340, msg)
		assert.LessOrEqual(t, got.StartedMS, after-2340, msg)
	}

	for _, between := range []int{0, 1, 9} {
		found(t, tree(t, between), fmt.Sprintf("the shell is %d levels up", between+1))
	}

	t.Run("a name with spaces and parentheses", func(t *testing.T) {
		p := tree(t, 1)
		p.process(shell+1, shell, "a) S 1 (b c", 99900, "x")
		found(t, p, "")
	})
	for _, pid := range []string{"", "x", "0", "-40", "40 ", "41", "100"} {
		assert.Nil(t, callerOf(tree(t, 1).dir, self, pid), "CLAUDE_PID=%q", pid)
	}
	for name, change := range map[string]func(p fakeProc){
		"loom is Claude's own child": func(p fakeProc) {
			p.process(self, claude, "loom", 99950, "loom", "job", "submit", "--", "true && eval 'nor this'"+claudeTail)
		},
		"an ancestor that has gone": func(p fakeProc) { require.NoError(p.t, os.RemoveAll(filepath.Join(p.dir, "51"))) },
		"a loop":                    func(p fakeProc) { p.process(shell+1, self, "sh", 99900, "sh") },
		"a stat cut short":          func(p fakeProc) { p.write("50/stat", "50 (zsh) S 40 50") },
		"a stat with no name":       func(p fakeProc) { p.write("51/stat", "51 S 50") },
		"a start that is no number": func(p fakeProc) {
			p.write("50/stat", "50 (zsh) S 40"+strings.Repeat(" x", 20))
		},
		"a shell that shows no arguments": func(p fakeProc) { p.write("50/cmdline", "") },
		"another script":                  func(p fakeProc) { p.process(shell, claude, "zsh", 99816, "zsh", "-c", "ls") },
		"no uptime":                       func(p fakeProc) { p.write("uptime", "") },
		"an uptime before the start":      func(p fakeProc) { p.write("uptime", "998.15 1.0") },
	} {
		p := tree(t, 1)
		change(p)
		assert.Nil(t, callerOf(p.dir, self, "40"), name)
	}
}

// The daemon refuses a submission whose caller's command is over
// sched.MaxCallerBytes, so a longer one is left out: the job goes in without.
func TestCallerOf_LeavesOutACommandTheDaemonWouldRefuse(t *testing.T) {
	for _, over := range []int{0, 1} {
		command := strings.Repeat("c", sched.MaxCallerBytes+over)
		p := newFakeProc(t)
		p.process(50, 40, "zsh", 100, "zsh", "-c", "true && eval '"+command+"'"+claudeTail)
		p.process(100, 50, "loom", 200, "loom")

		caller := callerOf(p.dir, 100, "40")

		sub := sched.Submit{Argv: []string{"true"}, Cwd: "/", Description: "x", Caller: caller}
		assert.NoError(t, sub.Validate())
		if over > 0 {
			assert.Nil(t, caller)
			continue
		}
		require.NotNil(t, caller)
		assert.Equal(t, command, caller.Command)
	}
}

// claudeShells starts shells as Claude starts one for a Bash call: this
// process is their parent and CLAUDE_PID, today's recorded preamble comes
// before the command, with a hook's text in it, and `loom` is a program that
// reaches d (runLoomOn).
type claudeShells struct {
	preamble string
	dir      string
	env      []string
}

func newClaudeShells(t *testing.T, d *testDaemon, launch string) *claudeShells {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	// A POSIX shell ends when it sources a file that isn't there.
	snapshot, bin := filepath.Join(dir, "snapshot.sh"), filepath.Join(dir, "bin")
	require.NoError(t, os.WriteFile(snapshot, nil, 0o600))
	require.NoError(t, os.Mkdir(bin, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "loom"), []byte("#!/bin/sh\nexec "+shellWord(exe)+` "$@"`+"\n"), 0o700))
	const recorded = "/home/user/.claude/shell-snapshots/snapshot-zsh-0a1b2c3d4e5f.sh"
	preamble := recordedPreamble(t, "tricky")
	require.Contains(t, preamble, recorded)
	return &claudeShells{
		dir: dir, preamble: hooked(t, strings.ReplaceAll(preamble, recorded, shellWord(snapshot)),
			"# don't mind this hook\ntrue && eval 'export HOOKED=1'"),
		env: append(os.Environ(), envLoomOn+"="+d.onSocket(t), envClaudePID+"="+strconv.Itoa(os.Getpid()),
			claudemod.EnvLaunch+"="+launch, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH")),
	}
}

// start starts a shell on command. wait waits for its end and returns what it
// printed.
func (s *claudeShells) start(t *testing.T, command string) (wait func() string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", s.preamble+" && eval "+claudeQuoted(command)+" && pwd -P >| "+shellWord(filepath.Join(s.dir, "cwd")))
	cmd.Dir, cmd.Env = s.dir, s.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	require.NoError(t, cmd.Start())
	return func() string {
		t.Helper()
		require.NoError(t, cmd.Wait(), "%s%s", &out, &errOut)
		return out.String()
	}
}

// onSocket serves d on a Unix socket too, until the test ends, and returns its
// path.
func (d *testDaemon) onSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt") // a test's TempDir can be too long for a socket
	require.NoError(t, err)
	path := filepath.Join(dir, "s")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() {
		l.Close()
		_ = os.RemoveAll(dir)
	})
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			d.srv.Serve(c)
		}
	}()
	return path
}

// submittedJob is the job a submit's output starts with.
var submittedJob = regexp.MustCompile(`(?m)^job (\d+) (?:started|queued|done)`)

// The daemon learns which agent submitted a job from the Bash command itself:
// the real command, in a shell started as Claude starts one, against a daemon
// that was told of two agents' calls. Without this test the command could stop
// finding its shell and every other test would pass.
func TestJobSubmit_TheResultGoesToTheAgentWhoseBashCommandItWas(t *testing.T) {
	d, launch := modSessionWith(t, core.ModHello{Mod: 1, Agents: true})
	shells := newClaudeShells(t, d, launch)
	const (
		a, b   = "a1a1a1a1a1a1a1a1a", "b2b2b2b2b2b2b2b2b"
		submit = "loom job submit -d gate --cpus 1 --mem 1 -- "
	)
	calls := 0
	reported := func(t *testing.T, agent, command string) (ended func()) {
		t.Helper()
		_, _, err := d.loop.ModInbox(launch, "") // the daemon takes a mod that doesn't poll for gone
		require.NoError(t, err)
		calls++
		call := core.ModCall{ID: fmt.Sprintf("toolu_%d", calls), Agent: agent, Command: command}
		require.NoError(t, d.loop.ModCall(launch, "", call, false))
		return func() { require.NoError(t, d.loop.ModCall(launch, "", call, true)) }
	}
	// submittedBy asserts whose the jobs are that a shell's output names, want
	// of them, and that its last line says so.
	submittedBy := func(t *testing.T, agent, out string, want int) {
		t.Helper()
		ids := submittedJob.FindAllStringSubmatch(out, -1)
		require.Len(t, ids, want, "%s", out)
		id := sched.JobID(0)
		for _, m := range ids {
			n, err := parseJobID(m[1])
			require.NoError(t, err)
			id = n
			assert.Equal(t, agent, d.job(id).Agent, "%s", out)
		}
		last := fmt.Sprintf("job %d's result comes to this session's main conversation: loom can't tell which agent submitted it, "+
			"so a subagent follows it with loom job wait %d --for 170\n", id, id)
		if agent != "" {
			last = fmt.Sprintf("job %d's result comes back to this subagent (%s): stay in your turn until then, with loom job wait %d --for 170\n",
				id, agent[:7], id)
		}
		assert.True(t, strings.HasSuffix(out, last), "%s", out)
	}

	// The other agent's call holds what the shell makes of each command, which
	// is all that a comparison of the arguments could go by.
	for _, tc := range []struct {
		name, command, others string
		jobs                  int
	}{
		{"a variable in the arguments", "D=/tmp/x; " + submit + `echo "$D/gate"`, submit + "echo /tmp/x/gate", 1},
		{"a function that submits twice", `s() { ` + submit + `"$@"; }; s echo one; s echo two`, submit + "echo one; " + submit + "echo two", 2},
		{"a here document", "cat > notes <<'EOF'\nit's the \"$plan\"\nEOF\n" + submit + "cat notes\n\n", submit + "cat notes", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endA, endB := reported(t, a, tc.command), reported(t, b, tc.others)
			submittedBy(t, a, shells.start(t, tc.command)(), tc.jobs)
			submittedBy(t, b, shells.start(t, tc.others)(), tc.jobs)
			endA()
			endB()
		})
	}
	t.Run("a command that nobody reported", func(t *testing.T) {
		end := reported(t, a, submit+"echo three")
		submittedBy(t, "", shells.start(t, "true; "+submit+"echo three")(), 1)
		end()
	})
	t.Run("a call in the background, whose report ended as it began", func(t *testing.T) {
		command := "until [ -e go ]; do sleep 0.05; done; " + submit + "echo four"
		end := reported(t, a, command)
		wait := shells.start(t, command)
		end()
		// Another agent runs the same command later: only the shell's start
		// says whose this one is, which core takes to within 2 s.
		time.Sleep(3 * time.Second)
		end = reported(t, b, command)
		require.NoError(t, os.WriteFile(filepath.Join(shells.dir, "go"), nil, 0o600))
		submittedBy(t, a, wait(), 1)
		submittedBy(t, b, shells.start(t, command)(), 1)
		end()
	})
	t.Run("a join that takes a while", func(t *testing.T) {
		t.Setenv(envLoomJoinsAfter, "3500ms")
		slow := newClaudeShells(t, d, launch)
		verbs := []string{"submit", "run"}
		command := func(verb string) string {
			return "loom job " + verb + " -d slow-" + verb + " --cpus 1 --mem 1 -- echo " + verb
		}
		var waits []func() string
		for _, verb := range verbs {
			end := reported(t, a, command(verb))
			waits = append(waits, slow.start(t, command(verb)))
			end()
		}
		// As above, but the shell's start is read now and sent after the other
		// agent's call began, which a start counted from then would name.
		time.Sleep(3 * time.Second)
		for _, verb := range verbs {
			defer reported(t, b, command(verb))()
		}
		for _, wait := range waits {
			wait()
		}
		agents := map[string]string{}
		for _, j := range d.jobs() {
			agents[j.Description] = j.Agent
		}
		for _, verb := range verbs {
			assert.Equal(t, a, agents["slow-"+verb], verb)
		}
	})
}
