package web

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/sched"
)

// The flow routes (spec docs/superpowers/specs/2026-11-09-flow-visualisation-design.md
// §5): a session's flow board (GET …/flow?plan=), every session's flows and
// the host's past runs (GET /api/v1/flows), and one of a flow's documents
// as its tree (GET …/flow/doc?plan=&doc=). Each is a Core read answered by
// Reply; the screens draw what they answer and act on nothing.

// The bounds of a flow request's query, and of a document's tree.
const (
	maxPlanQuery = 4096
	maxDocQuery  = 256
	docTreeNodes = 40000
)

// flowSummaryJSON is a flow as the fleet chip and the Flows screen read it
// (core.FlowSummary). Status is "lost" when the run says it runs and its
// engine has ended; Spent is null until the run has been priced.
type flowSummaryJSON struct {
	Plan       string           `json:"plan"`
	Spec       string           `json:"spec"`
	Title      string           `json:"title"`
	Part       string           `json:"part"`
	Stage      flowStageName    `json:"stage"`
	Status     flowStatus       `json:"status"`
	Kind       flowKind         `json:"kind"`
	Run        string           `json:"run"`
	Done       int              `json:"done"`
	Total      int              `json:"total"`
	Drafted    int              `json:"drafted"`
	Asks       flowQuestionKind `json:"asks"`
	Phase      string           `json:"phase"`
	Updated    string           `json:"updated"`
	Unreadable string           `json:"unreadable"`
	Spent      *float64         `json:"spent"`
	// Replying says the manager is replying on the flow's card: its change
	// is what reads a board again when a reply lands (flowKey).
	Replying bool `json:"replying"`
	// Pipeline is the plan's pipeline record, null when it has none.
	Pipeline *flowPipelineJSON `json:"pipeline"`
}

// flowPipelineJSON is a summary's pipeline (flowpipe.Record): its id and
// state, "" for a state this build does not know.
type flowPipelineJSON struct {
	ID    string            `json:"id"`
	State flowPipelineState `json:"state"`
}

func flowSummaryOf(f core.FlowSummary) flowSummaryJSON {
	s := flowSummaryJSON{
		Plan: f.Plan, Spec: f.Spec, Title: f.Title, Part: f.Part, Stage: flowStageName(f.Stage), Status: flowStatus(f.Status), Kind: flowKind(f.Kind), Run: f.Run,
		Done: f.Done, Total: f.Total, Drafted: f.Drafted, Asks: flowQuestionKind(f.Asks), Phase: f.Phase,
		Updated: stamp(f.Updated), Unreadable: f.Unreadable,
	}
	if f.Card != nil {
		// An engine-lost card has no open question in the summary, so its
		// kind is what the flow tab's dot and the "Flow asks" list read.
		s.Asks = flowQuestionKind(f.Card.Kind)
		s.Replying = f.Card.Replying
	}
	if f.Lost {
		s.Status = flowLost
	}
	if p := f.Pipeline; p != nil {
		s.Pipeline = &flowPipelineJSON{ID: p.ID}
		if slices.Contains(flowPipelineStates, p.State) {
			s.Pipeline.State = flowPipelineState(p.State)
		}
	}
	if f.Priced {
		v := f.Spent
		s.Spent = &v
	}
	return s
}

// flowsOfView is a session's flows for its fleet row, an empty list for none.
func flowsOfView(v core.InstanceView) []flowSummaryJSON {
	out := make([]flowSummaryJSON, 0, len(v.Flows))
	for _, f := range v.Flows {
		out = append(out, flowSummaryOf(f))
	}
	return out
}

// flowStageJSON is one step of the strip (flowview.Stage).
type flowStageJSON struct {
	Name   flowStageName  `json:"name"`
	State  flowStageState `json:"state"`
	Detail string         `json:"detail"`
	Doc    string         `json:"doc"`
}

// flowGateJSON is a gate run's line.
type flowGateJSON struct {
	Text    string      `json:"text"`
	Verdict string      `json:"verdict"`
	Job     sched.JobID `json:"job"`
}

// flowStepJSON is an agent or gate run of a row, with its first job's
// start and its latest job's end as the queue still knows them ("" when it
// doesn't).
type flowStepJSON struct {
	Name       string         `json:"name"`
	Kind       flowStepKind   `json:"kind"`
	K          int            `json:"k"`
	Role       string         `json:"role"`
	Status     string         `json:"status"`
	Jobs       []sched.JobID  `json:"jobs"`
	Report     bool           `json:"report"`
	Gates      []flowGateJSON `json:"gates"`
	Started    string         `json:"started"`
	Ended      string         `json:"ended"`
	Unreadable string         `json:"unreadable"`
	// Waiting is why the step's latest job waits to start ("" once it
	// runs): an account's usage limit, an agent slot.
	Waiting string `json:"waiting"`
}

// flowStoryJSON is a row of the board: a story, or the premise (P) or final
// (F) row.
type flowStoryJSON struct {
	ID         string              `json:"id"`
	Developer  string              `json:"developer"`
	Tier       string              `json:"tier"`
	Review     string              `json:"review"`
	Line       int                 `json:"line"`
	End        int                 `json:"end"`
	Reading    string              `json:"reading"`
	Status     string              `json:"status"`
	Commits    int                 `json:"commits"`
	Deviations int                 `json:"deviations"`
	Findings   [3]int              `json:"findings"`
	Cells      map[string]flowCell `json:"cells"`
	Steps      []flowStepJSON      `json:"steps"`
}

// flowQuestionJSON is the card of a parked run or a lost engine
// (core.FlowCard): the question, the manager's words about it, and the
// answer's form (the words that answer it, and whether a typed text does).
type flowQuestionJSON struct {
	Run       string           `json:"run"`
	Key       string           `json:"key"`
	Kind      flowQuestionKind `json:"kind"`
	Story     string           `json:"story"`
	Text      string           `json:"text"`
	Paths     []string         `json:"paths"`
	Ask       string           `json:"ask"`
	Reading   string           `json:"reading"`
	Recommend string           `json:"recommend"`
	Words     []string         `json:"words"`
	Free      bool             `json:"free"`
	// What the owner answers from (card discussion spec §1): the manager's
	// context and options, what each word does, and the discussion so far;
	// discuss says a message can be sent, replying that the last turn still
	// replies.
	Context  string            `json:"context"`
	Options  []flowOptionJSON  `json:"options"`
	Meanings map[string]string `json:"meanings"`
	Thread   []flowTurnJSON    `json:"thread"`
	Discuss  bool              `json:"discuss"`
	Replying bool              `json:"replying"`
	// Earlier is how many older entries of the discussion thread leaves out.
	Earlier int `json:"earlier"`
}

// flowOptionJSON is one answer a card offers (core.FlowOption): answer is
// sent as the answer as it is.
type flowOptionJSON struct {
	Answer      string `json:"answer"`
	Note        string `json:"note"`
	Redo        bool   `json:"redo"`
	Recommended bool   `json:"recommended"`
}

// flowTurnJSON is one entry of a card's discussion (core.FlowTurn).
type flowTurnJSON struct {
	Owner    bool             `json:"owner"`
	Text     string           `json:"text"`
	Options  []flowOptionJSON `json:"options"`
	Replying bool             `json:"replying"`
	Failed   string           `json:"failed"`
}

// flowOptionsOf is opts as JSON, [] for none.
func flowOptionsOf(opts []core.FlowOption) []flowOptionJSON {
	out := make([]flowOptionJSON, 0, len(opts))
	for _, o := range opts {
		out = append(out, flowOptionJSON{Answer: o.Answer, Note: o.Note, Redo: o.Redo, Recommended: o.Recommended})
	}
	return out
}

// flowThreadOf is a card's thread as JSON, [] for none.
func flowThreadOf(thread []core.FlowTurn) []flowTurnJSON {
	out := make([]flowTurnJSON, 0, len(thread))
	for _, t := range thread {
		out = append(out, flowTurnJSON{Owner: t.Owner, Text: t.Text, Options: flowOptionsOf(t.Options), Replying: t.Replying, Failed: t.Failed})
	}
	return out
}

// flowOtherJSON is another run of the plan.
type flowOtherJSON struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Start      string `json:"start"`
	Unreadable string `json:"unreadable"`
}

// flowCostsJSON is the cost box (flowview.Costs), at API list prices.
type flowCostsJSON struct {
	Spent    float64            `json:"spent"`
	ByStory  map[string]float64 `json:"by_story"`
	ByAgent  map[string]float64 `json:"by_agent"`
	ByRole   map[string]float64 `json:"by_role"`
	Unpriced []string           `json:"unpriced"`
	// UnpricedModels is the models with no price; Unpriced is the agents
	// with no figure yet.
	UnpricedModels []string  `json:"unpriced_models"`
	Design         *float64  `json:"design"`
	Draft          *float64  `json:"draft"`
	Flow           float64   `json:"flow"`
	FlowParts      int       `json:"flow_parts"`
	Projection     *float64  `json:"projection"`
	Why            string    `json:"why"`
	Past           []float64 `json:"past"`
	Median         *float64  `json:"median"`
	This           *float64  `json:"this"`
	Error          string    `json:"error"`
}

// flowJSON is GET …/flow: the board.
type flowJSON struct {
	Summary  flowSummaryJSON   `json:"summary"`
	Stages   []flowStageJSON   `json:"stages"`
	Base     string            `json:"base"`
	Start    string            `json:"start"`
	End      string            `json:"end"`
	Premise  *flowStoryJSON    `json:"premise"`
	Stories  []flowStoryJSON   `json:"stories"`
	Final    *flowStoryJSON    `json:"final"`
	Question *flowQuestionJSON `json:"question"`
	Kept     []string          `json:"kept"`
	Others   []flowOtherJSON   `json:"others"`
	Costs    flowCostsJSON     `json:"costs"`
}

func flowOf(v core.FlowView, lost bool, card *core.FlowCard) flowJSON {
	d := v.Detail
	f := flowJSON{
		Summary: flowSummaryOf(core.FlowSummary{Summary: d.Summary, Lost: lost, Card: card, Spent: v.Costs.Spent, Priced: v.Costs.Error == "" && d.Run != ""}),
		Stages:  make([]flowStageJSON, 0, len(d.Stages)), Base: d.Base, Start: d.Start, End: d.End,
		Stories: make([]flowStoryJSON, 0, len(d.Stories)), Kept: make([]string, 0, len(d.Kept)), Others: make([]flowOtherJSON, 0, len(d.Others)),
		Costs: costsOf(v.Costs),
	}
	for _, s := range d.Stages {
		f.Stages = append(f.Stages, flowStageJSON{Name: flowStageName(s.Name), State: flowStageState(s.State), Detail: s.Detail, Doc: s.Doc})
	}
	for _, s := range d.Stories {
		f.Stories = append(f.Stories, storyOf(s, v.Times))
	}
	if d.Premise != nil {
		p := storyOf(*d.Premise, v.Times)
		f.Premise = &p
	}
	if d.Final != nil {
		p := storyOf(*d.Final, v.Times)
		f.Final = &p
	}
	if card != nil {
		f.Question = &flowQuestionJSON{
			Run: card.Run, Key: card.Key, Kind: flowQuestionKind(card.Kind), Story: card.Story, Text: card.Text,
			Paths: listOf(card.Paths), Ask: card.Ask, Reading: card.Reading, Recommend: card.Recommend,
			Words: listOf(card.Words), Free: card.FreeText,
			Context: card.Context, Options: flowOptionsOf(card.Options), Meanings: map[string]string{}, Thread: flowThreadOf(card.Thread),
			Discuss: card.Discuss, Replying: card.Replying, Earlier: card.Earlier,
		}
		maps.Copy(f.Question.Meanings, card.Meanings)
	}
	for _, k := range d.Kept {
		f.Kept = append(f.Kept, k.String())
	}
	for _, o := range d.Others {
		f.Others = append(f.Others, flowOtherJSON{ID: o.ID, Status: o.Status, Start: o.Start, Unreadable: o.Unreadable})
	}
	return f
}

// listOf is s as a list that encodes as [], never null.
func listOf(s []string) []string {
	if s == nil {
		return []string{}
	}
	return slices.Clone(s)
}

func storyOf(s flowview.StoryView, times map[sched.JobID]core.JobTimes) flowStoryJSON {
	out := flowStoryJSON{
		ID: s.ID, Developer: s.Developer, Tier: s.Tier, Review: s.Review, Line: s.Line, End: s.End, Reading: s.Reading,
		Status: s.Row.Status, Commits: s.Row.Commits, Deviations: s.Row.Deviations, Findings: s.Row.Findings,
		Cells: make(map[string]flowCell, len(s.Cells)), Steps: make([]flowStepJSON, 0, len(s.Steps)),
	}
	for k, v := range s.Cells {
		out.Cells[k] = flowCell(v)
	}
	if out.Developer == "" {
		out.Developer = s.Row.Developer
	}
	for _, st := range s.Steps {
		step := flowStepJSON{Name: st.Name, Kind: flowStepKind(st.Kind), K: st.K, Role: st.Role, Status: st.Status, Report: st.Report,
			Jobs: slices.Clone(st.Jobs), Gates: make([]flowGateJSON, 0, len(st.Gates)), Unreadable: st.Unreadable}
		if step.Jobs == nil {
			step.Jobs = []sched.JobID{}
		}
		for _, g := range st.Gates {
			step.Gates = append(step.Gates, flowGateJSON{Text: g.Text, Verdict: g.Verdict, Job: g.Job})
		}
		var started, ended time.Time
		for _, j := range st.Jobs {
			t := times[j]
			if !t.Started.IsZero() && (started.IsZero() || t.Started.Before(started)) {
				started = t.Started
			}
			if t.Ended.After(ended) {
				ended = t.Ended
			}
		}
		if len(st.Jobs) > 0 {
			latest := times[st.Jobs[len(st.Jobs)-1]]
			if latest.Ended.IsZero() {
				ended = time.Time{} // its latest job runs
			}
			step.Waiting = latest.Waiting
		}
		step.Started, step.Ended = stamp(started), stamp(ended)
		out.Steps = append(out.Steps, step)
	}
	return out
}

func costsOf(c flowview.Costs) flowCostsJSON {
	out := flowCostsJSON{
		Spent: c.Spent, ByStory: c.ByStory, ByAgent: c.ByAgent, ByRole: c.ByRole, Unpriced: c.Unpriced,
		UnpricedModels: listOf(c.UnpricedModels), Design: c.Design, Draft: c.Draft, Flow: c.Flow, FlowParts: c.FlowParts, Projection: c.Projection, Why: c.Why,
		Past: c.Compare.Past, Median: c.Compare.Median, This: c.Compare.This, Error: c.Error,
	}
	if out.Unpriced == nil {
		out.Unpriced = []string{}
	}
	if out.Past == nil {
		out.Past = []float64{}
	}
	return out
}

// liveFlowJSON is a session's flow on the Flows screen.
type liveFlowJSON struct {
	Session core.InstanceID `json:"session"`
	Title   string          `json:"title"`
	Flow    flowSummaryJSON `json:"flow"`
}

// pastRunJSON is a run record (flowview.PastRun); usd is null for a record
// without its cost.
type pastRunJSON struct {
	Key        string   `json:"key"`
	File       string   `json:"file"`
	Stem       string   `json:"stem"`
	Plan       string   `json:"plan"`
	Stories    int      `json:"stories"`
	Ended      string   `json:"ended"`
	End        string   `json:"end"`
	USD        *float64 `json:"usd"`
	Unreadable string   `json:"unreadable"`
}

// flowsJSON is GET /api/v1/flows.
type flowsJSON struct {
	Live []liveFlowJSON `json:"live"`
	Past []pastRunJSON  `json:"past"`
}

func flowsOf(v core.FlowsView) flowsJSON {
	out := flowsJSON{Live: make([]liveFlowJSON, 0, len(v.Live)), Past: make([]pastRunJSON, 0, len(v.History))}
	for _, l := range v.Live {
		out.Live = append(out.Live, liveFlowJSON{Session: l.Instance, Title: l.Title, Flow: flowSummaryOf(l.Flow)})
	}
	for _, r := range v.History {
		p := pastRunJSON{Key: r.Key, File: r.File, Stem: r.Stem, Plan: r.Plan, Stories: r.Stories, Ended: r.Ended, End: stamp(r.End), Unreadable: r.Unreadable}
		if r.HasUSD {
			v := r.USD
			p.USD = &v
		}
		out.Past = append(out.Past, p)
	}
	return out
}

// flowDocJSON is GET …/flow/doc: a document's path, its tree, and whether
// the document or its tree was cut.
type flowDocJSON struct {
	Path   string    `json:"path"`
	Blocks []*mdNode `json:"blocks"`
	Cut    bool      `json:"cut"`
}

// flowAnswerBody is POST …/flow/answer: the owner's answer to the open
// question key of the flow run run.
type flowAnswerBody struct {
	Run    string `json:"run"`
	Key    string `json:"key"`
	Answer string `json:"answer"`
}

// flowDiscussBody is POST …/flow/discuss: the owner's message to the manager
// about the open question key of the flow run run.
type flowDiscussBody struct {
	Run  string `json:"run"`
	Key  string `json:"key"`
	Text string `json:"text"`
}

// flowResumeBody is POST …/flow/resume: the run whose engine is lost.
type flowResumeBody struct {
	Run string `json:"run"`
}

// flowParams is GET …/flow's query, and flowDocParams GET …/flow/doc's.
type flowParams struct {
	Plan string `query:"plan"`
}

type flowDocParams struct {
	Plan string `query:"plan"`
	Doc  string `query:"doc"`
}

// flowPlan is a flow route's plan, refused when empty or too long.
func flowPlan(plan string) (string, error) {
	if plan == "" || len(plan) > maxPlanQuery {
		return "", &statusError{http.StatusBadRequest, "bad request: a flow route takes its plan (?plan=)"}
	}
	return plan, nil
}

// readFlow answers GET /api/v1/sessions/{id}/flow?plan=: the board.
func (l *Layer) readFlow(c *call, p flowParams) (flowJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return flowJSON{}, err
	}
	plan, err := flowPlan(p.Plan)
	if err != nil {
		return flowJSON{}, err
	}
	reply, err := c.read(func(req core.ReqID) { l.client.ReadFlow(id, plan, req) })
	if err != nil {
		return flowJSON{}, err
	}
	var lost bool
	var card *core.FlowCard
	if v, ok := l.client.View(id); ok {
		lost, card = flowStateOf(v, reply.Flow.Detail.Plan)
	}
	return flowOf(reply.Flow, lost, card), nil
}

// flowStateOf is the Lost flag and the card of the flow of v whose plan is
// plan: false and nil for no flow of that plan.
func flowStateOf(v core.InstanceView, plan string) (lost bool, card *core.FlowCard) {
	for _, f := range v.Flows {
		if f.Plan == plan {
			return f.Lost, f.Card
		}
	}
	return false, nil
}

// readFlows answers GET /api/v1/flows: every session's flows and the
// host's past runs.
func (l *Layer) readFlows(c *call, _ struct{}) (flowsJSON, error) {
	reply, err := c.read(func(req core.ReqID) { l.client.ReadFlows(req) })
	if err != nil {
		return flowsJSON{}, err
	}
	return flowsOf(reply.Flows), nil
}

// readFlowDoc answers GET /api/v1/sessions/{id}/flow/doc?plan=&doc=: the
// document as its tree, each heading with its line.
func (l *Layer) readFlowDoc(c *call, p flowDocParams) (flowDocJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return flowDocJSON{}, err
	}
	plan, err := flowPlan(p.Plan)
	if err != nil {
		return flowDocJSON{}, err
	}
	if p.Doc == "" || len(p.Doc) > maxDocQuery {
		return flowDocJSON{}, &statusError{http.StatusBadRequest, "bad request: the document route takes its doc (?doc=)"}
	}
	reply, err := c.read(func(req core.ReqID) { l.client.ReadFlowDoc(id, plan, p.Doc, req) })
	if err != nil {
		return flowDocJSON{}, err
	}
	blocks, cut := buildTreeLimit(reply.FlowDoc.Text, flowview.DocLimit, docTreeNodes, true)
	return flowDocJSON{Path: reply.FlowDoc.Path, Blocks: blocks, Cut: cut || reply.FlowDoc.Cut}, nil
}

// answerFlow answers POST /api/v1/sessions/{id}/flow/answer: the owner's
// answer to a flow run's open question. A field that is empty is 400; the
// run, the key and the answer are the model's to check (core.AnswerFlow),
// and its refusal is 409 with its words.
func (l *Layer) answerFlow(c *call, body flowAnswerBody) (noticesJSON, error) {
	id, err := c.session()
	if err != nil {
		return noticesJSON{}, err
	}
	for _, f := range []struct{ name, value string }{{"run", body.Run}, {"key", body.Key}, {"answer", body.Answer}} {
		if f.value == "" {
			return noticesJSON{}, &statusError{http.StatusBadRequest, "bad request: the answer route takes its " + f.name}
		}
	}
	return c.act(func(req core.ReqID) { l.client.AnswerFlow(id, body.Run, body.Key, body.Answer, req) })
}

// discussFlow answers POST /api/v1/sessions/{id}/flow/discuss: the owner's
// message to the manager about a flow run's open question, answered once the
// turn is queued. A field that is empty is 400; the rest is the model's to
// check (core.DiscussFlow), and its refusal is 409 with its words.
func (l *Layer) discussFlow(c *call, body flowDiscussBody) (noticesJSON, error) {
	id, err := c.session()
	if err != nil {
		return noticesJSON{}, err
	}
	for _, f := range []struct{ name, value string }{{"run", body.Run}, {"key", body.Key}, {"text", body.Text}} {
		if f.value == "" {
			return noticesJSON{}, &statusError{http.StatusBadRequest, "bad request: the discuss route takes its " + f.name}
		}
	}
	return c.act(func(req core.ReqID) { l.client.DiscussFlow(id, body.Run, body.Key, body.Text, req) })
}

// resumeFlow answers POST /api/v1/sessions/{id}/flow/resume: queues the
// engine of a flow run whose engine is lost again. An empty run is 400; the
// model's refusal is 409 with its words.
func (l *Layer) resumeFlow(c *call, body flowResumeBody) (noticesJSON, error) {
	id, err := c.session()
	if err != nil {
		return noticesJSON{}, err
	}
	if body.Run == "" {
		return noticesJSON{}, &statusError{http.StatusBadRequest, "bad request: the resume route takes its run"}
	}
	return c.act(func(req core.ReqID) { l.client.ResumeFlow(id, body.Run, req) })
}
