package flowcore

import (
	"fmt"
	"slices"
	"strings"
	"sync"
)

// fakeFX is Effects scripted per agent run. Agent and Resume are called with
// the engine's lock let go of, from several tracks at once, so every field
// is guarded by mu.
type fakeFX struct {
	mu       sync.Mutex
	started  map[string]bool     // AgentStarted: the run exists already
	reports  map[string]Report   // Agent's report by run name; DONE when there is none
	resumes  map[string][]Report // what Resume returns for a run, in order; DONE once it is empty
	head     string              // Head's answer
	headDir  string              // the dir Head was last asked about
	ran      []string            // the runs Agent was called for, in call order
	ranIn    map[string]string   // the dir each of them ran in
	resumed  []string            // "<name>: <text>" for each Resume
	followed map[string]Report   // the report each resume text got, which the same text gets again
	entered  chan string         // when set, Agent sends its run's name here before it returns
	release  chan struct{}       // when set, Agent waits for it to close after it has entered
	// The judge's effects (spec §4, §5): a manager run's report by name (OWNER
	// with no text when there is none), the brief it first got, the runs in
	// the order they started, and what the step changes as it starts.
	managers  map[string]Report
	mgrBriefs map[string]string
	mgrRan    []string
	advised   []string // the runs Advisor started, read-only, in the order they started
	onManager func(name string)
	latest    map[string]Report // the report of each manager run's last fresh resume: what following the run gives
	specLines []string          // the spec's answers, each entry once
	paths     []string          // Dirty's answer: the paths changed in the worktree
	refuse    int               // commits a hook refuses before one succeeds
	committed []string          // "<path>: <subject>" of each commit made
}

func newFake() *fakeFX {
	return &fakeFX{started: map[string]bool{}, reports: map[string]Report{}, resumes: map[string][]Report{}, ranIn: map[string]string{}, head: "h0"}
}

var done = Report{Status: "DONE", Text: "STATUS: DONE"}

func (f *fakeFX) AgentStarted(name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started[name], nil
}

func (f *fakeFX) Agent(dir, name, role, effort, brief string, sc Scope) (Report, error) {
	f.mu.Lock()
	f.ran = append(f.ran, name)
	f.ranIn[name] = dir
	r, ok := f.reports[name]
	entered, release := f.entered, f.release
	f.mu.Unlock()
	if entered != nil {
		entered <- name
	}
	if release != nil {
		<-release
	}
	if !ok {
		r = done
	}
	return r, nil
}

func (f *fakeFX) Resume(name, text string) (Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.followed[name+": "+text]; ok {
		return r, nil // the answer is already queued with that text: follow it
	}
	f.resumed = append(f.resumed, name+": "+text)
	r := done
	if q := f.resumes[name]; len(q) > 0 {
		f.resumes[name] = q[1:]
		r = q[0]
	}
	if f.followed == nil {
		f.followed = map[string]Report{}
	}
	f.followed[name+": "+text] = r
	if f.latest == nil {
		f.latest = map[string]Report{}
	}
	f.latest[name] = r // following the run now gives this report (Manager)
	return r, nil
}

func (f *fakeFX) Head(dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headDir = dir
	return f.head, nil
}

// script sets manager run name's report.
func (f *fakeFX) script(name string, r Report) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.managers == nil {
		f.managers = map[string]Report{}
	}
	f.managers[name] = r
}

// touch marks path changed in the worktree.
func (f *fakeFX) touch(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touched(path)
}

// touched is touch with f.mu held.
func (f *fakeFX) touched(path string) {
	if !slices.Contains(f.paths, path) {
		f.paths = append(f.paths, path)
	}
}

// Manager starts, or follows, manager run name: the first call for a name
// keeps its brief and runs onManager, a later one follows the same run, as
// the real effect does, to its latest report (the last resume's, when it has
// been resumed).
func (f *fakeFX) Manager(name, brief string) (Report, error) {
	f.mu.Lock()
	first := !slices.Contains(f.mgrRan, name)
	if first {
		if f.mgrBriefs == nil {
			f.mgrBriefs = map[string]string{}
		}
		f.mgrBriefs[name] = brief
		f.mgrRan = append(f.mgrRan, name)
	}
	hook := f.onManager
	r, ok := f.managers[name]
	if l, resumed := f.latest[name]; resumed {
		r, ok = l, true
	}
	f.mu.Unlock()
	if first && hook != nil {
		hook(name)
	}
	if !ok {
		r = Report{Status: "DONE", Text: "OWNER:\nSTATUS: DONE"}
	}
	if r.Path == "" {
		r.Path = "/reports/" + name
	}
	return r, nil
}

// Advisor is Manager for a read-only advice step, which it also lists in
// advised, once.
func (f *fakeFX) Advisor(name, brief string) (Report, error) {
	f.mu.Lock()
	if !slices.Contains(f.advised, name) {
		f.advised = append(f.advised, name)
	}
	f.mu.Unlock()
	return f.Manager(name, brief)
}

func (f *fakeFX) Answers() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.specLines, "\n"), nil
}

// AmendSpec adds entry once, and leaves the spec file changed.
func (f *fakeFX) AmendSpec(entry string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.specLines, entry) {
		f.specLines = append(f.specLines, entry)
		f.touched("s.md")
	}
	return nil
}

func (f *fakeFX) Dirty() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths), nil
}

// Commit commits path: nothing to commit gives the current HEAD, a hook's
// refusal (refuse) no head, and a commit moves HEAD to c<n>.
func (f *fakeFX) Commit(path, subject string) (Committed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.Index(f.paths, path)
	if i < 0 {
		return Committed{Head: f.head}, nil
	}
	if f.refuse > 0 {
		f.refuse--
		return Committed{Refused: "hook: no"}, nil
	}
	f.paths = slices.Delete(f.paths, i, i+1)
	f.committed = append(f.committed, path+": "+subject)
	f.head = fmt.Sprintf("c%d", len(f.committed))
	return Committed{Head: f.head}, nil
}

// agentsRun is the runs Agent was called for, in call order.
func (f *fakeFX) agentsRun() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ran...)
}

// resumedWith is "<name>: <text>" for each Resume, in call order.
func (f *fakeFX) resumedWith() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.resumed...)
}
