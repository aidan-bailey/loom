package core

import (
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestView_CopiesTheInstance(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := pausedInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	views := m.viewsWS(ws)
	require.Len(t, views, 1)
	v := views[0]
	assert.NotZero(t, v.ID)
	assert.Equal(t, "x", v.Title)
	assert.Equal(t, session.Paused, v.Status)
	assert.True(t, v.Paused())
	assert.True(t, v.Started)
	assert.False(t, v.Active())
	assert.Equal(t, inst.Program(), v.Program)

	got, ok := m.View(v.ID)
	require.True(t, ok)
	assert.Equal(t, v, got)
}

func TestIDs_StableAndForgotten(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	a, b := pausedInst(t, "a"), pausedInst(t, "b")
	ws.add(a)
	ws.add(b)
	m.SetWorkspacesForTest(ws)

	idA, idB := m.idOf(a), m.idOf(b)
	assert.NotEqual(t, idA, idB)
	assert.Equal(t, idA, m.idOf(a), "stable")

	ws.remove(a)
	m.Sync() // a is no longer loaded: forgotten
	_, ok := m.View(idA)
	assert.False(t, ok)
	ws.add(a)
	assert.Equal(t, idA, m.idOf(a), "the same record named again has the same ID")
	assert.Equal(t, idB, m.idOf(b))
}

func TestSync_PublishesChangedWorkspacesFirst(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	inst := pausedInst(t, "x")
	ws.add(inst)
	m.SetWorkspacesForTest(ws)

	m.notifyInfo("hello")
	out := m.Sync()
	require.Len(t, out.Events, 8)
	_, ok := out.Events[0].(WorkspacesChanged)
	require.True(t, ok, "workspace views first")
	_, ok = out.Events[1].(ModelChanged)
	require.True(t, ok, "then the model's state")
	_, ok = out.Events[2].(AccountsChanged)
	require.True(t, ok, "the account state")
	_, ok = out.Events[3].(GitHubChanged)
	require.True(t, ok, "and the GitHub state, each published the first time")
	_, ok = out.Events[4].(QueueChanged)
	require.True(t, ok, "then the work queue's")
	_, ok = out.Events[5].(FeedbackChanged)
	require.True(t, ok, "and the feedback inbox's")
	vc, ok := out.Events[6].(ViewsChanged)
	require.True(t, ok, "instance views next")
	assert.Equal(t, m.wsIDOf(ws), vc.WS)
	assert.Equal(t, Notice{Info: "hello"}, out.Events[7])

	assert.Empty(t, m.Sync().Events, "nothing changed")

	require.NoError(t, inst.TransitionTo(session.Loading))
	out = m.Sync()
	require.Len(t, out.Events, 1)
	assert.Equal(t, session.Loading, out.Events[0].(ViewsChanged).Views[0].Status)
}

// TestSync_PublishedViewsDoNotAliasTheModel: the TUI keeps a ViewsChanged's
// views as its store, so changing them must not change what the next Sync
// compares against.
func TestSync_PublishedViewsDoNotAliasTheModel(t *testing.T) {
	m := NewForTest(Options{})
	ws := storedWorkspace(t, "a")
	ws.add(pausedInst(t, "x"))
	m.SetWorkspacesForTest(ws)

	out := instanceEvents(m.Sync().Events)
	require.Len(t, out, 1)
	vc := out[0].(ViewsChanged)
	vc.Views[0].Title = "scribbled"
	assert.Empty(t, m.Sync().Events, "the model's published copy is its own")
}

// TestSync_ForgetsClosedWorkspaces: a workspace no longer loaded is
// forgotten, so loading it again publishes it again.
func TestSync_ForgetsClosedWorkspaces(t *testing.T) {
	m := NewForTest(Options{})
	a, b := storedWorkspace(t, "a"), storedWorkspace(t, "b")
	a.add(pausedInst(t, "x"))
	b.add(pausedInst(t, "y"))
	m.SetWorkspacesForTest(a, b)
	require.Len(t, instanceEvents(m.Sync().Events), 2, "both published the first time")

	m.SetWorkspacesForTest(a)
	assert.Empty(t, instanceEvents(m.Sync().Events), "a closed workspace publishes nothing")
	m.SetWorkspacesForTest(a, b)
	out := instanceEvents(m.Sync().Events)
	require.Len(t, out, 1)
	assert.Equal(t, m.wsIDOf(b), out[0].(ViewsChanged).WS, "reopened: published again")
}

// TestLookup_DoesNotAllocate: lookup runs on every pane event.
func TestLookup_DoesNotAllocate(t *testing.T) {
	m := NewForTest(Options{})
	a, b := storedWorkspace(t, "a"), storedWorkspace(t, "b")
	inst := pausedInst(t, "x")
	b.add(inst)
	m.SetWorkspacesForTest(a, b)
	id := m.idOf(inst)

	got, ws := m.lookup(id)
	require.Same(t, inst, got)
	require.Same(t, b, ws)
	assert.Zero(t, testing.AllocsPerRun(100, func() { m.lookup(id) }))

	m.SetWorkspacesForTest(b)
	got, ws = m.lookup(id)
	require.Same(t, inst, got, "classic mode")
	require.Same(t, b, ws)
	assert.Zero(t, testing.AllocsPerRun(100, func() { m.lookup(id) }))
}

// TestCloneViews_CopiesSubagents: a published view's Subagents must not
// share a backing array with the model's copy.
func TestCloneViews_CopiesSubagents(t *testing.T) {
	views := []InstanceView{{ID: 1, Subagents: []subagent.View{{Name: "a"}}}}
	c := cloneViews(views)
	c[0].Subagents[0].Name = "b"
	c[0].Title = "t"
	assert.Equal(t, "a", views[0].Subagents[0].Name)
	assert.Empty(t, views[0].Title)
	assert.Nil(t, cloneViews([]InstanceView{{}})[0].Subagents, "nil stays nil")
}

// TestCloneViews_CopiesUndelivered: a published view's undelivered list must
// not share a backing array with the model's copy.
func TestCloneViews_CopiesUndelivered(t *testing.T) {
	views := []InstanceView{{ID: 1, Undelivered: []UndeliveredView{{ID: "a1", Text: "hi", Mode: SendNextStep, Queued: time.Unix(5, 0), Held: true, Failed: "f"}}}}
	c := cloneViews(views)
	assert.Equal(t, views, c)
	c[0].Undelivered[0].Text = "changed"
	assert.Equal(t, "hi", views[0].Undelivered[0].Text)
	assert.Nil(t, cloneViews([]InstanceView{{}})[0].Undelivered, "nil stays nil")
}

// instanceEvents drops the workspace and state events (WorkspacesChanged,
// ModelChanged, AccountsChanged, GitHubChanged, QueueChanged) from events:
// the instance-view tests count only what they publish.
func instanceEvents(events []Event) []Event {
	var out []Event
	for _, ev := range events {
		switch ev.(type) {
		case WorkspacesChanged, ModelChanged, AccountsChanged, GitHubChanged, QueueChanged, FeedbackChanged:
		default:
			out = append(out, ev)
		}
	}
	return out
}

// TestCloneViews_CopiesAFlowsCardAndQuestion: a published view's flow card
// and open question must not share their slices, or themselves, with the
// model's copy.
func TestCloneViews_CopiesAFlowsCardAndQuestion(t *testing.T) {
	views := []InstanceView{{ID: 1, Flows: []FlowSummary{{
		Summary: flowview.Summary{Run: "r", OpenQuestion: &flowrun.Question{Key: "k", Paths: []string{"a.go"}, Options: []flowcore.Option{{Answer: "a"}}},
			Thread: []flowview.ThreadEntry{{Text: "t", Options: []flowcore.Option{{Answer: "a"}}}}},
		Card: &FlowCard{Run: "r", Key: "k", Paths: []string{"a.go"}, Words: []string{"stop"}, Options: []FlowOption{{Answer: "a"}},
			Meanings: map[string]string{"stop": "ends it"}, Thread: []FlowTurn{{Text: "t", Options: []FlowOption{{Answer: "a"}}}}},
	}}}}
	c := cloneViews(views)
	c[0].Flows[0].Card.Key = "changed"
	c[0].Flows[0].Card.Paths[0] = "b.go"
	c[0].Flows[0].Card.Words[0] = "retry"
	c[0].Flows[0].Card.Options[0].Answer = "b"
	c[0].Flows[0].Card.Meanings["stop"] = "changed"
	c[0].Flows[0].Card.Thread[0].Text = "changed"
	c[0].Flows[0].Card.Thread[0].Options[0].Answer = "b"
	c[0].Flows[0].OpenQuestion.Key = "changed"
	c[0].Flows[0].OpenQuestion.Paths[0] = "b.go"
	c[0].Flows[0].OpenQuestion.Options[0].Answer = "b"
	c[0].Flows[0].Thread[0].Text = "changed"
	c[0].Flows[0].Thread[0].Options[0].Answer = "b"

	got := views[0].Flows[0]
	assert.Equal(t, "k", got.Card.Key)
	assert.Equal(t, []string{"a.go"}, got.Card.Paths)
	assert.Equal(t, []string{"stop"}, got.Card.Words)
	assert.Equal(t, "a", got.Card.Options[0].Answer)
	assert.Equal(t, "ends it", got.Card.Meanings["stop"])
	assert.Equal(t, FlowTurn{Text: "t", Options: []FlowOption{{Answer: "a"}}}, got.Card.Thread[0])
	assert.Equal(t, "k", got.OpenQuestion.Key)
	assert.Equal(t, []string{"a.go"}, got.OpenQuestion.Paths)
	assert.Equal(t, "a", got.OpenQuestion.Options[0].Answer)
	assert.Equal(t, flowview.ThreadEntry{Text: "t", Options: []flowcore.Option{{Answer: "a"}}}, got.Thread[0])

	none := cloneViews([]InstanceView{{Flows: []FlowSummary{{}}}})
	assert.Nil(t, none[0].Flows[0].Card, "no card stays none")
	assert.Nil(t, none[0].Flows[0].OpenQuestion, "no question stays none")
	assert.Nil(t, cloneViews([]InstanceView{{}})[0].Flows, "nil stays nil")
}

// TestInstanceView_NeedsYouCountsAFlowCard: a flow run parked on a question
// is the owner's to answer, whatever the session is doing, but a row being
// killed asks for nothing.
func TestInstanceView_NeedsYouCountsAFlowCard(t *testing.T) {
	card := &FlowCard{Run: "r", Key: "k", Kind: "needs-context"}
	for _, tc := range []struct {
		name string
		v    InstanceView
		card bool
		want bool
	}{
		{"a running session with a card", InstanceView{Status: session.Running, Flows: []FlowSummary{{Card: card}}}, true, true},
		{"a paused session with a card", InstanceView{Status: session.Paused, Flows: []FlowSummary{{Card: card}}}, true, true},
		{"a card on a later flow", InstanceView{Status: session.Running, Flows: []FlowSummary{{}, {Card: card}}}, true, true},
		{"a deleting session with a card", InstanceView{Status: session.Deleting, Flows: []FlowSummary{{Card: card}}}, true, false},
		{"flows with no card", InstanceView{Status: session.Running, Flows: []FlowSummary{{}}}, false, false},
		{"no flows", InstanceView{Status: session.Running}, false, false},
		{"a prompting session with no card", InstanceView{Status: session.Prompting}, false, true},
	} {
		assert.Equal(t, tc.card, tc.v.HasFlowCard(), tc.name)
		assert.Equal(t, tc.want, tc.v.NeedsYou(), tc.name)
	}
}
