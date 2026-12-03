package cli

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDiscussClaude is the agent jobs' claude in a discussion: it logs its
// argv and environment as fakeRunClaude does, sleeps on a prompt that says
// SLOW (its init line already printed, so a test sees it run), and replies
// in prose with one option.
const fakeDiscussClaude = `#!/bin/sh
n=$(ls "$FAKE_CLAUDE_LOG" | grep -c '\.args$')
printf '%s\n' "$@" > "$FAKE_CLAUDE_LOG/$n.args"
env > "$FAKE_CLAUDE_LOG/$n.env"
prompt=""
while [ $# -gt 0 ]; do
  case "$1" in
    -p) prompt="$2"; shift 2;;
    *) shift;;
  esac
done
printf '%s\n' '{"type":"system","subtype":"init","session_id":"sess-'$n'","model":"claude-fake"}'
case "$prompt" in *SLOW*) sleep 30;; esac
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0.01,"session_id":"sess-'$n'","result":"It fails on the name.\nOPTION: rename it back — one fixer\nSTATUS: DONE"}'
`

// discussAgents gives the session's flow root a manager agent and the jobs
// fakeDiscussClaude, and makes a turn's follower a job that exits at once
// (a test settles a turn through discuss, or follows it itself).
func discussAgents(t *testing.T) {
	t.Helper()
	addAgentDef(t, managerRole)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(firstOnPath(t, "claude")), "claude"), []byte(fakeDiscussClaude), 0o700))
	old := followArgv
	followArgv = func(name string) ([]string, error) { return []string{"true", "follow", name}, nil }
	t.Cleanup(func() { followArgv = old })
}

// discussEnv is a run parked on a question, ready to discuss.
type discussEnv struct {
	d      *testDaemon
	path   string // the run's state
	agents string
	logDir string
	key    string
}

func discussFixture(t *testing.T) *discussEnv {
	t.Helper()
	d, path := parkedRun(t)
	discussAgents(t)
	st, err := flowrun.Load(path)
	require.NoError(t, err)
	require.Equal(t, flowrun.Parked, st.Status)
	return &discussEnv{d: d, path: path, agents: filepath.Join(filepath.Dir(filepath.Dir(path)), "agents"),
		logDir: os.Getenv("FAKE_CLAUDE_LOG"), key: st.Question.Key}
}

func (e *discussEnv) state(t *testing.T) *flowrun.State {
	t.Helper()
	st, err := flowrun.Load(e.path)
	require.NoError(t, err)
	return st
}

func (e *discussEnv) edit(t *testing.T, fn func(st *flowrun.State)) {
	t.Helper()
	st := e.state(t)
	fn(st)
	require.NoError(t, flowrun.Save(e.path, st))
}

// managerRecord writes the record of the manager step plan-mgr, which handed
// the question over with session as its Claude session, names it as the
// question's manager, and is the record as read back.
func (e *discussEnv) managerRecord(t *testing.T, session string) *agentRun {
	t.Helper()
	cwd, err := os.Getwd()
	require.NoError(t, err)
	prefix := filepath.Join(e.agents, "plan-mgr", "prefix.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(prefix), 0o700))
	require.NoError(t, os.WriteFile(prefix, []byte("# A spec\n"), 0o600))
	require.NoError(t, saveAgentRun(e.agents, &agentRun{Schema: agentRunSchema, ID: "plan-mgr", Role: managerRole, Cwd: cwd, Session: session,
		Prefix: prefix, Plan: filepath.Join(cwd, "docs", "plan.md"), Status: "DONE", Jobs: []agentJob{{ID: 1, Read: true}}}))
	e.edit(t, func(st *flowrun.State) { st.Question.Manager = "plan-mgr" })
	return e.record(t, "plan-mgr")
}

func (e *discussEnv) record(t *testing.T, name string) *agentRun {
	t.Helper()
	rec, err := readAgentRun(agentPath(e.agents, name))
	require.NoError(t, err)
	return rec
}

// discuss runs `loom flow run discuss plan --key <the question's>` with
// message, requires it to succeed, and is the turn's name and its job.
func (e *discussEnv) discuss(t *testing.T, message string) (string, sched.JobID) {
	t.Helper()
	out, _, err := runRun(t, message, "discuss", "plan", "--key", e.key)
	require.NoError(t, err, out)
	return askedTurn(t, out)
}

var askedLine = regexp.MustCompile(`^asked the manager: (\S+), job (\d+)\n$`)

func askedTurn(t *testing.T, out string) (string, sched.JobID) {
	t.Helper()
	m := askedLine.FindStringSubmatch(out)
	require.NotNil(t, m, out)
	id, err := strconv.ParseInt(m[2], 10, 64)
	require.NoError(t, err)
	return m[1], sched.JobID(id)
}

// argsWith is the argv the fake claude logged for the job whose argv holds
// text, waiting for it, and the log file's number.
func argsWith(t *testing.T, logDir, text string) (string, string) {
	t.Helper()
	var raw, n string
	require.Eventually(t, func() bool {
		files, _ := filepath.Glob(filepath.Join(logDir, "*.args"))
		for _, f := range files {
			if b, err := os.ReadFile(f); err == nil && strings.Contains(string(b), text) {
				raw, n = string(b), strings.TrimSuffix(filepath.Base(f), ".args")
				return true
			}
		}
		return false
	}, 30*time.Second, 50*time.Millisecond, "no agent job's argv holds %q", text)
	return raw, n
}

// A message about another question is refused, and nothing is asked: a card
// read before the run moved on never reaches the manager.
func TestDiscuss_RefusesAnotherQuestionsKey(t *testing.T) {
	e := discussFixture(t)
	_, _, err := runRun(t, "Why?", "discuss", "plan", "--key", "not-"+e.key)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run discuss: plan's open question is "+e.key+", not not-"+e.key+"; nothing was asked")
	assert.Empty(t, e.state(t).Threads)
}

func TestDiscuss_RefusesAnEmptyOrLongMessage(t *testing.T) {
	e := discussFixture(t)
	_, _, err := runRun(t, " \n", "discuss", "plan", "--key", e.key)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "the message is empty")
	_, _, err = runRun(t, strings.Repeat("x", flowcore.DiscussMax+1), "discuss", "plan", "--key", e.key)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.ErrorContains(t, err, "the message is at most 4 KiB")
	assert.Empty(t, e.state(t).Threads)
}

func TestDiscuss_RefusesARunWithNoSpec(t *testing.T) {
	e := discussFixture(t)
	e.edit(t, func(st *flowrun.State) { st.Spec = "" })
	_, _, err := runRun(t, "Why?", "discuss", "plan", "--key", e.key)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run discuss: plan has no spec, so there is no manager to discuss it with")
}

// The first turn continues the session of the manager step that handed the
// question over, with its prefix, so the cache it warmed is read again; it
// may edit nothing (no plan in its record or its environment), and its reply
// is followed by a job of its own.
func TestDiscuss_FirstTurnContinuesTheManagersSession(t *testing.T) {
	e := discussFixture(t)
	mgr := e.managerRecord(t, "s1")

	turn, job := e.discuss(t, "Why did it fail?")
	assert.Equal(t, flowcore.TurnName("plan", e.key, 1), turn)
	rec := e.record(t, turn)
	assert.Equal(t, managerRole, rec.Role)
	assert.Empty(t, rec.Plan, "a turn edits nothing")
	assert.Equal(t, mgr.Prefix, rec.Prefix)
	require.NotEmpty(t, rec.Jobs)
	assert.Equal(t, job, rec.Jobs[0].ID)

	raw, n := argsWith(t, e.logDir, "Why did it fail?")
	assert.Contains(t, raw, "\n--resume\ns1\n")
	assert.Contains(t, raw, "\n--append-system-prompt-file\n"+mgr.Prefix+"\n")
	assert.Contains(t, raw, flowcore.DiscussPrompt("Why did it fail?"))
	e.d.waitFinished(t, job)
	_, planned := jobEnv(t, e.logDir, n+".env")[envFlowPlan]
	assert.False(t, planned, "the turn's job has no LOOM_FLOW_PLAN")

	st := e.state(t)
	assert.Equal(t, []flowcore.Turn{{Text: "Why did it fail?", Run: turn}}, st.Threads[e.key])
	assert.Contains(t, st.Agents, turn)
	assert.True(t, slices.ContainsFunc(e.d.jobs(), func(j core.JobView) bool { return slices.Equal(j.Argv, []string{"true", "follow", turn}) }),
		"a follower is queued")
	assert.Equal(t, mgr, e.record(t, "plan-mgr"), "the manager step's record is unchanged")
}

// A question no manager step saw (or one whose step never started) starts a
// fresh manager run whose prefix is the spec at the run's base, briefed with
// the question and told it is a discussion, not the judge's tagged lines.
func TestDiscuss_AQuestionNoManagerSawStartsAFreshRunOnTheSamePrefix(t *testing.T) {
	e := discussFixture(t)
	if m := e.state(t).Question.Manager; m != "" {
		_, err := os.Stat(agentPath(e.agents, m))
		require.ErrorIs(t, err, os.ErrNotExist, "the fixture's manager step never started")
	}
	turn, job := e.discuss(t, "What does it need?")
	rec := e.record(t, turn)
	assert.Equal(t, filepath.Join(e.agents, turn, "prefix.md"), rec.Prefix)
	prefix, err := os.ReadFile(rec.Prefix)
	require.NoError(t, err)
	assert.Equal(t, gitIn(t, ".", "show", e.state(t).Base+":docs/spec.md")+"\n", string(prefix))
	assert.Empty(t, rec.Plan)

	raw, n := argsWith(t, e.logDir, "What does it need?")
	assert.NotContains(t, raw, "\n--resume\n")
	assert.Contains(t, raw, "\n--append-system-prompt-file\n"+rec.Prefix+"\n")
	assert.Contains(t, raw, "The owner is discussing a parked question of plan")
	assert.Contains(t, raw, "Question key: "+e.key)
	assert.NotContains(t, raw, "Your report states your decision in tagged lines", "not the judge's preamble")
	e.d.waitFinished(t, job)
	_, planned := jobEnv(t, e.logDir, n+".env")[envFlowPlan]
	assert.False(t, planned)
}

// A later turn continues the session the turn before it ended with, settling
// that turn first when nobody followed it.
func TestDiscuss_ALaterTurnContinuesThePreviousTurn(t *testing.T) {
	e := discussFixture(t)
	e.managerRecord(t, "s1")
	first, job := e.discuss(t, "First?")
	e.d.waitFinished(t, job)

	second, _ := e.discuss(t, "Second?")
	assert.Equal(t, flowcore.TurnName("plan", e.key, 2), second)
	session := e.record(t, first).Session
	require.NotEmpty(t, session)
	require.NotEqual(t, "s1", session)
	raw, _ := argsWith(t, e.logDir, "Second?")
	assert.Contains(t, raw, "\n--resume\n"+session+"\n")
	assert.Equal(t, []flowcore.Turn{{Text: "First?", Run: first}, {Text: "Second?", Run: second}}, e.state(t).Threads[e.key])
}

func TestDiscuss_SettlesAnEndedTurnNobodyFollowed(t *testing.T) {
	e := discussFixture(t)
	e.managerRecord(t, "s1")
	first, job := e.discuss(t, "First?")
	e.d.waitFinished(t, job)
	require.Equal(t, agentRunning, e.record(t, first).Status, "nobody followed it")

	e.discuss(t, "Second?")
	rec := e.record(t, first)
	assert.Equal(t, "DONE", rec.Status)
	report, err := os.ReadFile(filepath.Join(e.agents, first, "report.md"))
	require.NoError(t, err)
	assert.Contains(t, string(report), "It fails on the name.")
}

func TestDiscuss_RefusesWhileATurnRuns(t *testing.T) {
	e := discussFixture(t)
	e.managerRecord(t, "s1")
	turn, job := e.discuss(t, "SLOW: why?")
	t.Cleanup(func() { _, _, _ = runAgent(t, "", "cancel", turn) })
	e.d.waitLog(t, job, `"subtype":"init"`)

	_, _, err := runRun(t, "And?", "discuss", "plan", "--key", e.key)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run discuss: the manager is still replying to "+turn+"; ask again once it has")
	assert.Len(t, e.state(t).Threads[e.key], 1)
}

// A turn that failed without a session (a usage limit before it started)
// leaves the session before it to continue.
func TestDiscuss_ATurnThatFailedLeavesTheLastSessionToContinue(t *testing.T) {
	e := discussFixture(t)
	e.managerRecord(t, "s1")
	failed := flowcore.TurnName("plan", e.key, 1)
	require.NoError(t, saveAgentRun(e.agents, &agentRun{Schema: agentRunSchema, ID: failed, Role: managerRole, Status: flowrun.AgentUsageLimit,
		Why: "a usage limit", Jobs: []agentJob{{ID: 1, Read: true}}}))
	e.edit(t, func(st *flowrun.State) {
		st.Threads = map[string][]flowcore.Turn{e.key: {{Text: "First?", Run: failed}}}
		st.Agents = append(st.Agents, failed)
	})

	turn, _ := e.discuss(t, "Again?")
	assert.Equal(t, flowcore.TurnName("plan", e.key, 2), turn)
	raw, _ := argsWith(t, e.logDir, "Again?")
	assert.Contains(t, raw, "\n--resume\ns1\n")
}

func TestDiscuss_RefusesPastTheTurnLimit(t *testing.T) {
	e := discussFixture(t)
	e.edit(t, func(st *flowrun.State) {
		var turns []flowcore.Turn
		for n := 1; n <= flowcore.DiscussTurns; n++ {
			turns = append(turns, flowcore.Turn{Text: "more?", Run: flowcore.TurnName("plan", e.key, n)})
		}
		st.Threads = map[string][]flowcore.Turn{e.key: turns}
	})
	_, _, err := runRun(t, "More?", "discuss", "plan", "--key", e.key)
	require.Error(t, err)
	assert.Equal(t, exitUsage, exitCode(t, err))
	assert.EqualError(t, err, "loom flow run discuss: the discussion of "+e.key+" has had its 12 turns; answer the question")
}

// A follower that can't be queued would leave a reply nobody settles until
// the next message: the turn is cancelled and nothing is saved.
func TestDiscuss_AFollowerThatCantBeQueuedCancelsTheTurn(t *testing.T) {
	e := discussFixture(t)
	e.managerRecord(t, "s1")
	old := submitFlowJob
	submitFlowJob = func(d *client, sub sched.Submit) (sched.JobID, error) {
		if strings.HasSuffix(sub.Description, ": follow") {
			return 0, errors.New("the queue is full")
		}
		return d.submitJob(sub)
	}
	t.Cleanup(func() { submitFlowJob = old })

	_, _, err := runRun(t, "SLOW: why?", "discuss", "plan", "--key", e.key)
	require.Error(t, err)
	assert.Equal(t, exitNotRun, exitCode(t, err))
	assert.ErrorContains(t, err, "the queue is full")
	assert.ErrorContains(t, err, "nothing was asked")
	turn := flowcore.TurnName("plan", e.key, 1)
	st := e.state(t)
	assert.Empty(t, st.Threads)
	assert.NotContains(t, st.Agents, turn)
	rec := e.record(t, turn)
	assert.Equal(t, agentCancelled, rec.Status)
	assert.Equal(t, sched.Cancelled, e.d.waitFinished(t, rec.Jobs[0].ID).State)
}

// An answer ends the discussion: a turn still replying is cancelled, in a
// run and in a draft.
func TestAnswer_CancelsARunningTurn(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		e := discussFixture(t)
		turn, job := e.discuss(t, "SLOW: why?")
		e.d.waitLog(t, job, `"subtype":"init"`)
		out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "owner", "--key", e.key)
		require.NoError(t, err, out)
		assert.Equal(t, agentCancelled, e.record(t, turn).Status)
		assert.Equal(t, sched.Cancelled, e.d.waitFinished(t, job).State)
		st := e.state(t)
		require.Len(t, st.Answers, 1)
		assert.Equal(t, []flowcore.Turn{{Text: "SLOW: why?", Run: turn}}, st.Answers[0].Thread)
	})
	t.Run("draft", func(t *testing.T) {
		env := draftStartFixture(t)
		parkedDraft(t, env, settleQuestion("settle:1"))
		discussAgents(t)
		out, _, err := runDraft(t, "SLOW: why?", "discuss", "plan-draft", "--key", "settle:1")
		require.NoError(t, err, out)
		turn, job := askedTurn(t, out)
		assert.Equal(t, flowcore.TurnName("plan-draft", "settle:1", 1), turn)
		env.d.waitLog(t, job, `"subtype":"init"`)
		out, _, err = runDraft(t, "Blue.\n", "answer", "plan-draft", "--from", "owner", "--key=settle:1")
		require.NoError(t, err, out)
		rec, err := readAgentRun(agentPath(filepath.Join(env.state, "agents"), turn))
		require.NoError(t, err)
		assert.Equal(t, agentCancelled, rec.Status)
		assert.Equal(t, sched.Cancelled, env.d.waitFinished(t, job).State)
		assert.Equal(t, []flowcore.Turn{{Text: "SLOW: why?", Run: turn}}, mustLoadDraft(t, env).Answers[0].Thread)
	})
}

// A turn whose job is still queued (here, behind the account's agent slots,
// sched's default 4, each held by a sleeping agent job) is cancelled too:
// its job never runs once the question is answered.
func TestAnswer_CancelsAQueuedTurn(t *testing.T) {
	e := discussFixture(t)
	old := submitFlowJob
	blocked := false
	submitFlowJob = func(d *client, sub sched.Submit) (sched.JobID, error) {
		if sub.Kind == sched.KindAgent && !blocked {
			blocked = true
			for range 4 {
				slot := flowJob([]string{"sleep", "30"}, "a slot", sub.Cwd, 0)
				slot.Env, slot.Kind = sub.Env, sched.KindAgent
				if _, err := d.submitJob(slot); err != nil {
					return 0, err
				}
			}
		}
		return d.submitJob(sub)
	}
	t.Cleanup(func() { submitFlowJob = old })
	turn, job := e.discuss(t, "Why?")
	require.Eventually(t, func() bool { return strings.Contains(e.d.job(job).Waiting, "agent slot") }, 10*time.Second, 50*time.Millisecond,
		"the turn waits for an agent slot")
	require.Equal(t, sched.Queued, e.d.job(job).State)

	out, _, err := runRun(t, "Blue.", "answer", "plan", "--from", "owner", "--key", e.key)
	require.NoError(t, err, out)
	assert.Equal(t, agentCancelled, e.record(t, turn).Status)
	assert.Equal(t, sched.Cancelled, e.d.waitFinished(t, job).State)
}
