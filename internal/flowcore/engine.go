package flowcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/sched"
)

// Report is an agent run's end, as 3a's record holds it.
type Report struct {
	Status   string `json:"status"` // DONE, DONE_WITH_CONCERNS, NEEDS_CONTEXT, BLOCKED, TURN_CAP, USAGE_LIMIT, failed, cancelled
	Text     string `json:"text,omitempty"`
	Question string `json:"question,omitempty"`
	Path     string `json:"path,omitempty"` // report.md
	Why      string `json:"why,omitempty"`
	Limit    *Limit `json:"limit,omitempty"` // at USAGE_LIMIT: which limit, and when it resets
}

// Done reports whether the agent run ended with a report that says it did
// its work: DONE or DONE_WITH_CONCERNS.
func (r Report) Done() bool { return r.Status == "DONE" || r.Status == "DONE_WITH_CONCERNS" }

// Scope is what an agent's package rules cover (package rules spec
// §2.1): the plan's paths for it, and the files Base..Head changed, which
// the CLI lists. No Base, no diff.
type Scope struct {
	Files []string `json:"files,omitempty"`
	Base  string   `json:"base,omitempty"`
	Head  string   `json:"head,omitempty"`
}

// Effects is everything the engines do outside their state that both of
// them do. Every wait is the effect's: Agent and Resume return once the run
// they start, or follow, has ended.
type Effects interface {
	AgentStarted(name string) (bool, error)
	// Agent starts agent run name in dir ("" for the session's worktree;
	// parallel pairs spec §5.3), with the package rules sc covers, or
	// follows it.
	Agent(dir, name, role, effort, brief string, sc Scope) (Report, error)
	// Resume answers the ended agent run name with text, or follows the
	// answer already queued with that text.
	Resume(name, text string) (Report, error)
	Head(dir string) (string, error)
	// Manager starts or follows the flow:manager agent run name in the
	// session's worktree with brief (the judge step, spec §4). The judge
	// appends name to Common.Agents and saves before it calls Manager, so a
	// cancel, the record and the board see the run; there is no tree check.
	Manager(name, brief string) (Report, error)
	// Advisor is Manager for a step that may edit nothing (Judge.Advise):
	// the same agent and spec prefix, with no plan named for its guard, so
	// the guard refuses every write, on a resume too.
	Advisor(name, brief string) (Report, error)
	// Answers is the text under the spec's `## Answers` heading, or "" when
	// it has none.
	Answers() (string, error)
	// AmendSpec appends entry on a line of its own under the spec's
	// `## Answers` heading, adding the heading at the file's end when it is
	// missing, and changes nothing when the section already holds entry as a
	// whole line.
	AmendSpec(entry string) error
	// Dirty is the repo-relative paths `git status --porcelain=v1 -z
	// --untracked-files=all` lists in the session's worktree, both paths of a
	// rename or a copy.
	Dirty() ([]string, error)
	// Commit commits the repo-relative path (Common.Plan or Common.Spec)
	// alone by pathspec with subject, never with --no-verify. A path with
	// nothing to commit gives Committed{Head: the current HEAD} and no error,
	// so a replayed commit is idempotent.
	Commit(path string, subject string) (Committed, error)
}

// LimitWaitWithin is how far off a usage limit's reset may be, from when
// the agent stopped on it, for the engine to retry the step on its own
// (usage-limit hold spec §3): any 5-hour window's. A reset further away, or
// an unknown one, asks the manager.
const LimitWaitWithin = 6 * time.Hour

// APIRetries is how many times the engine resumes an agent run that ended
// on an API error (AgentAPIError) before it asks the manager.
const APIRetries = 2

var (
	// ErrParked is the outcome of a run that parked on a question.
	ErrParked = errors.New("the run parked")
	// ErrStopped is the outcome of a run whose manager answered stop.
	ErrStopped = errors.New("the manager stopped the run")
	// ErrClosed is what a track that waited finds when the run closed
	// meanwhile: it returns at once, touching nothing.
	ErrClosed = errors.New("the run closed while this track waited")
)

var notName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// StoryPrefix is story id as a name part: s<id>, every character outside
// [A-Za-z0-9._-] made -.
func StoryPrefix(id string) string { return "s" + notName.ReplaceAllString(id, "-") }

// Hooks are what a host of the engine does that is its own. Each field is a
// function the engine calls under its lock, with the track it is working on;
// a nil field does nothing, except Save, which a host always sets.
type Hooks struct {
	// Save writes the host's state.
	Save func() error
	// Asked is called as a question is asked, before anything else is done
	// with it: it sets q.Story and counts the question when counted is true
	// (a question the engine asks inside another's judgement is not counted).
	Asked func(t *Track, q *Question, counted bool)
	// Note is where a track's note goes; nil appends to Common.Notes.
	Note func(t *Track, line string)
	// QuestionAt is the head a parked question records; nil is t.Head.
	QuestionAt func(t *Track) string
	// CheckTree is the tree check before a fresh dispatch of agent run name,
	// which the engine makes only when AgentStarted says the run has not
	// started. A replay that skips it takes the head it took from the memo
	// (Track.Retake).
	CheckTree func(t *Track, name string) error
	// Judge is the manager's answer to q, or "" with q's Ask, Reading,
	// Recommend and Paths filled in for the owner; nil parks every question.
	// It is called for every question of a track that is not forked, and
	// never for a forked one.
	Judge func(t *Track, q *Question) (string, error)
	// Replayed is called when a question's answer comes from the memo, on a
	// track that is not forked.
	Replayed func(t *Track, q Question, a string) error
	// Stepped is called when a waited step ends without error.
	Stepped func()
}

// Engine is the generic half of a replaying engine: the memo, the step
// names, the lock, the first outcome, the tracks. A host builds one with New
// and runs its procedure on the main track with Run. Every step has a
// deterministic name and a memoized result, so a restarted engine runs the
// procedure again and only the first unfinished step does anything.
type Engine struct {
	st *Common
	fx Effects
	h  Hooks

	seq       map[string]int // attempts at each name prefix, this pass
	resumes   map[string]int // resumes of each agent run, this pass
	limits    map[string]int // usage limits each agent run stopped on, this pass
	apiErrors map[string]int // API errors each agent run ended on, this pass
	// lastReset is the reset of the last usage limit each agent run stopped
	// on, this pass.
	lastReset map[string]time.Time

	// mu is held by whichever track runs engine code. A track lets go of it
	// only while it waits (Wait), so another track can run meanwhile
	// (parallel pairs spec §5.3).
	mu      sync.Mutex
	closed  bool  // the run parked, stopped, ended or failed: no track touches the state again
	outcome error // what closed it: nil when the main track ended
	over    chan struct{}
	wg      sync.WaitGroup // the tracks' goroutines, which Drain waits for
}

// New is an engine over st that does its outside work through fx and asks h
// for what is its host's.
func New(st *Common, fx Effects, h Hooks) *Engine {
	return &Engine{st: st, fx: fx, h: h, seq: map[string]int{}, resumes: map[string]int{}, limits: map[string]int{},
		apiErrors: map[string]int{}, lastReset: map[string]time.Time{}, over: make(chan struct{})}
}

// Run runs main on the main track, in the session's worktree at the state's
// base, under the lock, and returns the run's first outcome: nil when main
// returned nil, ErrParked, ErrStopped, or the error. A track still waiting on
// a job finds the run closed when it wakes, and touches nothing; Drain waits
// for it. Run changes no field of the state: the host resets it before and
// ends it after.
func (e *Engine) Run(main func(t *Track) error) error {
	t := e.NewTrack("", e.st.Base)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.mu.Lock()
		defer e.mu.Unlock()
		e.Finish(main(t))
	}()
	<-e.over
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.outcome
}

// Closed is closed once the run has closed (parked, stopped, ended or failed):
// a track waiting on something only another goroutine of the engine ends
// selects on it too, since that goroutine's Go is skipped on a closed run.
func (e *Engine) Closed() <-chan struct{} { return e.over }

// Finish closes the run with err, its first outcome (nil: the main track
// ended); a later outcome changes nothing. It is called under the lock.
func (e *Engine) Finish(err error) {
	if e.closed {
		return
	}
	e.closed, e.outcome = true, err
	close(e.over)
}

// Wait runs fn, which waits on a job or a track, without the engine's lock.
// It is ErrClosed when the run closed meanwhile; the caller then returns at
// once, touching nothing. A fn that ended without error is a step ended
// (Hooks.Stepped).
func (e *Engine) Wait(fn func() error) error {
	err := e.idle(fn)
	if err == nil && e.h.Stepped != nil {
		e.h.Stepped()
	}
	return err
}

// idle is Wait without the step it ends.
func (e *Engine) idle(fn func() error) error {
	e.mu.Unlock()
	err := fn()
	e.mu.Lock()
	if e.closed {
		return ErrClosed
	}
	return err
}

// Go runs fn on a goroutine of its own, under the lock, unless the run has
// closed by the time it gets it; a non-nil error closes the run with it. The
// run engine's lane track runs on it.
func (e *Engine) Go(fn func() error) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.closed {
			return
		}
		if err := fn(); err != nil {
			e.Finish(err)
		}
	}()
}

// Drain blocks until every goroutine the engine started (Run's main track,
// Go, Each's forks) has ended. Run returns at the first outcome with tracks
// still waking, so a test that starts another run on the same fake waits
// here first.
func (e *Engine) Drain() { e.wg.Wait() }

// NewTrack is a track that runs agents in dir ("" for the session's
// worktree), with head the head last recorded.
func (e *Engine) NewTrack(dir string, head string) *Track {
	return &Track{Engine: e, Dir: dir, Head: head}
}

// Recall unmarshals key's memoized result into v.
func (e *Engine) Recall(key string, v any) bool {
	raw, ok := e.st.Memo[key]
	return ok && json.Unmarshal(raw, v) == nil
}

// Remember memoizes v under key and saves the state.
func (e *Engine) Remember(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if e.st.Memo == nil {
		e.st.Memo = map[string]json.RawMessage{}
	}
	e.st.Memo[key] = raw
	return e.h.Save()
}

// Next is the name of prefix's next attempt this pass: <id>-<prefix><k>.
func (e *Engine) Next(prefix string) string {
	e.seq[prefix]++
	return fmt.Sprintf("%s-%s%d", e.st.ID, prefix, e.seq[prefix])
}

// Track is one line of the engine's work (parallel pairs spec §5.3): the
// main track in the session's worktree, or another running agents in a
// worktree of its own. Head, Dir and Cur are the host's to read and set.
type Track struct {
	*Engine
	Head string // the head last recorded
	Dir  string // the worktree it runs agents in; "" for the session's
	Cur  string // the story in hand, "" outside one

	forked bool     // made by Each
	notes  []string // a forked track's notes, which Each appends to its caller's in index order
}

// Note adds a line to the run's notes, or hands it to Hooks.Note.
func (t *Track) Note(line string) {
	switch {
	case t.forked:
		t.notes = append(t.notes, line)
	case t.h.Note != nil:
		t.h.Note(t, line)
	default:
		t.st.Notes = append(t.st.Notes, line)
	}
}

// HeadAt is HEAD in the track's dir, memoized under key, which becomes the
// head last recorded.
func (t *Track) HeadAt(key string) (string, error) {
	var h string
	if !t.Recall("head:"+key, &h) {
		var err error
		if h, err = t.fx.Head(t.Dir); err != nil {
			return "", err
		}
		if err := t.Remember("head:"+key, h); err != nil {
			return "", err
		}
	}
	t.Head = h
	return h, nil
}

// Ask is the answer to q, or parks the run on it, and counts it (Hooks.Asked).
// A question goes to the host's judge first (Hooks.Judge); the rest park for
// the owner.
func (t *Track) Ask(q Question) (string, error) { return t.question(q, true) }

// AskNested is Ask for a question the engine asks inside another's
// judgement or recording (the judge's tree-moved and commit-failed): the
// question it sits in is the one counted. A pass that replays the judged
// question from its memo skips the nested ones, so counting them would make
// the record's count depend on which pass the run ended on.
func (t *Track) AskNested(q Question) (string, error) { return t.question(q, false) }

// question is Ask and AskNested; counted says whether it counts.
func (t *Track) question(q Question, counted bool) (string, error) {
	if t.h.Asked != nil {
		t.h.Asked(t, &q, counted)
	}
	var a string
	if t.Recall("q:"+q.Key, &a) {
		if !t.forked && t.h.Replayed != nil {
			if err := t.h.Replayed(t, q, a); err != nil {
				return "", err
			}
		}
		return a, nil
	}
	if !t.forked && t.h.Judge != nil {
		a, err := t.h.Judge(t, &q)
		if err != nil {
			return "", err
		}
		if a != "" {
			return a, nil
		}
	}
	if t.forked && t.st.Question != nil {
		return "", ErrParked // an earlier fork's question is the one the owner sees
	}
	q.At = t.questionAt()
	t.st.Question, t.st.Status = &q, Parked
	if err := t.h.Save(); err != nil {
		return "", err
	}
	return "", ErrParked
}

// questionAt is the head a question records when it parks.
func (t *Track) questionAt() string {
	if t.h.QuestionAt != nil {
		return t.h.QuestionAt(t)
	}
	return t.Head
}

// Answered records answer as q's answer, from from (FromSpec, FromOwner or
// FromManager), and saves; q.At is the head the host's QuestionAt says. A
// question already open (an earlier fork's, parked for the owner) stays open
// and the run stays parked: the answer is recorded beside it, and only the
// owner's answer to it closes it.
func (t *Track) Answered(q Question, answer string, from string) error {
	q.At = t.questionAt()
	open, status := t.st.Question, t.st.Status
	t.st.Question, t.st.Status = &q, Parked
	err := t.st.Answer(answer, "", from, "")
	if open != nil {
		t.st.Question, t.st.Status = open, status
	}
	if err != nil {
		return err
	}
	return t.h.Save()
}

// Policy is q's answer when the engine answers it by policy, without
// parking: word, recorded as the manager's (spec §6), or the answer already
// recorded.
func (t *Track) Policy(q Question, word string) (string, error) {
	if t.h.Asked != nil {
		t.h.Asked(t, &q, false)
	}
	var a string
	if t.Recall("q:"+q.Key, &a) {
		return a, nil
	}
	return word, t.Answered(q, word, FromManager)
}

// Retake sets the head the tree check before step name took, when it took
// one (a continue, or spec and plan commits it adopted), again on a replay
// that skips the check, and leaves the note an adoption makes (spec §5.7).
func (t *Track) Retake(name string) {
	var h string
	if t.Recall("head:tree:"+name, &h) {
		t.Head = h
	}
	if t.Recall("head:adopt:"+name, &h) {
		t.Head = h
		t.Note(fmt.Sprintf("took the spec and plan commits up to %s before %s", Short(h), name))
	}
}

// Short is a commit's first nine characters, for a note.
func Short(sha string) string {
	if len(sha) > 9 {
		return sha[:9]
	}
	return sha
}

// Agent is agent run name's report: memoized, followed when it exists, else
// started after the host's tree check (Hooks.CheckTree), and past any usage
// limit or API error it stops on (outlast).
func (t *Track) Agent(name, role, effort, brief string, sc Scope) (Report, error) {
	var r Report
	if t.Recall("agent:"+name, &r) {
		return t.outlast(name, r)
	}
	started, err := t.fx.AgentStarted(name)
	if err != nil {
		return r, err
	}
	if !started && t.h.CheckTree != nil {
		if err := t.h.CheckTree(t, name); err != nil {
			return r, err
		}
	}
	t.Retake(name)
	if !slices.Contains(t.st.Agents, name) {
		t.st.Agents = append(t.st.Agents, name)
		if err := t.h.Save(); err != nil {
			return r, err
		}
	}
	if err := t.Wait(func() (err error) { r, err = t.fx.Agent(t.Dir, name, role, effort, brief, sc); return err }); err != nil {
		return r, err
	}
	if err := t.Remember("agent:"+name, r); err != nil {
		return r, err
	}
	return t.outlast(name, r)
}

// Resume is the report of name resumed with text (planning amendment 13),
// past any usage limit it stops on (outlast).
func (t *Track) Resume(name, text string) (Report, error) {
	r, err := t.resumeOnce(name, text)
	if err != nil {
		return r, err
	}
	return t.outlast(name, r)
}

// outlast retries name past each usage limit it stops on (usage-limit hold
// spec §3), and is its report once it ends otherwise. A reset within
// LimitWaitWithin of the stop is waited out with a note: the retry's job
// waits in the queue, which holds the account's agents until the reset. A
// reset further away is waited out as a policy (spec §6): the question is
// answered wait, recorded as the manager's, with no park. An unknown reset,
// or the reset the run's last limit named (its retry ran unheld), parks for
// the owner: wait retries the same way, stop stops. The retry resumes the
// run's session (the CLI starts the run again from its brief when it has
// none), with a text of its own for each limit, so a follow after a restart
// never takes one retry for another.
//
// An API error (AgentAPIError: an overload, a Cloudflare 403, a dropped
// connection) is no broken agent either: it is resumed on its own, with a
// note, up to APIRetries times, the CLI pausing before each; past them the
// report goes back as it ended, and its caller asks the manager about it as
// about any failure (the 2026-11-20 retro: four Cloudflare 403s each became
// a question).
func (t *Track) outlast(name string, r Report) (Report, error) {
	for {
		var text string
		switch r.Status {
		case AgentUsageLimit:
			t.limits[name]++
			n := t.limits[name]
			l := Limit{}
			if r.Limit != nil {
				l = *r.Limit
			}
			window := sched.WindowLabel(l.Window)
			when := sched.ResetText(l.Resets, l.At)
			// The same reset twice means the retry ran before it: the queue did
			// not hold it (a daemon that keeps no hold), so a further retry would
			// only be refused again, every few seconds until the reset.
			again := !l.Resets.IsZero() && l.Resets.Equal(t.lastReset[name])
			t.lastReset[name] = l.Resets
			if !again && !l.Resets.IsZero() && l.Resets.Sub(l.At) <= LimitWaitWithin {
				t.Note(fmt.Sprintf("%s: usage limit (%s), waiting for the reset at %s", name, window, when))
			} else {
				text := fmt.Sprintf("%s stopped on the account's usage limit (%s limit, resets %s)", name, window, when)
				if again {
					text += ", again before that reset: the queue did not hold its retry"
				}
				q := Question{Key: fmt.Sprintf("limit:%s:%d", name, n), Kind: KindUsageLimit, Text: text}
				var a string
				var err error
				if !again && !l.Resets.IsZero() { // a known reset that was not hit before: waiting is the policy
					a, err = t.Policy(q, WordWait)
				} else {
					a, err = t.Ask(q)
				}
				if err != nil {
					return r, err
				}
				if a == WordStop {
					return r, ErrStopped
				}
			}
			text = fmt.Sprintf("The usage limit that stopped you has reset (retry %d). Continue from where you stopped.", n)
		case AgentAPIError:
			t.apiErrors[name]++
			n := t.apiErrors[name]
			if n > APIRetries {
				return r, nil
			}
			t.Note(fmt.Sprintf("%s: the API failed, resuming it (retry %d of %d): %s", name, n, APIRetries, r.Why))
			text = fmt.Sprintf("The API failed and stopped you (retry %d): %s. Continue from where you stopped.", n, r.Why)
		default:
			return r, nil
		}
		var err error
		if r, err = t.resumeOnce(name, text); err != nil {
			return r, err
		}
	}
}

// resumeOnce is the report of name resumed with text, memoized.
func (t *Track) resumeOnce(name, text string) (Report, error) {
	t.resumes[name]++
	key := fmt.Sprintf("resume:%s:%d", name, t.resumes[name])
	var r Report
	if t.Recall(key, &r) {
		return r, nil
	}
	if err := t.Wait(func() (err error) { r, err = t.fx.Resume(name, text); return err }); err != nil {
		return r, err
	}
	return r, t.Remember(key, r)
}

// Settle answers name's NEEDS_CONTEXT questions until it reports otherwise.
func (t *Track) Settle(name string, r Report) (Report, error) {
	for n := 1; r.Status == "NEEDS_CONTEXT"; n++ {
		a, err := t.Ask(Question{Key: fmt.Sprintf("ctx:%s:%d", name, n), Kind: KindNeedsContext, Text: r.Question, Paths: reportPaths(r.Path)})
		if err != nil {
			return r, err
		}
		if r, err = t.Resume(name, a); err != nil {
			return r, err
		}
	}
	return r, nil
}

// reportPaths is a report's path as a question's Paths: none when it has
// none.
func reportPaths(p string) []string {
	if p == "" {
		return nil
	}
	return []string{p}
}

// Failed asks the manager about name's failure, and is the decision the
// retry takes: "" for a plain retry, else the manager's text, for the next
// attempt's brief (feedback thread 12).
func (t *Track) Failed(name string, r Report) (string, error) {
	why := r.Why
	if why == "" {
		why = "it reported " + r.Status
	}
	a, err := t.Ask(Question{Key: "failed:" + name, Kind: KindAgentFailed, Text: name + " ended without a usable report: " + why, Paths: reportPaths(r.Path)})
	switch {
	case err != nil:
		return "", err
	case a == WordStop:
		return "", ErrStopped
	case a == WordRetry:
		return "", nil
	}
	return a, nil
}

// Forked reports whether t was made by Each. A forked track's questions never
// reach Hooks.Judge or Hooks.Replayed, and it keeps its notes for Each.
func (t *Track) Forked() bool { return t.forked }

// Each runs fn once for each i from 0 to n-1, each on a forked track of its
// own that starts where t is (Head, Dir, Cur), all at once, each under the
// engine's lock while it runs engine code and letting go of it only in a
// wait, as a lane does. t lets go of the lock while it waits for them. It
// returns when all have ended, with the first non-nil error in index order,
// after appending the forks' notes to t's in index order; a run that is
// closed, before or while they run, is ErrClosed, with nothing appended.
//
// A forked track's Ask never reaches Hooks.Judge: the manager runs in the
// session's worktree beside the forks' agents. Its question parks for the
// owner, and only the first fork's does: a second would overwrite the card
// the owner sees, so a fork that asks with a question already open returns
// ErrParked and asks again on the next pass, from its memo. A fork's step
// names come from a prefix only it uses, or are taken before Each.
func (t *Track) Each(n int, fn func(i int, t *Track) error) error {
	e := t.Engine
	if e.closed {
		return ErrClosed
	}
	forks := make([]*Track, n)
	errs := make([]error, n)
	var all sync.WaitGroup
	all.Add(n)
	for i := range forks {
		forks[i] = &Track{Engine: e, Head: t.Head, Dir: t.Dir, Cur: t.Cur, forked: true}
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			defer all.Done()
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.closed {
				errs[i] = ErrClosed
				return
			}
			errs[i] = fn(i, forks[i])
		}()
	}
	if err := e.idle(func() error { all.Wait(); return nil }); err != nil {
		return err
	}
	for _, f := range forks {
		for _, line := range f.notes {
			t.Note(line)
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
