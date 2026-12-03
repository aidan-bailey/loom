package overlay

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
)

func flowCardWords(words ...string) *FlowCardOverlay {
	return NewFlowCardOverlay(FlowCardView{Kind: "commit-failed", Ask: "the hook refused the spec commit", Words: words})
}

func flowCardText() *FlowCardOverlay {
	return NewFlowCardOverlay(FlowCardView{Kind: "needs-context", Text: "which store holds it?", FreeText: true})
}

// typeFlowCard types s, a space as the space key.
func typeFlowCard(o *FlowCardOverlay, s string) {
	for _, r := range s {
		if r == ' ' {
			o.HandleKeyPress(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			continue
		}
		o.HandleKeyPress(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func renderFlowCard(o *FlowCardOverlay) string { return ansi.Strip(o.Render()) }

func TestFlowCardOverlay_APipelineKindHasItsOwnTitle(t *testing.T) {
	for kind, title := range map[string]string{
		"gate-draft":          "Pipeline gate · the skeleton",
		"gate-run":            "Pipeline gate · the draft",
		"pipeline-ended":      "Pipeline ended",
		"pipeline-unreadable": "Pipeline record unreadable",
	} {
		out := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: kind, Text: "lines"}))
		assert.Contains(t, out, title, kind)
		assert.NotContains(t, out, "Flow question", kind)
	}
	out := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "commit-failed", Text: "x"}))
	assert.Contains(t, out, "Flow question · commit-failed")
}

func TestFlowCardOverlay_AGateBodyIsClippedLaterThanAQuestion(t *testing.T) {
	lines := func(n int) string {
		var s []string
		for i := 1; i <= n; i++ {
			s = append(s, fmt.Sprintf("line %d", i))
		}
		return strings.Join(s, "\n")
	}
	long := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "gate-draft", Text: lines(25)}))
	assert.Contains(t, long, "line 19")
	assert.Contains(t, long, "…")
	assert.NotContains(t, long, "line 20")

	short := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "gate-draft", Text: lines(15)}))
	assert.Contains(t, short, "line 15")
	assert.NotContains(t, short, "…")

	question := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "needs-context", Text: lines(25)}))
	assert.Contains(t, question, "line 9")
	assert.NotContains(t, question, "line 10")
}

func TestFlowCardOverlay_ASkeletonGateAsksForANote(t *testing.T) {
	gate := func() *FlowCardOverlay {
		return NewFlowCardOverlay(FlowCardView{Kind: "gate-draft", Text: "Budget", Words: []string{"approve", "cancel"}, FreeText: true})
	}
	out := renderFlowCard(gate())
	assert.Contains(t, out, "Or send the skeleton back with a note:")
	assert.Contains(t, out, "tab type a note")
	assert.NotContains(t, out, "tab type an answer")

	_, answer, act := gate().HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "approve", answer)

	typed := gate()
	typed.HandleKeyPress(capsKey("tab"))
	typeFlowCard(typed, "tighten story 3")
	_, answer, act = typed.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardAnswer, act, "a card with no discussion answers on enter")
	assert.Equal(t, "tighten story 3", answer)

	other := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "agent-failed", Text: "it failed", Words: []string{"retry", "stop"}, FreeText: true}))
	assert.Contains(t, other, "tab type an answer")
	assert.NotContains(t, other, "Or send the skeleton back")
}

func TestFlowCardOverlay_ANumberKeyAnswersWithItsWord(t *testing.T) {
	o := flowCardWords("retry", "stop")

	closed, answer, act := o.HandleKeyPress(capsKey("2"))
	assert.False(t, closed)
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "stop", answer)

	_, answer, act = o.HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "retry", answer)

	for _, k := range []string{"3", "0", "x", "enter"} {
		_, _, act = o.HandleKeyPress(capsKey(k))
		assert.Equal(t, FlowCardNone, act, "%q is no listed word", k)
	}
}

func TestFlowCardOverlay_ATextCardSendsTheTrimmedText(t *testing.T) {
	o := flowCardText()
	_, _, act := o.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardNone, act, "nothing typed, nothing to send")

	typeFlowCard(o, "  use the 2nd store ")
	closed, answer, act := o.HandleKeyPress(capsKey("enter"))
	assert.False(t, closed)
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "use the 2nd store", answer, "digits are text on a card with no words, and the answer is trimmed")

	blank := flowCardText()
	typeFlowCard(blank, "   ")
	_, _, act = blank.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardNone, act, "spaces alone are no answer")

	cleared := flowCardText()
	typeFlowCard(cleared, "abc")
	cleared.HandleKeyPress(capsKey("backspace"))
	typeFlowCard(cleared, "x")
	_, answer, _ = cleared.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, "abx", answer)
	cleared.HandleKeyPress(capsKey("ctrl+u"))
	_, _, act = cleared.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardNone, act, "ctrl+u empties the field")
}

func TestFlowCardOverlay_ACardWithBothNeedsTabToType(t *testing.T) {
	both := func() *FlowCardOverlay {
		return NewFlowCardOverlay(FlowCardView{Kind: "agent-failed", Text: "it failed", Words: []string{"retry", "stop"}, FreeText: true})
	}

	pick := both()
	_, answer, act := pick.HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardAnswer, act, "it starts on the words")
	assert.Equal(t, "retry", answer)

	typed := both()
	typed.HandleKeyPress(capsKey("tab"))
	typeFlowCard(typed, "1x")
	_, answer, act = typed.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "1x", answer, "after tab a digit is text")

	back := both()
	back.HandleKeyPress(capsKey("tab"))
	back.HandleKeyPress(capsKey("tab"))
	_, answer, act = back.HandleKeyPress(capsKey("2"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "stop", answer, "a second tab returns to the words")

	wordsOnly := flowCardWords("retry", "stop")
	wordsOnly.HandleKeyPress(capsKey("tab"))
	_, answer, act = wordsOnly.HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardAnswer, act, "tab does nothing on a card that takes no text")
	assert.Equal(t, "retry", answer)
}

func TestFlowCardOverlay_SendingHoldsTheKeysButEscClosesIt(t *testing.T) {
	o := flowCardWords("retry", "stop")
	o.SetSending(true)
	_, _, act := o.HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardNone, act, "a sent answer is not sent twice")
	assert.Contains(t, renderFlowCard(o), "sending")

	closed, _, _ := o.HandleKeyPress(capsKey("esc"))
	assert.True(t, closed)
	closed, _, _ = o.HandleKeyPress(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	assert.True(t, closed, "ctrl+c closes it too")

	o.SetError("answer refused: the question moved on")
	assert.Contains(t, renderFlowCard(o), "the question moved on")
	assert.NotContains(t, renderFlowCard(o), "sending")
	_, answer, act := o.HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardAnswer, act, "a refusal ends the hold: the owner can answer again")
	assert.Equal(t, "retry", answer)
}

func TestFlowCardOverlay_AnEditClearsTheError(t *testing.T) {
	o := flowCardText()
	o.SetError("refused for a reason")
	assert.Contains(t, renderFlowCard(o), "refused for a reason")
	typeFlowCard(o, "a")
	assert.NotContains(t, renderFlowCard(o), "refused for a reason")
}

func TestFlowCardOverlay_ShowsTheAskInPlaceOfTheText(t *testing.T) {
	with := NewFlowCardOverlay(FlowCardView{Kind: "needs-context", Text: "the raw question", Ask: "Which store holds it?", Words: []string{"stop"}})
	out := renderFlowCard(with)
	assert.Contains(t, out, "Which store holds it?")
	assert.NotContains(t, out, "the raw question")

	without := NewFlowCardOverlay(FlowCardView{Kind: "gate-failure", Text: "the gate failed on story 3", Words: []string{"retry"}})
	assert.Contains(t, renderFlowCard(without), "the gate failed on story 3")
}

func TestFlowCardOverlay_ShowsTheCardsParts(t *testing.T) {
	o := NewFlowCardOverlay(FlowCardView{
		Session: "plan-work", Run: "r-1", Kind: "needs-context", Story: "s3", Text: "which store?",
		Reading: "the spec names two stores", Recommend: "use the second", Paths: []string{"/w/spec.md", "/w/plan.md"},
		Words: []string{"retry", "stop"}, FreeText: true,
	})
	out := renderFlowCard(o)
	for _, want := range []string{
		"needs-context", "plan-work", "r-1", "s3",
		"the spec names two stores", "use the second", "/w/spec.md", "/w/plan.md",
		"1  retry", "2  stop", "> ", "tab type an answer",
	} {
		assert.Contains(t, out, want)
	}

	bare := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "usage-limit", Text: "wait", Words: []string{"wait"}}))
	assert.NotContains(t, bare, "The spec says")
	assert.NotContains(t, bare, "The manager recommends")
	assert.NotContains(t, bare, "Paths")
	assert.NotContains(t, bare, "> ", "no text field on a card that takes no text")
}

func TestFlowCardOverlay_BoundsWhatItDraws(t *testing.T) {
	long := NewFlowCardOverlay(FlowCardView{Kind: "design-finding", Text: strings.Repeat("word ", 400), Words: []string{"stop"}})
	out := renderFlowCard(long)
	n := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "word") {
			n++
		}
	}
	assert.LessOrEqual(t, n, flowCardTextLines, "a long text is cut")
	assert.Contains(t, out, "…")

	paths := make([]string, 9)
	for i := range paths {
		paths[i] = "/logs/p" + string(rune('1'+i)) + ".log"
	}
	many := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "t", Paths: paths}))
	assert.Contains(t, many, "/logs/p6.log")
	assert.NotContains(t, many, "/logs/p7.log")
	assert.Contains(t, many, "+3 more")

	exact := renderFlowCard(NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "t", Paths: paths[:6]}))
	assert.Contains(t, exact, "/logs/p6.log")
	assert.NotContains(t, exact, "more", "six paths all fit")
}

func TestFlowCardOverlay_FitsItsWidth(t *testing.T) {
	o := NewFlowCardOverlay(FlowCardView{Kind: "design-finding", Text: strings.Repeat("word ", 100), Paths: []string{"/" + strings.Repeat("deep/", 30) + "file"}, Words: []string{"stop"}})
	o.SetSize(60, 40)
	for _, l := range strings.Split(o.View(), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(l), 60, l)
	}
}

func TestFlowCardOverlay_CleansWhatAnAgentWrote(t *testing.T) {
	o := NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "good\rBAD", Recommend: "ok\x07done", Words: []string{"stop"}})
	out := renderFlowCard(o)
	assert.Contains(t, out, "good BAD")
	assert.Contains(t, out, "ok done")
	assert.NotContains(t, out, "\r")
	assert.NotContains(t, out, "\x07")
}

func TestNewFlowCardOverlay_CopiesTheCard(t *testing.T) {
	paths := []string{"/a/log"}
	words := []string{"retry"}
	o := NewFlowCardOverlay(FlowCardView{Kind: "x", Text: "t", Paths: paths, Words: words})
	paths[0], words[0] = "/changed", "changed"

	out := renderFlowCard(o)
	assert.Contains(t, out, "/a/log")
	assert.Contains(t, out, "1  retry")
	assert.NotContains(t, out, "changed")
	_, answer, _ := o.HandleKeyPress(capsKey("1"))
	assert.Equal(t, "retry", answer)
}

func discussCard() FlowCardView {
	return FlowCardView{
		Kind: "blocked", Ask: "which name does S2 keep?", FreeText: true, Discuss: true,
		Context: "S2's check failed on a renamed field.",
		Options: []FlowCardOption{
			{Answer: "rename it back", Note: "keeps the contract; one fixer", Recommended: true},
			{Answer: "keep the new name", Note: "the contract changes"},
		},
		Words:    []string{"accept", "stop"},
		Meanings: map[string]string{"stop": "ends the run here; what it committed stays"},
	}
}

func TestFlowCardOverlay_OptionsAreNumberedBeforeTheWords(t *testing.T) {
	o := NewFlowCardOverlay(discussCard())
	_, text, act := o.HandleKeyPress(capsKey("1"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "rename it back", text)
	_, text, act = o.HandleKeyPress(capsKey("2"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "keep the new name", text)
	_, text, act = o.HandleKeyPress(capsKey("3"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "accept", text)
	_, text, _ = o.HandleKeyPress(capsKey("4"))
	assert.Equal(t, "stop", text)
	_, _, act = o.HandleKeyPress(capsKey("5"))
	assert.Equal(t, FlowCardNone, act)

	out := renderFlowCard(o)
	assert.Contains(t, out, "1  rename it back")
	assert.Contains(t, out, "3  accept")
	assert.Contains(t, out, "1-4 answer")
}

func TestFlowCardOverlay_EnterAsksWhenDiscussIsOffered(t *testing.T) {
	o := NewFlowCardOverlay(discussCard())
	o.HandleKeyPress(capsKey("tab"))
	typeFlowCard(o, " why not both? ")
	closed, text, act := o.HandleKeyPress(capsKey("enter"))
	assert.False(t, closed)
	assert.Equal(t, FlowCardAsk, act)
	assert.Equal(t, "why not both?", text)
	assert.Contains(t, renderFlowCard(o), "enter ask the manager")
}

func TestFlowCardOverlay_TheAnswerKeySendsTheTextAsTheAnswer(t *testing.T) {
	o := NewFlowCardOverlay(discussCard())
	o.HandleKeyPress(capsKey("tab"))
	typeFlowCard(o, "rename it, then retry")
	assert.Contains(t, renderFlowCard(o), "ctrl+s send as the answer")
	_, text, act := o.HandleKeyPress(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "rename it, then retry", text)

	// A card that takes no typed answer has no answer key: its text only asks.
	c := discussCard()
	c.FreeText = false
	asks := NewFlowCardOverlay(c)
	asks.HandleKeyPress(capsKey("tab"))
	typeFlowCard(asks, "why?")
	_, _, act = asks.HandleKeyPress(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	assert.Equal(t, FlowCardNone, act)
	assert.NotContains(t, renderFlowCard(asks), "ctrl+s")
	_, _, act = asks.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardAsk, act)
}

func TestFlowCardOverlay_EnterAnswersWithoutDiscuss(t *testing.T) {
	c := discussCard()
	c.Discuss = false
	o := NewFlowCardOverlay(c)
	o.HandleKeyPress(capsKey("tab"))
	typeFlowCard(o, "use the 2nd store")
	_, text, act := o.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "use the 2nd store", text)
	assert.NotContains(t, renderFlowCard(o), "ask the manager")
}

func TestFlowCardOverlay_ReplyingRefusesAnAsk(t *testing.T) {
	c := discussCard()
	c.Replying = true
	o := NewFlowCardOverlay(c)
	o.HandleKeyPress(capsKey("tab"))
	typeFlowCard(o, "and now?")
	_, _, act := o.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardNone, act, "the daemon would refuse a turn while one runs")
	assert.Contains(t, renderFlowCard(o), "the manager is replying")

	o.SetThread(nil, 0, false)
	_, text, act := o.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardAsk, act, "the reply came: the text kept asks")
	assert.Equal(t, "and now?", text)
}

func TestFlowCardOverlay_ShowsContextMeaningsAndThread(t *testing.T) {
	c := discussCard()
	c.Thread = []FlowCardTurn{
		{Owner: true, Text: "why not keep both names?"},
		{Text: "Two names would split the contract.", Options: []FlowCardOption{{Answer: "alias the old name", Note: "one release"}}},
		{Owner: true, Text: "fine, what breaks?"},
		{Failed: "the turn hit the usage limit"},
	}
	o := NewFlowCardOverlay(c)
	o.SetSize(100, 60)
	out := renderFlowCard(o)
	for _, want := range []string{
		"S2's check failed on a renamed field.",
		"keeps the contract; one fixer",
		"the manager's pick",
		"ends the run here; what it committed stays",
		"why not keep both names?",
		"Two names would split the contract.",
		"5  alias the old name",
		"no reply: the turn hit the usage limit",
	} {
		assert.Contains(t, out, want)
	}
	assert.Less(t, strings.Index(out, "S2's check failed"), strings.Index(out, "which name does S2 keep?"), "the context sits above the ask")
	assert.NotContains(t, out, "The manager recommends", "the marked option says it once")

	// The last reply's options are picked by the numbers after the words.
	_, text, act := o.HandleKeyPress(capsKey("5"))
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "alias the old name", text)
}

func TestFlowCardOverlay_TheThreadScrollsWithinItsHeight(t *testing.T) {
	c := discussCard()
	for i := range 30 {
		c.Thread = append(c.Thread, FlowCardTurn{Owner: i%2 == 0, Text: fmt.Sprintf("turn %02d", i)})
	}
	o := NewFlowCardOverlay(c)
	o.SetSize(100, 40)
	out := renderFlowCard(o)
	assert.Contains(t, out, "turn 29", "the newest entry shows")
	assert.NotContains(t, out, "turn 00", "the oldest is scrolled off")
	assert.Contains(t, out, "pgup")
	assert.LessOrEqual(t, lipgloss.Height(o.Render()), 40)

	for range 10 {
		o.HandleKeyPress(tea.KeyPressMsg{Code: tea.KeyPgUp})
	}
	up := renderFlowCard(o)
	assert.Contains(t, up, "turn 00", "pgup reaches the first entry")
	assert.NotContains(t, up, "turn 29")
	assert.LessOrEqual(t, lipgloss.Height(o.Render()), 40)

	for range 10 {
		o.HandleKeyPress(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	assert.Contains(t, renderFlowCard(o), "turn 29", "pgdown comes back to the newest")
}

func TestFlowCardOverlay_SetAskedClearsTheFieldAndSaysSo(t *testing.T) {
	o := NewFlowCardOverlay(discussCard())
	o.HandleKeyPress(capsKey("tab"))
	typeFlowCard(o, "why?")
	o.HandleKeyPress(capsKey("enter"))
	o.SetSending(true)
	o.SetAsked()
	out := renderFlowCard(o)
	assert.Contains(t, out, "asked the manager")
	assert.NotContains(t, out, "> why?")
	_, _, act := o.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardNone, act, "the field is empty")
}

func TestFlowCardOverlay_SetThreadWithNothingNewLeavesTheScrollAndTheNote(t *testing.T) {
	c := discussCard()
	for i := range 30 {
		c.Thread = append(c.Thread, FlowCardTurn{Owner: i%2 == 0, Text: fmt.Sprintf("turn %02d", i)})
	}
	o := NewFlowCardOverlay(c)
	o.SetSize(100, 40)
	renderFlowCard(o)
	for range 10 {
		o.HandleKeyPress(tea.KeyPressMsg{Code: tea.KeyPgUp})
	}
	o.SetAsked()
	o.SetThread(c.Thread, 0, false)
	out := renderFlowCard(o)
	assert.Contains(t, out, "turn 00", "the same thread keeps the scroll")
	assert.Contains(t, out, "asked the manager", "and the note")

	o.SetThread(append(c.Thread, FlowCardTurn{Text: "a new reply"}), 0, false)
	out = renderFlowCard(o)
	assert.Contains(t, out, "a new reply", "a new entry goes back to the newest")
	assert.NotContains(t, out, "asked the manager")
}

// Once the discussion has had its turns the card offers none, but Enter, which
// asked twelve times, must not now send the text as the answer.
func TestFlowCardOverlay_EnterNeverAnswersOnceTheDiscussionIsSpent(t *testing.T) {
	c := discussCard()
	c.Discuss = false
	c.Thread = []FlowCardTurn{{Owner: true, Text: "why?"}, {Text: "because"}}
	o := NewFlowCardOverlay(c)
	o.HandleKeyPress(capsKey("tab"))
	typeFlowCard(o, "rename it")
	_, _, act := o.HandleKeyPress(capsKey("enter"))
	assert.Equal(t, FlowCardNone, act)
	out := renderFlowCard(o)
	assert.Contains(t, out, "the discussion has had its turns")
	assert.Contains(t, out, "ctrl+s send as the answer")
	assert.NotContains(t, out, "enter send")
	_, text, act := o.HandleKeyPress(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	assert.Equal(t, FlowCardAnswer, act)
	assert.Equal(t, "rename it", text)
}

func TestFlowCardOverlay_SaysHowManyEarlierEntriesTheCardLeftOut(t *testing.T) {
	c := discussCard()
	c.Thread = []FlowCardTurn{{Owner: true, Text: "and the tests?"}, {Text: "they pass"}}
	c.Earlier = 6
	out := renderFlowCard(NewFlowCardOverlay(c))
	assert.Contains(t, out, "6 earlier entries not shown")
	c.Earlier = 0
	assert.NotContains(t, renderFlowCard(NewFlowCardOverlay(c)), "earlier")
}
