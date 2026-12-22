package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/flow"
	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowpipe"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/claudemod"
)

// The owner's cards (spec
// docs/superpowers/specs/2026-11-25-flow-pipeline-design.md §7): a flow run
// parked on a question, or whose engine is lost past repair, is a FlowCard
// in its summary (FlowSummary.Card), which counts its session as needing the
// owner (InstanceView.NeedsYou). The model builds each card from the
// summaries of its last look, so every client sees it without a read.

// flowCardOf is the card for the open question q of run: the question's own
// words and paths, and the answer's form as flowrun.AnswerForm gives it (a
// draft's question: flowcore.DraftAnswerForm, so the card agrees with
// `loom flow draft answer`), except for a question whose Last flag is set (a
// draft's last round), whose
// form is stop and continue and no free text, whatever its kind: those are the
// only answers `loom flow draft answer` takes on it.
//
// The card also carries the manager's context and options (the one
// q.Recommend names marked), each word's meaning (on a last round, the last
// round's continue; with a ready redo offered, continue says it drops the
// work the redo keeps), and the discussion s holds (thread, discuss).
func flowCardOf(run string, q flowrun.Question, draft bool, thread []flowview.ThreadEntry, discuss bool) *FlowCard {
	words, text := flowrun.AnswerForm(q.Kind)
	if draft {
		words, text = flowcore.DraftAnswerForm(q.Kind)
	}
	if q.Last {
		words, text = []string{flowrun.WordStop, flowrun.WordContinue}, false
	}
	card := &FlowCard{
		Run: run, Key: q.Key, Kind: q.Kind, Story: q.Story, Text: q.Text,
		Ask: q.Ask, Reading: q.Reading, Recommend: q.Recommend,
		Paths: slices.Clone(q.Paths), Words: words, FreeText: text,
		Context: q.Context, Options: flowOptions(q.Options, q.Recommend), Discuss: discuss,
	}
	redo := slices.ContainsFunc(q.Options, func(o flowcore.Option) bool { return o.Redo })
	for _, w := range words {
		m := flowcore.WordMeaning(q.Kind, w, draft)
		if q.Last {
			m = flowcore.LastRoundMeaning(w)
		}
		if m == "" {
			continue
		}
		if w == flowrun.WordContinue && redo {
			m += redoContinue
		}
		if card.Meanings == nil {
			card.Meanings = map[string]string{}
		}
		card.Meanings[w] = m
	}
	for _, e := range thread {
		card.Thread = append(card.Thread, FlowTurn{Owner: e.Owner, Text: e.Text, Options: flowOptions(e.Options, ""), Replying: e.Replying, Failed: e.Failed})
	}
	card.Replying = len(thread) > 0 && thread[len(thread)-1].Replying
	card.Thread, card.Earlier = newestTurns(card.Thread, flowThreadMax)
	return card
}

// flowThreadMax is the most bytes of a discussion's text a card carries in a
// view: every view change sends every client every session's flows, and a
// thread can reach twelve turns of a 4 KiB message and a 6 KiB reply each.
const flowThreadMax = 32 << 10

// turnBytes is what turn costs a view: its texts and its options'.
func turnBytes(t FlowTurn) int {
	n := len(t.Text) + len(t.Failed)
	for _, o := range t.Options {
		n += len(o.Answer) + len(o.Note)
	}
	return n
}

// newestTurns is the newest entries of thread whose bytes fit within max,
// the newest always, and how many older ones it leaves out.
func newestTurns(thread []FlowTurn, max int) ([]FlowTurn, int) {
	size, i := 0, len(thread)
	for i > 0 {
		n := turnBytes(thread[i-1])
		if size+n > max && i < len(thread) {
			break
		}
		size += n
		i--
	}
	return thread[i:], i
}

// flowTurnUnread is a turn's entry when the record says it replies but its
// agent job has ended: its follower ended first (a host crash, a cancel),
// so nobody read the reply. The next ask reads it (flow_discuss.go's
// settleLastTurn), so the card lets the owner ask.
const flowTurnUnread = "the turn ended, but its reply was not read: ask again, and it is read first"

// settleReplying marks c's replying turn as ended when its agent job (job,
// from the look's thread) is no longer running in the queue, as engineLost
// judges an engine: a queue that isn't loaded has no opinion.
func (m *Model) settleReplying(c *FlowCard, job int64) {
	if c == nil || !c.Replying || job == 0 || len(c.Thread) == 0 {
		return
	}
	q := m.queue
	if q == nil || !q.ready() {
		return
	}
	if i := q.index(sched.JobID(job)); i >= 0 && !q.store.Jobs[i].State.Finished() {
		return
	}
	c.Replying = false
	c.Thread[len(c.Thread)-1] = FlowTurn{Failed: flowTurnUnread}
}

// redoContinue is added to continue's meaning on a card that offers the
// ready redo (flowcore.Judge.Redo): continue goes on without what the
// manager did, which the redo keeps.
const redoContinue = " This drops the manager's rejected work, which the redo option keeps."

// flowOptions is opts as a card's, the one whose answer is recommend marked;
// nil for none.
func flowOptions(opts []flowcore.Option, recommend string) []FlowOption {
	var out []FlowOption
	for _, o := range opts {
		out = append(out, FlowOption{Answer: o.Answer, Note: o.Note, Redo: o.Redo, Recommended: recommend != "" && o.Answer == recommend})
	}
	return out
}

// cardOf is the card of s, a flow of session id: its pipeline's
// (pipelineCardOf), which goes ahead of the engine's, else its parked run's
// question, or the engine-lost card of its running run's engine job when the
// daemon could not resume that one; nil for none.
func (fs *flowState) cardOf(id InstanceID, s flowview.Summary) *FlowCard {
	if c := fs.pipelineCardOf(id, s); c != nil {
		return c
	}
	switch {
	case s.OpenQuestion != nil:
		return flowCardOf(s.Run, *s.OpenQuestion, s.Kind == flowview.KindDraft, s.Thread, s.Discuss)
	case s.Status == flowrun.Running && s.Engine != 0:
		if c, ok := fs.lost[s.Engine]; ok {
			return engineLostCard(s.Run, s.Engine, c)
		}
	}
	return nil
}

// flowCardResume is the one word of an engine-lost card: ResumeFlow.
const flowCardResume = "resume"

// engineResumeMeaning is what an engine-lost card's resume does.
const engineResumeMeaning = "queues the engine again: it replays the steps its state holds and goes on from where it stopped"

// engineCard is what the model keeps of one lost engine job whose automatic
// resume did not queue it again: its card's text, and its log's path, "" when
// the queue no longer held the job.
type engineCard struct {
	text string
	log  string
}

// engineLostCard is the card for run's lost engine job engine.
func engineLostCard(run string, engine int64, c engineCard) *FlowCard {
	card := &FlowCard{
		Run: run, Key: "engine:" + strconv.FormatInt(engine, 10), Kind: FlowCardEngineLost,
		Text: c.text, Words: []string{flowCardResume}, Meanings: map[string]string{flowCardResume: engineResumeMeaning},
	}
	if c.log != "" {
		card.Paths = []string{c.log}
	}
	return card
}

// runsEngine reports whether a summary of the last look shows a running run
// on engine job id.
func (fs *flowState) runsEngine(id int64) bool {
	for _, s := range fs.sums {
		if s.Status == flowrun.Running && s.Engine == id {
			return true
		}
	}
	return false
}

// forgetEngines drops what fs remembers of the engine jobs no running run of
// its summaries is on any more: the card of a lost engine goes when a look
// shows the run with another engine job or no longer running, and the
// automatic resume's try goes with it.
func (fs *flowState) forgetEngines() {
	for id := range fs.lost {
		if !fs.runsEngine(id) {
			delete(fs.lost, id)
		}
	}
	for id := range fs.resumed {
		if !fs.runsEngine(id) {
			delete(fs.resumed, id)
		}
	}
}

// How much of an engine job's log's end is read for its last line, how long
// that line and each reason may be.
const (
	engineLogTail     = 16 << 10
	engineLineLimit   = 300
	engineReasonLimit = 200
)

// engineFacts is what the queue says of an engine job, taken on the model's
// goroutine: known is false for a job the queue no longer holds.
type engineFacts struct {
	id     int64
	known  bool
	state  sched.State
	reason string
	log    string
}

// engineFactsOf is the queue's facts of engine job id: how it ended, its
// cancel and failure reasons (each cut to one line, the cancel first) and
// the path of its log. A queue that isn't loaded knows nothing.
func (m *Model) engineFactsOf(id int64) engineFacts {
	f := engineFacts{id: id}
	q := m.queue
	if q == nil || !q.ready() {
		return f
	}
	i := q.index(sched.JobID(id))
	if i < 0 {
		return f
	}
	rec := q.store.Jobs[i]
	f.known, f.state, f.log = true, rec.State, filepath.Join(q.jobDir(rec.ID), sched.LogFile)
	var why []string
	for _, r := range []string{rec.CancelReason, rec.Failure} {
		if r = cutLine(r, engineReasonLimit); r != "" {
			why = append(why, r)
		}
	}
	f.reason = strings.Join(why, "; ")
	return f
}

// text is an engine-lost card's text: what the daemon's resume said (its
// command's first stderr line, or why it did not run), how the engine job
// ended and why, and the last line of its log.
func (f engineFacts) text(said, last string) string {
	var parts []string
	if said != "" {
		parts = append(parts, said)
	}
	if !f.known {
		parts = append(parts, fmt.Sprintf("the engine (job %d) is no longer in the queue", f.id))
	} else {
		ended := fmt.Sprintf("the engine (job %d) ended as %s", f.id, f.state)
		if f.reason != "" {
			ended += " (" + f.reason + ")"
		}
		parts = append(parts, ended)
	}
	if last != "" {
		parts = append(parts, "its log ends: "+last)
	}
	return strings.Join(parts, "; ")
}

// cutLine is s on one line (its whitespace runs one space each), cut to limit
// characters.
func cutLine(s string, limit int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > limit {
		r = r[:limit]
	}
	return string(r)
}

// lastLogLine is the last non-empty line of the log at path, read from its
// last engineLogTail bytes; "" when there is none or the log can't be read.
func lastLogLine(path string) string {
	if path == "" {
		return ""
	}
	data, _, err := sched.ReadLogEnd(path, engineLogTail)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := cutLine(lines[i], engineLineLimit); line != "" {
			return line
		}
	}
	return ""
}

// flowAutoResult is the automatic resume's job result: the engine job the
// daemon tried, the queue's facts of that job, how the command ended (nil for
// exit 0) and the last line of the job's log, read when it failed.
type flowAutoResult struct {
	inst   *session.Instance
	engine int64
	facts  engineFacts
	err    error
	last   string
}

// resumeLostEngines starts the daemon's own resume for each running run of
// fs's summaries whose engine job has ended or gone and has not been tried.
func (m *Model) resumeLostEngines(inst *session.Instance, fs *flowState) {
	for _, s := range fs.sums {
		if m.engineLost(s) && !fs.resumed[s.Engine] {
			m.autoResume(inst, fs, s)
		}
	}
}

// flowAutoResumeWithin is how recently a run's state file must have been
// written (Summary.RunWritten) for the daemon to resume its lost engine on its
// own. The queue keeps only the last finished jobs, so the engine of a run the
// owner walked away from is long gone from it, and the first look after every
// restart would start paid agents for that run again.
const flowAutoResumeWithin = 24 * time.Hour

// autoResume runs `loom flow <kind> resume <run> --auto` (kind: s.Kind, a
// run's or a draft's) for s's lost engine on a background job, once per engine
// job id: the command judges under the run's lock whether the engine is lost,
// and queues it again unless it already did for this loss (Story 3's `--auto`,
// `State.AutoResumed`, which the engine clears when a step ends). A run whose
// state was written longer ago than flowAutoResumeWithin, and a session the
// daemon can never act for, run nothing, and their job's result says why. A
// session it can't act for yet (errLaunchNotAdopted), a pipeline whose git dir
// no look has read yet (errGitDirUnknown) and a worktree no look can read any
// more are left to the next look, and not marked tried.
func (m *Model) autoResume(inst *session.Instance, fs *flowState, s flowview.Summary) {
	if s.Kind == "" {
		// No subcommand to resume through (`flowCommand` refuses the same
		// summary): run nothing, and leave the engine's one try unused.
		return
	}
	dir, _, lookable := flowLookable(inst)
	if !lookable {
		return
	}
	var env []string
	var why error // why no command runs for s, nil when one does
	if flowNow().Sub(s.RunWritten) > flowAutoResumeWithin {
		why = errors.New("the daemon did not resume the run: its state was last written more than 24 hours ago")
	} else {
		var err error
		env, err = m.flowEnvFor(inst, s)
		switch {
		case errors.Is(err, errLaunchNotAdopted) || errors.Is(err, errGitDirUnknown):
			return
		case err != nil:
			why = fmt.Errorf("the daemon did not resume the run: %w", err)
		}
	}
	if fs.resumed == nil {
		fs.resumed = map[int64]bool{}
	}
	fs.resumed[s.Engine] = true
	facts := m.engineFactsOf(s.Engine)
	run, engine, kind := s.Run, s.Engine, s.Kind
	m.spawnBackground(func() any {
		res := flowAutoResult{inst: inst, engine: engine, facts: facts}
		if why != nil {
			res.err = why
		} else {
			res.err = runFlowAct(dir, env, "", kind, "resume", run, "--auto")
		}
		if res.err != nil {
			res.last = lastLogLine(facts.log)
		}
		return res
	})
}

// deliverFlowAuto handles the automatic resume's end: exit 0 (the command
// queued the engine, or found it not lost) shows nothing and asks for a fresh
// look, whose summaries say which; any other end gives the engine job its
// card, unless a look has shown the run elsewhere since.
func (m *Model) deliverFlowAuto(r flowAutoResult) {
	if m.holding(r.inst) == nil {
		return
	}
	if r.err == nil {
		m.wantFlowLook(r.inst)
		return
	}
	fs := m.flowsOf(m.idOf(r.inst))
	if !fs.runsEngine(r.engine) {
		return
	}
	if fs.lost == nil {
		fs.lost = map[int64]engineCard{}
	}
	fs.lost[r.engine] = engineCard{text: r.facts.text(r.err.Error(), r.last), log: r.facts.log}
}

// flowActTimeout bounds one run of a flow command for a session (answer,
// resume): it takes the run's lock, may read the plan again and queues the
// engine.
const flowActTimeout = 2 * time.Minute

// runFlowAct runs this binary's `loom flow <args>` in dir, with env added to
// the daemon's environment and stdin as the command's input, and returns an
// error carrying the command's first stderr line when it fails. A test swaps
// it.
var runFlowAct = loomFlowAct

func loomFlowAct(dir string, env []string, stdin string, args ...string) error {
	_, err := loomFlow(dir, env, flowActTimeout, stdin, append([]string{"flow"}, args...)...)
	return err
}

// errLaunchNotAdopted is why a session whose launch no hook scan has adopted
// yet can't be acted for: it has no launch id, so the run's jobs would have no
// owner.
var errLaunchNotAdopted = errors.New("the session has no launch id, so the run's jobs would have no owner")

// flowCommandEnv is the environment added to the daemon's for a flow command
// run for inst, as a command typed in inst's pane would have it: its launch
// (LOOM_LAUNCH, which makes the session the owner of every job the run
// submits: its looks, its cancel when the session is killed), its flow root
// (LOOM_FLOW_ROOT, which the engine and its agent jobs need) and its
// account's env. The command copies its environment into the engine job it
// queues, so each of the three is the run's for good. A session that has
// none of them, or whose account the registry lacks (no fallback account),
// gets an error saying which. A few stats on the loop: the flow root's.
//
// errLaunchNotAdopted is the one error that is not final: a session restored
// after a daemon restart has no launch id until its first hook scan adopts
// it, so it can't be acted for yet, and the next look can. Every other error
// is for good (the launch has no hooks or no flow files, the account is not
// registered).
func (m *Model) flowCommandEnv(inst *session.Instance) ([]string, error) {
	launch, hooked := inst.HookLaunch()
	switch {
	case launch == "":
		return nil, errLaunchNotAdopted
	case !hooked:
		return nil, errors.New("the session's launch has no hooks, so the run's jobs would have no owner")
	}
	flowEnv := inst.FlowEnv()
	root := envValue(flowEnv, flow.EnvRoot)
	switch {
	case root == "":
		return nil, errors.New("the session's launch has no flow files")
	case !flow.IsRoot(root):
		return nil, fmt.Errorf("the session's flow files are gone (%s is no flow root); relaunching its agent writes them again", root)
	}
	acct, err := m.accountEnv(inst.Account())
	if err != nil {
		return nil, fmt.Errorf("the session's account: %w", err)
	}
	env := append(slices.Clone(flowEnv), claudemod.EnvLaunch+"="+launch)
	return append(env, acct...), nil
}

// flowCmd is a flow command's place and environment, taken on the model's
// goroutine for a job: the session it runs for, its worktree, and what is
// added to the daemon's environment.
type flowCmd struct {
	inst *session.Instance
	dir  string
	env  []string
	kind string // the subcommand of `loom flow` that owns the engine: flowview.KindRun or KindDraft
}

// flowRunOf is the summary of session id's flow whose run is run, from the
// last look; an empty run is none.
func (m *Model) flowRunOf(id InstanceID, run string) (flowview.Summary, bool) {
	if fs := m.flows[id]; fs != nil && run != "" {
		for _, s := range fs.sums {
			if s.Run == run {
				return s, true
			}
		}
	}
	return flowview.Summary{}, false
}

// flowCommand admits op for session id and checks what its command needs, on
// the model's goroutine: the session is one a look can read, run is a run or a
// draft of its flows (a lost one when lost: the run goes into the command's
// argv, so a name the session does not hold is never passed on), and its
// launch, flow files and account are there to take the command's environment
// from. A refusal answers req, naming op, the session and why, and runs
// nothing.
func (m *Model) flowCommand(op requestOp, id InstanceID, run string, lost bool, req ReqID) (flowCmd, bool) {
	inst, _, ok := m.admit(op, id, req)
	if !ok {
		return flowCmd{}, false
	}
	refuse := func(why string) (flowCmd, bool) {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", op, inst.Title, why))
		return flowCmd{}, false
	}
	dir, _, lookable := flowLookable(inst)
	if !lookable {
		return refuse("the session has no worktree to read its flows from")
	}
	s, found := m.flowRunOf(id, run)
	switch {
	case !found:
		return refuse(fmt.Sprintf("%q is not a run of the session's flows", run))
	case s.Kind == "":
		return refuse(fmt.Sprintf("%q names no engine kind in the session's flows, so no command can be built for it", run))
	case lost && !m.engineLost(s):
		return refuse(fmt.Sprintf("the engine of %q is not lost (its run isn't running, or its engine job hasn't ended)", run))
	}
	env, err := m.flowEnvFor(inst, s)
	if err != nil {
		return refuse(err.Error())
	}
	return flowCmd{inst: inst, dir: dir, env: env, kind: s.Kind}, true
}

// flowActResult is AnswerFlow's and ResumeFlow's job result: the session the
// command ran for, and how it ended.
type flowActResult struct {
	inst *session.Instance
	err  error
}

// flowActJob runs a flow command for c, the answer or nothing on stdin.
func flowActJob(c flowCmd, stdin string, args []string) any {
	return flowActResult{inst: c.inst, err: runFlowAct(c.dir, c.env, stdin, args...)}
}

// flowAnswerMax is the longest answer AnswerFlow takes, in bytes: the one
// `loom flow run answer` reads from stdin (internal/cli's maxBrief, 48 KiB,
// since a job's argv is capped at 64 KiB). A longer one is refused here, as
// the command would, so no client (the phone's field, the TUI's, a script)
// finds out only from the command's failure.
const flowAnswerMax = 48 << 10

// AnswerFlow answers the open question key of run, a flow run or draft of
// session id's worktree, as its owner: it runs `loom flow <kind> answer <run>
// --from owner --key=<key>` there (kind: the summary's, run or draft) with the
// answer on stdin, so the command (which holds the run's lock) takes the head
// and queues the engine, and refuses an answer to any question but the one its
// sender saw. The Reply comes when the command ends: Err is nil, or the
// command's first stderr line; a session that cannot act for the run is
// refused (ErrRefused) before any command.
//
// A key that flowpipe.ParseKey reads (gate: or ended:) is a pipeline's gate
// instead: run is the pipeline's id, answer a gate word or the first gate's
// note, and answerGate takes it (flow_gates.go). Any other key, a pipeline:
// card's included (it is a card's, never a word's), takes this path and is
// refused here as no run of the session's.
func (m *Model) AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID) {
	if _, _, _, ok := flowpipe.ParseKey(key); ok {
		m.answerGate(id, run, key, answer, req)
		return
	}
	c, ok := m.flowCommand(opAnswerFlow, id, run, false, req)
	if !ok {
		return
	}
	if len(answer) > flowAnswerMax {
		m.refuse(req, id, fmt.Errorf("%s %s: the answer is longer than %d KiB", opAnswerFlow, c.inst.Title, flowAnswerMax>>10))
		return
	}
	args := []string{c.kind, "answer", run, "--from", flowrun.FromOwner, "--key=" + key}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, answer, args) }))
}

// ResumeFlow queues the engine of run, a flow run or draft of session id's
// worktree whose engine is lost, again: it runs `loom flow <kind> resume
// <run>` there, the owner's way after the daemon's own resume did not
// (`--auto`). The Reply comes when the command ends, as AnswerFlow's does.
func (m *Model) ResumeFlow(id InstanceID, run string, req ReqID) {
	c, ok := m.flowCommand(opResumeFlow, id, run, true, req)
	if !ok {
		return
	}
	args := []string{c.kind, "resume", run}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, "", args) }))
}

// DiscussFlow sends text, the owner's message about the open question key of
// run, to the manager, as AnswerFlow sends an answer: it runs `loom flow
// <kind> discuss <run> --key=<key>` in the session's worktree with the text on
// stdin, and the Reply comes when the command ends, which is once the turn is
// queued (card discussion spec §5). A text past flowcore.DiscussMax is
// refused, as the command would.
func (m *Model) DiscussFlow(id InstanceID, run string, key string, text string, req ReqID) {
	c, ok := m.flowCommand(opDiscussFlow, id, run, false, req)
	if !ok {
		return
	}
	if len(text) > flowcore.DiscussMax {
		m.refuse(req, id, fmt.Errorf("%s %s: the message is longer than %d KiB", opDiscussFlow, c.inst.Title, flowcore.DiscussMax>>10))
		return
	}
	args := []string{c.kind, "discuss", run, "--key=" + key}
	m.spawn(m.track(req, id, func() any { return flowActJob(c, text, args) }))
}

// deliverFlowAct asks for a fresh look at the session's flows once a command
// ended, whatever came of it: a command that failed late may have changed the
// run. The Reply is deliverTracked's.
func (m *Model) deliverFlowAct(r flowActResult) {
	if r.err != nil && m.cause == 0 {
		// No Reply carries the failure: a request with no ReqID asked for none.
		log.For("core").Warn("flow.act_failed", "err", r.err)
	}
	if m.holding(r.inst) == nil {
		return
	}
	m.wantFlowLook(r.inst)
}

// pipelineCardOf is the card of s's pipeline, or nil when it has none and the
// engine's own card shows: pipeline-unreadable when PipelineErr is set (ahead
// of everything), gate-draft for a submitted record, gate-run for a drafted
// one, and pipeline-ended for an ended, undismissed one whose plan still shows
// the pipeline's own engine. A newer record, a cancelled or dismissed one, a
// drafting or running one and one of another session (rec.Session is not id:
// answerGate refuses its words from any session but the design session's, so
// a card offered elsewhere would answer into a refusal) have none. Failure,
// the last gate action's, is the last line of every card but the unreadable
// one.
func (fs *flowState) pipelineCardOf(id InstanceID, s flowview.Summary) *FlowCard {
	if s.PipelineErr != "" {
		return &FlowCard{
			Run: strings.TrimSuffix(filepath.Base(s.PipelinePath), ".json"), Key: flowpipe.UnreadableKey(s.PipelinePath),
			Kind: FlowCardPipelineUnreadable, Paths: []string{s.PipelinePath},
			Text: fmt.Sprintf("The pipeline record %s can't be used: %s. Nothing moves until it is fixed by hand.", s.PipelinePath, s.PipelineErr),
		}
	}
	rec := s.Pipeline
	if rec == nil || rec.Newer() || rec.Session != uint64(id) {
		return nil
	}
	card := &FlowCard{Run: rec.ID}
	switch {
	case rec.State == flowpipe.StateSubmitted:
		card.Kind, card.Key, card.Text = FlowCardGateDraft, flowpipe.GateKey(rec.ID, flowpipe.StateSubmitted), s.GateText
		card.Words, card.FreeText = []string{flowpipe.WordApprove, flowpipe.WordCancel}, true
	case rec.State == flowpipe.StateDrafted:
		card.Kind, card.Key, card.Text = FlowCardGateRun, flowpipe.GateKey(rec.ID, flowpipe.StateDrafted), s.GateText
		card.Words = []string{flowpipe.WordStart, flowpipe.WordCancel}
	case rec.State == flowpipe.StateEnded && !rec.Dismissed && s.EnginePipeline == rec.ID:
		card.Kind, card.Key, card.Text = FlowCardPipelineEnded, flowpipe.EndedKey(rec.ID), fs.endedText(s)
		card.Words, card.Paths = []string{flowpipe.WordDone}, []string{rec.Plan, s.PipelinePath}
	default:
		return nil
	}
	if rec.Failure != "" {
		if card.Text != "" {
			card.Text += "\n"
		}
		card.Text += "the last action failed: " + rec.Failure
	}
	return card
}

// runBudgetRe finds the run figure of a skeleton's budget line.
var runBudgetRe = regexp.MustCompile(`\brun (\$\d+(?:\.\d+)?)`)

// endedText is the body of an ended pipeline's card: its outcome, plan and
// record, for a run's outcome the cost against the budget's run figure when
// the board has priced the run, and for a part N of M with N below M the next
// part.
func (fs *flowState) endedText(s flowview.Summary) string {
	rec := s.Pipeline
	lines := []string{"Outcome: " + rec.Outcome, "Plan: " + rec.Plan, "Record: " + s.PipelinePath}
	if strings.HasPrefix(rec.Outcome, "run ") {
		switch pr, ok := fs.priced[s.Run]; {
		case !ok || s.Run == "" || pr.p == nil || pr.err != "":
			lines = append(lines, "Cost: not priced yet")
		default:
			cost := fmt.Sprintf("Cost: $%.2f", pr.p.Total.USD) + flowcore.PartialNote(pr.p.UnpricedModels)
			if m := runBudgetRe.FindStringSubmatch(rec.Budget); m != nil {
				cost += " against a budget of " + m[1]
			}
			lines = append(lines, cost)
		}
	}
	var n, of int
	if _, err := fmt.Sscanf(rec.Part, "%d of %d", &n, &of); err == nil && n < of {
		lines = append(lines, fmt.Sprintf("Next: merge this part, then start a design session for part %d of %d.", n+1, of))
	}
	return strings.Join(lines, "\n")
}
