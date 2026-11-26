package flowdraft

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// The bounds of a draft (spec P11).
const (
	// maxRounds is how many rounds a managed question has: the fifth takes
	// only stop or continue, with no manager call.
	maxRounds = 5
	// maxGapPasses is how many passes of answers a wave's drafters get.
	maxGapPasses = 3
)

// engine is one pass of the draft procedure over a state.
type engine struct {
	st      *State
	fx      Effects
	core    *flowcore.Engine
	judge   *flowcore.Judge
	profile string

	// drafters is each story's latest drafter step and its report, this pass.
	drafters map[string]*drafterRun
	// reviewFile is the text of findings/skeleton.md before the settlement.
	reviewFile string
	// splits are the splits the settlement accepted.
	splits []Split
}

// drafterRun is a story's drafter step and the report it ended with.
type drafterRun struct {
	name   string
	report flowcore.Report
}

// newEngine is an engine over st; the effects it asks for are fx's.
func newEngine(st *State, fx Effects) *engine {
	e := &engine{st: st, fx: fx, drafters: map[string]*drafterRun{}}
	e.core = flowcore.New(&st.Common, fx, flowcore.Hooks{Save: func() error { return fx.Save(st) }})
	return e
}

// start runs the procedure and ends the state: the end of a pass that ran
// off the end of the procedure is a done draft, and a pass that parked is
// left parked, as flowrun.Run leaves it.
func (e *engine) start() error {
	st := e.st
	st.Status, st.Question, st.Why = flowcore.Running, nil, ""
	st.Phase, st.Notes, st.Findings = "", nil, nil
	err := e.core.Run(func(t *flowcore.Track) error { return nil })
	switch {
	case errors.Is(err, flowcore.ErrParked):
		return nil
	case errors.Is(err, flowcore.ErrStopped):
		return e.end(flowcore.Stopped)
	case err != nil:
		return err
	}
	return e.end(flowcore.Done)
}

// end sets the state's final status and its end time, when it has none, and
// saves it.
func (e *engine) end(status string) error {
	e.st.Status, e.st.Question = status, nil
	if e.st.End == "" {
		e.st.End = time.Now().UTC().Format(time.RFC3339)
	}
	return e.fx.Save(e.st)
}

var _ = fmt.Sprint
var _ = slices.Contains[[]string]
var _ = strings.Join
