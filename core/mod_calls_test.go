package core

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// callModel is a queue model holding a started Claude session on launch L1
// whose mod (poller "p") said hello and can send to subagents.
func callModel(t *testing.T) *Model {
	t.Helper()
	withMod(t)
	m := wqModel(t)
	modInst(t, m, "owner")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "p", Agents: true}))
	return m
}

// wallNow is a report's time as Loop.ModCall takes it.
func wallNow() time.Time { return time.Now().Round(0) }

// reportCall has L1's mod report c starting.
func reportCall(t *testing.T, m *Model, c ModCall) {
	t.Helper()
	require.NoError(t, m.ModCall("L1", "p", c, false, wallNow()))
}

// submitFromL1 submits argv from launch L1 and returns the job's agent.
func submitFromL1(t *testing.T, m *Model, argv ...string) string {
	t.Helper()
	sub := wqJob(t, argv...)
	sub.Launch = "L1"
	id, _, err := m.submitJob(sub)
	require.NoError(t, err)
	return wqRecord(t, m, id).Agent
}

// A submit takes its agent from the one reported call that holds its whole
// argv, and from nothing else (subagent job results spec §5.2): no call, two
// calls, a call missing an argument, and the main loop's own call all leave
// the job the session's.
func TestSubmit_TakesItsAgentFromTheOneCallThatMadeIt(t *testing.T) {
	exit0 := "loom job submit -d x -- sh -c 'exit 0'"
	cases := []struct {
		name  string
		calls []ModCall
		want  string
	}{
		{"one subagent call", []ModCall{{ID: "c1", Agent: "a1", Command: exit0}}, "a1"},
		{"the main loop's call", []ModCall{{ID: "c1", Command: exit0}}, ""},
		{"no call", nil, ""},
		{"two calls could have made it", []ModCall{{ID: "c1", Agent: "a1", Command: exit0}, {ID: "c2", Agent: "a2", Command: exit0}}, ""},
		{"only one holds the argv", []ModCall{{ID: "c1", Agent: "a1", Command: "loom job run -- cargo test"}, {ID: "c2", Agent: "a2", Command: exit0}}, "a2"},
		{"an argument missing", []ModCall{{ID: "c1", Agent: "a1", Command: "loom job submit -- sh -c 'exit 1'"}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := callModel(t)
			for _, call := range c.calls {
				reportCall(t, m, call)
			}
			assert.Equal(t, c.want, submitFromL1(t, m, "sh", "-c", "exit 0"))
		})
	}
}

// job2371 is the Bash command a subagent ran on 2026-11-08 to submit job 2371
// (feedback thread 15): its argv's third element holds a single quote that
// the command spells '"'"'.
const job2371 = `cd /tb/Source/DilettanteTrading/prader-rs/.loom/worktrees/aidanb/agents-for-prader-app_18e515dc992a24b8; git status --short | head; free -g | sed -n 2p; loom job submit -d "playwright e2e web project" --lock port:4310 -- sh -c 'cd prader-app && env CARGO_INCREMENTAL=0 direnv exec . sh -c '"'"'PRADER_E2E_CHROMIUM="$(command -v chromium)" pnpm exec playwright test --project=web --reporter=line 2>&1 | tail -80'"'"''`

// The shell removes quotes before loom sees a submit's argv, so an argument
// quoted inside a quoted one reads differently in the call's command: an
// element matches the command as written or as the shell unquotes it. Here
// documents and comments, where the shell removes no quotes, don't throw the
// unquoting off, and what it can't read ($'…') still matches as written.
func TestSubmit_MatchesAnArgumentTheShellUnquoted(t *testing.T) {
	hi := []string{"sh", "-c", "echo 'hi'"}
	nested := `loom job submit -- sh -c 'echo '"'"'hi'"'"''`
	cases := []struct {
		name    string
		command string
		argv    []string
		want    string
	}{
		{"job 2371", job2371, []string{"sh", "-c", `cd prader-app && env CARGO_INCREMENTAL=0 direnv exec . sh -c 'PRADER_E2E_CHROMIUM="$(command -v chromium)" pnpm exec playwright test --project=web --reporter=line 2>&1 | tail -80'`}, "a1"},
		{"a quote escaped between single quotes", `loom job submit -- sh -c 'echo '\''hi'\'''`, hi, "a1"},
		{"escapes inside double quotes", `loom job submit -- sh -c "printf \"%s\n\" \$HOME"`, []string{"sh", "-c", `printf "%s\n" $HOME`}, "a1"},
		{"backslashes outside quotes", `loom job submit -- echo a\ b\'c`, []string{"echo", "a b'c"}, "a1"},
		{"a here document's apostrophe before the submit", "cat <<'EOF'\nit's done\nEOF\n" + nested, hi, "a1"},
		{"a tab-indented here document's apostrophe", "cat <<-EOF\n\tit's done\n\tEOF\n" + nested, hi, "a1"},
		{"a here string is no here document", "cat <<< 'x'\n" + nested, hi, "a1"},
		{"a comment's apostrophe before the submit", "# don't wait\n" + nested, hi, "a1"},
		{"a word holding # is no comment", "echo a#'b\nc'\n" + nested, hi, "a1"},
		{"what the unquoting can't read, as written", `echo $'it\'s'; loom job submit -- sh -c "echo 'hi'"`, hi, "a1"},
		{"the quoted argument differs", `loom job submit -- sh -c 'echo '\''ho'\'''`, hi, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := callModel(t)
			reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: c.command})
			assert.Equal(t, c.want, submitFromL1(t, m, c.argv...))
		})
	}
}

// A call accounts for as many submits as its command runs, and no more: a
// third submit of the same command came from somewhere loom can't see.
func TestSubmit_ACallAccountsForAsManySubmitsAsItRuns(t *testing.T) {
	m := callModel(t)
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: "loom job submit -- true && loom job submit -- true"})
	got := []string{submitFromL1(t, m, "true"), submitFromL1(t, m, "true"), submitFromL1(t, m, "true")}
	assert.Equal(t, []string{"a1", "a1", ""}, got)
}

// The job view carries the agent the record holds.
func TestSubmit_TheJobViewCarriesTheAgent(t *testing.T) {
	m := callModel(t)
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1b2c3d4e5f6", Command: "loom job submit -- true"})
	submitFromL1(t, m, "true")
	q := m.Queue()
	require.Len(t, q.Jobs, 1)
	assert.Equal(t, "a1b2c3d4e5f6", q.Jobs[0].Agent)
	assert.Equal(t, "a1b2c3d", ShortAgent(q.Jobs[0].Agent))
}

func TestModCall_AnEndedCallMatchesNothing(t *testing.T) {
	m := callModel(t)
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: "loom job submit -- true"})
	require.NoError(t, m.ModCall("L1", "p", ModCall{ID: "c1"}, true, wallNow()))
	assert.Equal(t, "", submitFromL1(t, m, "true"))
}

// A command that runs no submit is not kept: `loom job list` submits nothing,
// so it takes no room under the cap from a call that does, and can't take a
// submit that a script made.
func TestModCall_ACommandThatSubmitsNothingIsNotKept(t *testing.T) {
	m := callModel(t)
	reportCall(t, m, ModCall{ID: "c0", Agent: "a0", Command: "loom job submit -- true"})
	for i := range maxModCalls {
		reportCall(t, m, ModCall{ID: fmt.Sprint(i), Agent: "a1", Command: "loom job list && true"})
	}
	assert.Equal(t, "a0", submitFromL1(t, m, "true"), "the calls that submit nothing left the one that does")
	assert.Equal(t, "", submitFromL1(t, m, "true"), "and take no submit themselves")
}

func TestModCall_ARetriedReportChangesNothing(t *testing.T) {
	m := callModel(t)
	c := ModCall{ID: "c1", Agent: "a1", Command: "loom job submit -- true"}
	reportCall(t, m, c)
	assert.Equal(t, "a1", submitFromL1(t, m, "true"))
	reportCall(t, m, c) // the same report again: its use stays spent
	assert.Equal(t, "", submitFromL1(t, m, "true"))
}

func TestModCall_TheCapDropsTheOldest(t *testing.T) {
	m := callModel(t)
	for i := range maxModCalls + 1 {
		reportCall(t, m, ModCall{ID: fmt.Sprint(i), Agent: fmt.Sprintf("a%d", i), Command: fmt.Sprintf("loom job submit -- echo n%03d", i)})
	}
	assert.Equal(t, "", submitFromL1(t, m, "echo", "n000"), "the oldest was dropped")
	assert.Equal(t, fmt.Sprintf("a%d", maxModCalls), submitFromL1(t, m, "echo", fmt.Sprintf("n%03d", maxModCalls)))
}

func TestModCall_AnEndedLinkForgetsItsCalls(t *testing.T) {
	m := callModel(t)
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: "loom job submit -- true"})
	inst := m.instByLaunch("L1")
	m.endLink(inst, m.mods[inst], "the session stopped")
	assert.Equal(t, "", submitFromL1(t, m, "true"))
}

func TestModCall_RefusesAnUnknownLaunchAndASupersededPoller(t *testing.T) {
	m := callModel(t)
	c := ModCall{ID: "c1", Agent: "a1", Command: "loom job submit -- true"}
	assert.ErrorIs(t, m.ModCall("L9", "p", c, false, wallNow()), ErrModUnknownLaunch)
	assert.ErrorIs(t, m.ModCall("L1", "old", c, false, wallNow()), ErrModSuperseded)
	assert.Equal(t, "", submitFromL1(t, m, "true"), "a refused report records nothing")
}

// ranCall is a call L1's mod reported: begun and ended so long before now,
// and still in flight when ended is 0.
type ranCall struct {
	ModCall
	began, ended time.Duration
}

// reportRan has L1's mod report c, and its end when it has one, and puts both
// at their times before now.
func reportRan(t *testing.T, m *Model, now time.Time, c ranCall) {
	t.Helper()
	reportCall(t, m, c.ModCall)
	if c.ended > 0 {
		require.NoError(t, m.ModCall("L1", "p", c.ModCall, true, wallNow()))
	}
	calls := m.mods[m.instByLaunch("L1")].calls
	require.NotEmpty(t, calls)
	call := calls[len(calls)-1]
	require.Equal(t, c.ID, call.ID, "the call is kept, ended or not")
	call.began = now.Add(-c.began)
	if c.ended > 0 {
		call.ended = now.Add(-c.ended)
	}
}

// submitRouted sends sub through the request, asking for a message, and
// returns the job's record and the Reply's route.
func submitRouted(t *testing.T, m *Model, sub sched.Submit) (sched.Record, JobRoute) {
	t.Helper()
	sub.Notify = true
	m.SubmitJob(sub, 77)
	r := requestReply(t, m, 77)
	require.NoError(t, r.Err)
	return wqRecord(t, m, r.Job), r.Route
}

// calledJob is a submission of argv from L1, by a Bash command text whose
// shell started age ago ("" for a CLI that found no such shell).
func calledJob(t *testing.T, text string, age time.Duration, argv ...string) sched.Submit {
	t.Helper()
	sub := wqJob(t, argv...)
	sub.Launch = "L1"
	if text != "" {
		sub.Caller = &sched.Caller{Command: text, StartedMS: time.Now().Add(-age).UnixMilli()}
	}
	return sub
}

// A submission that says which Bash command it came from belongs to the agent
// whose call had that text, and says where its result goes: an argument the
// shell expanded doesn't matter, and a text that is nobody's, or several
// agents', is never guessed at (ADEVT-1924).
func TestSubmit_TakesItsAgentFromTheCallWithItsText(t *testing.T) {
	const text = "D=/bin; loom job submit -d gate -- $D/true"
	call := func(id, agent, command string) ranCall {
		return ranCall{ModCall: ModCall{ID: id, Agent: agent, Command: command}, began: 20 * time.Second}
	}
	first, second := call("c1", "a1", text), call("c2", "a2", text)
	first.began, first.ended = time.Minute, 40*time.Second
	cases := []struct {
		name  string
		calls []ranCall
		text  string
		age   time.Duration
		agent string
		route JobRoute
	}{
		{"an argument the shell expanded", []ranCall{call("c1", "a1", text)}, text, 10 * time.Second, "a1", RouteAgent},
		{"the main conversation's call", []ranCall{call("c1", "", text)}, text, 10 * time.Second, "", RouteMain},
		{"two calls of one agent", []ranCall{call("c1", "a1", text), call("c2", "a1", text)}, text, 10 * time.Second, "a1", RouteAgent},
		{"two agents' calls at once", []ranCall{call("c1", "a1", text), call("c2", "a2", text)}, text, 10 * time.Second, "", RouteUnknown},
		{"an agent's and the main conversation's at once", []ranCall{call("c1", "a1", text), call("c2", "", text)}, text, 10 * time.Second, "", RouteUnknown},
		{"one after the other, by the first's shell", []ranCall{first, second}, text, 50 * time.Second, "a1", RouteAgent},
		{"one after the other, by the second's shell", []ranCall{first, second}, text, 10 * time.Second, "a2", RouteAgent},
		{"no call's text, though a call holds the argv", []ranCall{call("c1", "a1", "loom job submit -- /bin/true")}, text, 10 * time.Second, "", RouteUnknown},
		{"no call at all", nil, text, 10 * time.Second, "", RouteUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := callModel(t)
			now := time.Now()
			for _, call := range c.calls {
				reportRan(t, m, now, call)
			}
			rec, route := submitRouted(t, m, calledJob(t, c.text, c.age, "/bin/true"))
			assert.Equal(t, c.agent, rec.Agent)
			assert.Equal(t, c.route, route)
			assert.True(t, rec.Notify)
			assert.Equal(t, sched.NoticeNone, rec.Notice)
		})
	}
}

// How many jobs a call submits doesn't matter when its text says whose they
// are: a shell function's three are all the agent's, and spend nothing of what
// a submission without a text is matched by.
func TestSubmit_ATextSpendsNoUseOfItsCall(t *testing.T) {
	m := callModel(t)
	text := "s() { loom job submit -d $1 -- true; }; s a; s b; s c"
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: text})
	for range 3 {
		rec, route := submitRouted(t, m, calledJob(t, text, 0, "true"))
		assert.Equal(t, "a1", rec.Agent)
		assert.Equal(t, RouteAgent, route)
	}
	assert.Equal(t, "a1", submitFromL1(t, m, "true"), "the call's one use is left")
}

// A call counts for a shell that started while it ran, with 2 s to spare on
// either side, and for an hour after it ended.
func TestSubmitter_ACallCountsForAShellThatStartedWhileItRan(t *testing.T) {
	const text = "loom job run -- true"
	now := time.Now().Truncate(time.Millisecond) // a shell's start has no finer part
	cases := []struct {
		name         string
		began, ended time.Duration // before now
		age          time.Duration // the shell's
		want         bool
	}{
		{"while it ran", 100 * time.Second, 90 * time.Second, 95 * time.Second, true},
		{"2 s after its end", 100 * time.Second, 90 * time.Second, 88 * time.Second, true},
		{"3 s after its end", 100 * time.Second, 90 * time.Second, 87 * time.Second, false},
		{"2 s before it began", 100 * time.Second, 90 * time.Second, 102 * time.Second, true},
		{"3 s before it began", 100 * time.Second, 90 * time.Second, 103 * time.Second, false},
		{"long after its start, in flight", 100 * time.Second, 0, 0, true},
		{"3 s before it began, in flight", 100 * time.Second, 0, 103 * time.Second, false},
		{"ended just under an hour ago", time.Hour + 9*time.Second, time.Hour - time.Second, time.Hour + 5*time.Second, true},
		{"ended over an hour ago", time.Hour + 9*time.Second, time.Hour + time.Second, time.Hour + 5*time.Second, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := callModel(t)
			reportRan(t, m, now, ranCall{ModCall{ID: "c1", Agent: "a1", Command: text}, c.began, c.ended})

			sub := calledJob(t, text, 0, "true")
			sub.Caller.StartedMS = now.Add(-c.age).UnixMilli()

			agent, route, spend := m.submitter("L1", sub, now)

			assert.Nil(t, spend)
			if c.want {
				assert.Equal(t, "a1", agent)
				assert.Equal(t, RouteAgent, route)
			} else {
				assert.Empty(t, agent)
				assert.Equal(t, RouteUnknown, route)
			}
		})
	}
}

// However long a submission waited for the model's loop, it is matched by when
// its shell started. A background call has ended by then: another agent's with
// the same text, still in flight, must not become the only one that fits.
func TestSubmitter_AWaitForTheLoopChangesNothing(t *testing.T) {
	const text = "loom job submit -d gate -- true"
	background := ranCall{ModCall{ID: "c1", Agent: "a1", Command: text}, 350 * time.Millisecond, 250 * time.Millisecond}
	inFlight := ranCall{ModCall{ID: "c2", Agent: "a2", Command: text}, time.Minute, 0}
	for _, c := range []struct {
		name  string
		calls []ranCall
		agent string
		route JobRoute
	}{
		{"another agent's equal call in flight", []ranCall{inFlight, background}, "", RouteUnknown},
		{"no other call", []ranCall{background}, "a1", RouteAgent},
	} {
		for _, late := range []time.Duration{0, 3 * time.Second} {
			t.Run(fmt.Sprintf("%s, %s late", c.name, late), func(t *testing.T) {
				m := callModel(t)
				now := time.Now()
				for _, call := range c.calls {
					reportRan(t, m, now, call)
				}
				sub := calledJob(t, text, 300*time.Millisecond, "true")

				agent, route, _ := m.submitter("L1", sub, now.Add(late))

				assert.Equal(t, c.agent, agent)
				assert.Equal(t, c.route, route)
			})
		}
	}
}

// A report that waits for the loop keeps the time it came, for a call's start
// and for its end.
func TestLoopModCall_AReportsTimeIsWhenItCame(t *testing.T) {
	l := StartForTest(callModel(t))
	t.Cleanup(l.Stop)
	c := ModCall{ID: "c1", Agent: "a1", Command: "loom job run -- true"}
	// whileBusy reports c while the loop is busy, and returns when the loop
	// was free again.
	whileBusy := func(ended bool) time.Time {
		busy, free, reporting, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go l.do(func(*Model) {
			close(busy)
			<-free
		})
		<-busy
		go func() {
			close(reporting)
			done <- l.ModCall("L1", "p", c, ended)
		}()
		<-reporting
		time.Sleep(200 * time.Millisecond)
		freed := wallNow()
		close(free)
		require.NoError(t, <-done)
		return freed
	}

	begunBy := whileBusy(false)
	endedBy := whileBusy(true)

	call := get(l, func(m *Model) reportedCall { return *m.mods[m.instByLaunch("L1")].calls[0] })
	assert.True(t, call.began.Before(begunBy), "began %s, and the loop was free from %s", call.began, begunBy)
	assert.True(t, call.ended.Before(endedBy), "ended %s, and the loop was free from %s", call.ended, endedBy)
	assert.True(t, call.ended.After(begunBy))
	assert.True(t, call.began == call.began.Round(0), "a monotonic reading in %s", call.began)
	assert.True(t, call.ended == call.ended.Round(0), "a monotonic reading in %s", call.ended)
}

// With no text the argv is compared with the calls in flight, as before, and
// a call that ended is none of them.
func TestSubmit_WithNoTextTheArgvIsCompared(t *testing.T) {
	const command = "loom job submit -- /bin/true"
	for _, c := range []struct {
		name  string
		call  ranCall
		agent string
		route JobRoute
	}{
		{"a subagent's call", ranCall{ModCall{ID: "c1", Agent: "a1", Command: command}, time.Second, 0}, "a1", RouteAgent},
		{"the main conversation's call", ranCall{ModCall{ID: "c1", Command: command}, time.Second, 0}, "", RouteMain},
		{"an ended call", ranCall{ModCall{ID: "c1", Agent: "a1", Command: command}, 2 * time.Second, time.Second}, "", RouteUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := callModel(t)
			reportRan(t, m, time.Now(), c.call)
			rec, route := submitRouted(t, m, calledJob(t, "", 0, "/bin/true"))
			assert.Equal(t, c.agent, rec.Agent)
			assert.Equal(t, c.route, route)
		})
	}
}

// A call reported again after it ended stays ended, and the first end stands.
func TestModCall_AnEndIsRecordedOnce(t *testing.T) {
	m := callModel(t)
	c := ModCall{ID: "c1", Agent: "a1", Command: "loom job submit -- true"}
	reportRan(t, m, time.Now(), ranCall{c, time.Minute, 30 * time.Second})
	call := m.mods[m.instByLaunch("L1")].calls[0]
	ended := call.ended

	reportCall(t, m, c)
	require.NoError(t, m.ModCall("L1", "p", c, true, wallNow()))

	require.Len(t, m.mods[m.instByLaunch("L1")].calls, 1)
	assert.Equal(t, ended, call.ended)
}

// callIDs is the calls L1's link holds, oldest first.
func callIDs(m *Model) []string {
	var ids []string
	for _, c := range m.mods[m.instByLaunch("L1")].calls {
		ids = append(ids, c.ID)
	}
	return ids
}

// A full list drops an ended call before one in flight, and the oldest of
// either; a call that ended over an hour ago goes with the next report.
func TestModCall_AFullListDropsEndedCallsFirst(t *testing.T) {
	m := callModel(t)
	now := time.Now()
	report := func(id string, ended time.Duration) {
		reportRan(t, m, now, ranCall{ModCall{ID: id, Agent: "a1", Command: "loom job submit -- true"}, time.Hour, ended})
	}
	report("running", 0)
	report("ended-1", 2*time.Minute)
	report("ended-2", time.Minute)
	for i := range maxModCalls - 3 {
		report(fmt.Sprint(i), 0)
	}
	require.Len(t, callIDs(m), maxModCalls)

	report("x", 0)
	assert.Equal(t, []string{"running", "ended-2", "0"}, callIDs(m)[:3])
	report("y", 0)
	assert.Equal(t, []string{"running", "0", "1"}, callIDs(m)[:3])
	report("z", 0)
	assert.Equal(t, []string{"0", "1", "2"}, callIDs(m)[:3], "none has ended: the oldest")
	assert.Len(t, callIDs(m), maxModCalls)
	assert.Equal(t, 256, maxModCalls)
}

func TestModCall_AnEndedCallIsForgottenAfterAnHour(t *testing.T) {
	m := callModel(t)
	now := time.Now()
	c := ModCall{ID: "old", Agent: "a1", Command: "loom job submit -- true"}
	reportRan(t, m, now, ranCall{c, 2 * time.Hour, time.Hour + time.Second})
	c.ID = "kept"
	reportRan(t, m, now, ranCall{c, 2 * time.Hour, time.Hour - time.Minute})
	c.ID = "running"
	reportRan(t, m, now, ranCall{c, 2 * time.Hour, 0})

	assert.Equal(t, []string{"kept", "running"}, callIDs(m))
}

// The host may sleep between a call and its submission: a shell's start is a
// wall-clock time and Go's monotonic clock doesn't count the sleep, so the times
// a call keeps carry none, and are compared by the wall clock
// (TestLoopModCall_AReportsTimeIsWhenItCame has those of a report).
func TestModCall_ItsTimesAreTheWallClocks(t *testing.T) {
	m := callModel(t)
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: "loom job run -- true"})
	require.NoError(t, m.ModCall("L1", "p", ModCall{ID: "c1"}, true, wallNow()))
	reportCall(t, m, ModCall{ID: "c2", Agent: "a1", Command: "loom job run -- true"})
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "p2", Agents: true}))

	calls := m.mods[m.instByLaunch("L1")].calls
	require.Len(t, calls, 2)
	for _, c := range calls {
		assert.True(t, c.began == c.began.Round(0), "%s began: a monotonic reading in %s", c.ID, c.began)
		assert.True(t, c.ended == c.ended.Round(0), "%s ended: a monotonic reading in %s", c.ID, c.ended)
	}
}

// A module that loads in place of another ends the calls the other left in
// flight, whose ends it would have reported: a shell that started before still
// has its call, and a later one with the same text is another call's.
func TestModHello_ANewModuleEndsTheOldOnesCalls(t *testing.T) {
	const text = "loom job run -- true"
	c := ModCall{ID: "c1", Agent: "a1", Command: text}
	hello := func(t *testing.T, m *Model, poller string) {
		t.Helper()
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: poller, Agents: true}))
	}
	// from is the agent of a shell that starts so long after the hello.
	from := func(t *testing.T, m *Model, after time.Duration) string {
		t.Helper()
		agent, _, _ := m.submitter("L1", calledJob(t, text, -after, "true"), time.Now().Add(after))
		return agent
	}

	t.Run("in flight at the reload", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, c)
		hello(t, m, "p2")
		assert.Equal(t, "a1", from(t, m, 0), "the shell from before it")
		assert.Empty(t, from(t, m, 10*time.Second), "one from after it")

		require.NoError(t, m.ModCall("L1", "p2", ModCall{ID: "c2", Agent: "a2", Command: text}, false, wallNow()))
		assert.Equal(t, "a2", from(t, m, 10*time.Second), "is the new call's alone")
	})
	t.Run("ended before the reload", func(t *testing.T) {
		m := callModel(t)
		reportRan(t, m, time.Now(), ranCall{c, time.Minute, 30 * time.Second})
		ended := m.mods[m.instByLaunch("L1")].calls[0].ended
		hello(t, m, "p2")
		assert.Equal(t, ended, m.mods[m.instByLaunch("L1")].calls[0].ended)
	})
	t.Run("the same module says hello again", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, c)
		hello(t, m, "p")
		assert.Equal(t, "a1", from(t, m, 10*time.Second), "it will report the end itself")
	})
	// A daemon that restarted knows no module until one says hello, and takes
	// a call from any.
	for _, by := range []struct {
		poller string
		want   string
	}{{"p2", "a1"}, {"p1", ""}} {
		t.Run("reported before any hello by "+by.poller, func(t *testing.T) {
			withMod(t)
			m := wqModel(t)
			modInst(t, m, "owner")
			require.NoError(t, m.ModCall("L1", by.poller, c, false, wallNow()))
			hello(t, m, "p2")
			assert.Equal(t, "a1", from(t, m, 0))
			assert.Equal(t, by.want, from(t, m, 10*time.Second))
		})
	}
}

// The module sends an empty ID for a call Claude gave none: it names no call,
// so a second is no retried report of the first, and an end that has only the
// agent and the command ends a call of just those, never another.
func TestModCall_AnEmptyIDNamesNoCall(t *testing.T) {
	const text = "loom job run -- true"
	first := ModCall{Agent: "a1", Command: text}
	second := ModCall{Agent: "a2", Command: "loom job run -- /bin/false"}
	named := ModCall{ID: "c1", Agent: "a2", Command: second.Command}
	end := func(t *testing.T, m *Model, c ModCall) {
		t.Helper()
		require.NoError(t, m.ModCall("L1", "p", c, true, wallNow()))
	}
	// running is whether each call L1's link holds is in flight, oldest first.
	running := func(m *Model) []bool {
		var out []bool
		for _, c := range m.mods[m.instByLaunch("L1")].calls {
			out = append(out, c.ended.IsZero())
		}
		return out
	}

	t.Run("a second call after the first ended", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, first)
		end(t, m, first)
		reportCall(t, m, second)
		rec, route := submitRouted(t, m, calledJob(t, second.Command, 0, "/bin/false"))
		assert.Equal(t, "a2", rec.Agent)
		assert.Equal(t, RouteAgent, route)
	})
	t.Run("an end is its own call's", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, first)
		reportCall(t, m, named)
		reportCall(t, m, second)
		end(t, m, second)
		assert.Equal(t, []bool{true, true, false}, running(m))
		end(t, m, second)
		end(t, m, ModCall{Agent: "a2", Command: text})
		end(t, m, ModCall{Agent: "a3", Command: text})
		assert.Equal(t, []bool{true, true, false}, running(m), "and nobody's ends nothing")
	})
	t.Run("one agent's two commands", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, ModCall{Agent: "a2", Command: text})
		reportCall(t, m, second)
		end(t, m, second)
		assert.Equal(t, []bool{true, false}, running(m))
	})
	t.Run("two alike end one by one", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, first)
		reportCall(t, m, first)
		end(t, m, first)
		assert.Equal(t, []bool{false, true}, running(m))
		end(t, m, first)
		assert.Equal(t, []bool{false, false}, running(m))
	})
}

// A mod that can't send to a subagent (an older loom's launch) submits its
// result to the main conversation, so the route says so: unknown, whose line
// has the subagent follow the job. The record keeps the agent, which the main
// conversation's copy names.
func TestSubmitJob_NoRouteToAnAgentTheModCantReach(t *testing.T) {
	const text = "loom job submit -- true"
	withMod(t)
	m := wqModel(t)
	modInst(t, m, "owner")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "p"}))
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: text})
	sub := calledJob(t, text, 0, "true")
	sub.Key = "k"

	rec, route := submitRouted(t, m, sub)
	assert.Equal(t, "a1", rec.Agent)
	assert.Equal(t, RouteUnknown, route)

	main := calledJob(t, "loom job submit -- /bin/true", 0, "/bin/true")
	reportCall(t, m, ModCall{ID: "c2", Command: main.Caller.Command})
	_, route = submitRouted(t, m, main)
	assert.Equal(t, RouteMain, route, "the main conversation's own is as before")

	_, route = submitRouted(t, m, sub)
	assert.Equal(t, RouteUnknown, route, "a keyed answer says the same")
	require.NoError(t, m.ModHello("L1", ModHello{Mod: 1, Poller: "p", Agents: true}))
	_, route = submitRouted(t, m, sub)
	assert.Equal(t, RouteAgent, route, "until a mod that can says hello")
}

// Where a result goes, when it isn't the match that decides: nowhere now with
// no live mod, and nothing said when no message was asked for or there is no
// session to send one to.
func TestSubmitJob_TheRouteWithoutAMatch(t *testing.T) {
	t.Run("no hello yet", func(t *testing.T) {
		withMod(t)
		m := wqModel(t)
		modInst(t, m, "owner")
		_, route := submitRouted(t, m, calledJob(t, "loom job submit -- true", 0, "true"))
		assert.Equal(t, RouteNoMod, route)
	})
	t.Run("the mod went silent", func(t *testing.T) {
		m := callModel(t)
		m.modGone(m.instByLaunch("L1"), m.mods[m.instByLaunch("L1")], "it went silent")
		_, route := submitRouted(t, m, calledJob(t, "loom job submit -- true", 0, "true"))
		assert.Equal(t, RouteNoMod, route)
	})
	t.Run("relaunched, and the new mod has said nothing", func(t *testing.T) {
		withMod(t)
		m := wqModel(t)
		inst := relaunchableInst(t, m, "owner")
		adoptLaunch(t, m, inst, "L1", time.Now())
		require.NoError(t, m.ModHello("L1", ModHello{Mod: 1}))
		require.NoError(t, inst.Restart())
		sub := calledJob(t, "loom job submit -- true", 0, "true")
		sub.Launch, _ = inst.HookLaunch()
		require.NotEqual(t, "L1", sub.Launch)
		_, route := submitRouted(t, m, sub)
		assert.Equal(t, RouteNoMod, route)
	})
	t.Run("a pipeline's launch, whose messages the session's mod takes", func(t *testing.T) {
		m := callModel(t)
		id := m.idOf(m.instByLaunch("L1"))
		swap(t, &flowLooksOn, false)
		sub := calledJob(t, "loom job submit -- true", 0, "true")
		sub.Launch = flowpipe.LaunchOf(uint64(id), "q")
		m.holdLaunch(sub.Launch, id)
		_, route := submitRouted(t, m, sub)
		assert.Equal(t, RouteUnknown, route)
	})
	t.Run("no message asked for", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: "loom job run -- true"})
		m.SubmitJob(calledJob(t, "loom job run -- true", 0, "true"), 5)
		r := requestReply(t, m, 5)
		require.NoError(t, r.Err)
		assert.Empty(t, r.Route)
		assert.Equal(t, "a1", wqRecord(t, m, r.Job).Agent, "whose it is is recorded all the same")
	})
	for _, launch := range []string{"", "ghost"} {
		t.Run("no session, launch "+launch, func(t *testing.T) {
			m := callModel(t)
			sub := calledJob(t, "loom job submit -- true", 0, "true")
			sub.Launch = launch
			_, route := submitRouted(t, m, sub)
			assert.Empty(t, route)
		})
	}
}

// A submission its key answers isn't matched again: its route is what the
// record says.
func TestSubmitJob_AKeyedAnswersRouteComesFromTheRecord(t *testing.T) {
	const text = "loom job submit -- true"
	keyed := func(t *testing.T, sub sched.Submit) sched.Submit {
		t.Helper()
		sub.Key = "k"
		return sub
	}
	again := func(t *testing.T, m *Model, sub sched.Submit) JobRoute {
		t.Helper()
		_, route := submitRouted(t, m, sub)
		require.Len(t, m.queue.store.Jobs, 1, "the key's job is the answer")
		return route
	}
	t.Run("an agent's", func(t *testing.T) {
		m := callModel(t)
		reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: text})
		submitRouted(t, m, keyed(t, calledJob(t, text, 0, "true")))
		assert.Equal(t, RouteAgent, again(t, m, keyed(t, calledJob(t, "another text", 0, "true"))))
		m.modGone(m.instByLaunch("L1"), m.mods[m.instByLaunch("L1")], "it went silent")
		assert.Equal(t, RouteNoMod, again(t, m, keyed(t, calledJob(t, text, 0, "true"))))
	})
	t.Run("no agent's", func(t *testing.T) {
		m := callModel(t)
		submitRouted(t, m, keyed(t, calledJob(t, text, 0, "true")))
		reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: text})
		assert.Empty(t, again(t, m, keyed(t, calledJob(t, text, 0, "true"))))
	})
	t.Run("one that takes no messages", func(t *testing.T) {
		m := callModel(t)
		sub := keyed(t, calledJob(t, text, 0, "true"))
		sub.NoMessages = true
		submitRouted(t, m, sub)
		assert.Equal(t, RouteNone, again(t, m, keyed(t, calledJob(t, text, 0, "true"))))
	})
}

// The caller's text serves the match only: no file of the queue holds it.
func TestSubmit_TheCallersTextIsNotStored(t *testing.T) {
	m := callModel(t)
	const text = "loom job submit -- true # hunter2"
	reportCall(t, m, ModCall{ID: "c1", Agent: "a1", Command: text})
	rec, _ := submitRouted(t, m, calledJob(t, text, 0, "true"))
	require.Equal(t, "a1", rec.Agent)

	files := 0
	require.NoError(t, filepath.WalkDir(m.queue.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		assert.NotContains(t, string(data), "hunter2", path)
		return err
	}))
	assert.GreaterOrEqual(t, files, 2, "jobs.json and the job's spec")
}
