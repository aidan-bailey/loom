package flowcore

import "sync"

// fakeFX is Effects scripted per agent run. Agent and Resume are called with
// the engine's lock let go of, from several tracks at once, so every field
// is guarded by mu.
type fakeFX struct {
	mu      sync.Mutex
	started map[string]bool     // AgentStarted: the run exists already
	reports map[string]Report   // Agent's report by run name; DONE when there is none
	resumes map[string][]Report // what Resume returns for a run, in order; DONE once it is empty
	head    string              // Head's answer
	headDir string              // the dir Head was last asked about
	ran     []string            // the runs Agent was called for, in call order
	ranIn   map[string]string   // the dir each of them ran in
	resumed []string            // "<name>: <text>" for each Resume
	entered chan string         // when set, Agent sends its run's name here before it returns
	release chan struct{}       // when set, Agent waits for it to close after it has entered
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
	f.resumed = append(f.resumed, name+": "+text)
	if q := f.resumes[name]; len(q) > 0 {
		f.resumes[name] = q[1:]
		return q[0], nil
	}
	return done, nil
}

func (f *fakeFX) Head(dir string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headDir = dir
	return f.head, nil
}

func (f *fakeFX) Manager(name, brief string) (Report, error) { return done, nil }
func (f *fakeFX) Answers() (string, error)                   { return "", nil }
func (f *fakeFX) AmendSpec(entry string) error               { return nil }
func (f *fakeFX) Dirty() ([]string, error)                   { return nil, nil }

func (f *fakeFX) Commit(path, subject string) (Committed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
