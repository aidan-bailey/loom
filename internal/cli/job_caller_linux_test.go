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

// callerIn reads the command back to the letter, or not at all.
func TestCallerIn(t *testing.T) {
	plain, tricky := recordedScript(t, "plain"), recordedScript(t, "tricky")
	require.Contains(t, plain, "' < /dev/null && pwd -P")
	require.NotContains(t, tricky, "/dev/null && pwd -P")
	for _, tc := range []struct{ name, script, want string }{
		{"recorded, with < /dev/null after the command", plain, plainCommand},
		{"recorded, with quotes, a here document, blanks at both ends and no < /dev/null", tricky, trickyCommand},
		{"no blanks around the operators", `true&&eval 'ls -l'&&pwd`, "ls -l"},
		{"a case pattern and a subshell before it", `{ case x in 'a'|'b') :;; esac; } && (cd /; ls) && eval 'ls'`, "ls"},
		{"an eval of the group's own after a case pattern", `{ case x in y) :;; esac; true && eval 'no'; } && eval 'ls'`, "ls"},
		{"a new line after the operator", "true &&\n eval 'ls'", "ls"},
		{"no quotes", `true && eval ls && pwd`, "ls"},
		{"double quotes", `true && eval "a \"b\" \$c \d 'e'" && pwd`, `a "b" $c \d 'e'`},
		{"backslashes", `true && eval a\ \$b'c d'"e" && pwd`, "a $bc de"},
	} {
		got, ok := callerIn(tc.script)
		assert.True(t, ok, tc.name)
		assert.Equal(t, tc.want, got, tc.name)
	}

	for name, script := range map[string]string{
		"empty":                                "",
		"the preamble alone":                   recordedPreamble(t, "tricky") + " && pwd -P",
		"the whole script in one more word":    "/opt/audit " + claudeQuoted(plain),
		"no eval":                              "true && ls && pwd",
		"a quoted eval":                        `true && 'eval' 'ls' && pwd`,
		"an eval after no &&":                  `eval 'ls' && pwd`,
		"an eval after a word that follows &&": `true && builtin eval 'ls'`,
		"an eval after a semicolon":            `true; eval 'ls' && pwd`,
		"an eval in a group":                   `true && { true && eval 'ls'; } && pwd`,
		"an eval in a subshell":                `true && ( true && eval 'ls' ) && pwd`,
		"an eval with nothing after it":        `true && eval && pwd`,
		"an eval at the end":                   `true && eval`,
		"an unclosed single quote":             `true && eval 'ls && pwd`,
		"an unclosed double quote":             `true && eval "ls && pwd`,
		"an unclosed quote before it":          `echo "a && eval 'ls'`,
		"a backslash at the end":               `true && eval ls\`,
		"a variable":                           `true && eval $C`,
		"a variable in double quotes":          `true && eval "ls $C"`,
		"a command in double quotes":           "true && eval \"ls `x`\"",
		"a command":                            "true && eval `x`",
		"a line joined to the next":            "true && eval l\\\ns",
		"one joined in double quotes":          "true && eval \"l\\\ns\"",
		"a dollar quote":                       `true && eval $'ls'`,
		"a pattern":                            `true && eval ls*`,
	} {
		got, ok := callerIn(script)
		assert.False(t, ok, name)
		assert.Empty(t, got, name)
	}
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
		script              = "true && eval '" + command + "' < /dev/null && pwd -P"
	)
	// tree is a process of loom's, between ancestors below Claude's shell.
	tree := func(t *testing.T, between int) fakeProc {
		p := newFakeProc(t)
		p.process(claude, 1, "claude", 10, "claude")
		p.process(shell, claude, "zsh", 99816, "/bin/zsh", "-c", script)
		up := shell
		for pid := shell + 1; pid <= shell+between; pid++ {
			p.process(pid, up, "sh", 99900, "sh", "-c", "true && eval 'not this' && pwd")
			up = pid
		}
		p.process(self, up, "loom", 99950, "loom", "job", "submit", "--", "true && eval 'nor this'")
		return p
	}
	found := &sched.Caller{Command: command, AgeMS: 2340} // up 1000.50 s, started at 998.16 s

	for _, between := range []int{0, 1, 9} {
		assert.Equal(t, found, callerOf(tree(t, between).dir, self, "40"), "the shell is %d levels up", between+1)
	}

	t.Run("a name with spaces and parentheses", func(t *testing.T) {
		p := tree(t, 1)
		p.process(shell+1, shell, "a) S 1 (b c", 99900, "x")
		assert.Equal(t, found, callerOf(p.dir, self, "40"))
	})
	for _, pid := range []string{"", "x", "0", "-40", "40 ", "41", "100"} {
		assert.Nil(t, callerOf(tree(t, 1).dir, self, pid), "CLAUDE_PID=%q", pid)
	}
	for name, change := range map[string]func(p fakeProc){
		"loom is Claude's own child": func(p fakeProc) {
			p.process(self, claude, "loom", 99950, "loom", "job", "submit", "--", "true && eval 'nor this'")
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
		p.process(50, 40, "zsh", 100, "zsh", "-c", "true && eval '"+command+"'")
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
// before the command, and `loom` is a program that reaches d (runLoomOn).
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
		dir: dir, preamble: strings.ReplaceAll(preamble, recorded, shellWord(snapshot)),
		env: append(os.Environ(), envLoomOn+"="+d.onSocket(t), envClaudePID+"="+strconv.Itoa(os.Getpid()),
			claudemod.EnvLaunch+"="+launch, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH")),
	}
}

// start starts a shell on command. wait waits for its end and returns what it
// printed before the working directory, which Claude's own `pwd -P` adds.
func (s *claudeShells) start(t *testing.T, command string) (wait func() string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", s.preamble+" && eval "+claudeQuoted(command)+" && pwd -P")
	cmd.Dir, cmd.Env = s.dir, s.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	require.NoError(t, cmd.Start())
	return func() string {
		t.Helper()
		require.NoError(t, cmd.Wait(), "%s%s", &out, &errOut)
		lines := strings.SplitAfter(strings.TrimSuffix(out.String(), "\n"), "\n")
		return strings.Join(lines[:len(lines)-1], "")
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
		// Another agent runs the same command later: only the shell's age says
		// whose this one is, which core takes to within 2 s.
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
		// As above, but the shell's age is read now and sent after the other
		// agent's call began: sent as it was read, it would name that one.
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
