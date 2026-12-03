package overlay

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/ui"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	// flowCardTextLines is how many lines the card draws of the question: it
	// can be a paragraph, and an overlay taller than the screen is cut at
	// both ends.
	flowCardTextLines = 10
	// flowCardNoteLines is the same for the reading and the recommendation,
	// which the manager writes as one line each.
	flowCardNoteLines = 4
	// flowCardGateLines is the same for a pipeline card, whose text is the
	// gate's own lines (the skeleton's stories, the draft's summary).
	flowCardGateLines = 20
	// flowCardPathLines is how many paths the card lists before "+N more".
	flowCardPathLines = 6
	// flowCardThreadLines is the discussion's window when the overlay has no
	// height, and flowCardThreadMin the least it gets on a short screen.
	flowCardThreadLines = 12
	flowCardThreadMin   = 4
)

// pipelineTitles names the cards of a pipeline by kind. They are literals
// because ui/overlay imports no core; a kind not here is an engine's question.
var pipelineTitles = map[string]string{
	"gate-draft":          "Pipeline gate · the skeleton",
	"gate-run":            "Pipeline gate · the draft",
	"pipeline-ended":      "Pipeline ended",
	"pipeline-unreadable": "Pipeline record unreadable",
}

// skeletonGate is the kind whose typed text is a note sent back to the
// design session.
const skeletonGate = "gate-draft"

// FlowCardOption is one fix the manager offers (core.FlowOption): an answer
// in the question's form, what it does with its pro and con, whether it is
// the redo, and whether it is the one the manager recommends.
type FlowCardOption struct {
	Answer, Note      string
	Redo, Recommended bool
}

// FlowCardTurn is one entry of the card's discussion (core.FlowTurn): the
// owner's message, or the manager's reply with the options it proposed,
// Replying while its turn runs and Failed saying why a turn gave no reply.
type FlowCardTurn struct {
	Owner    bool
	Text     string
	Options  []FlowCardOption
	Replying bool
	Failed   string
}

// FlowCardView is the question a FlowCardOverlay shows, copied from the
// daemon's card (core.FlowCard) when the overlay opens: ui/overlay imports no
// core, and a copy cannot change under the person reading it. Only the
// discussion (Thread, Replying) follows the card afterwards, through
// SetThread, so a reply shows without reopening the overlay.
type FlowCardView struct {
	// Session is the title of the session the card is on, Run the name of
	// its run.
	Session, Run string
	// Kind is the question's kind, Story the story it concerns ("" for none).
	Kind, Story string
	// Context is the manager's account of what happened, "" for none.
	Context string
	// Text is the question as the engine asked it; Ask, Reading and
	// Recommend are the manager's wording of it, each "" when it gave none.
	Text, Ask, Reading, Recommend string
	// Paths are the files the question points at.
	Paths []string
	// Options are the manager's fixes, numbered from 1 on the card before
	// the words.
	Options []FlowCardOption
	// Words are the answers the kind takes as listed words, numbered on
	// after the options; Meanings says what each does (a word may have
	// none).
	Words    []string
	Meanings map[string]string
	// FreeText says the kind takes a typed answer.
	FreeText bool
	// Thread is the card's discussion with the manager (its newest
	// entries; Earlier counts the older ones it leaves out), Discuss says
	// the card offers one, and Replying says the manager's turn still runs.
	Thread            []FlowCardTurn
	Earlier           int
	Discuss, Replying bool
}

// FlowCardAct is what a key press on the card asks the caller to send.
type FlowCardAct int

const (
	// FlowCardNone sends nothing.
	FlowCardNone FlowCardAct = iota
	// FlowCardAnswer sends the text as the question's answer (AnswerFlow).
	FlowCardAnswer
	// FlowCardAsk sends the text to the manager (DiscussFlow).
	FlowCardAsk
)

// FlowCardOverlay is the TUI's answer form for a flow's question: the card's
// parts, a numbered list of its options and words, the discussion and, for a
// card that takes text or offers a discussion, a field. It owns no request:
// HandleKeyPress reports what to send (an answer, or a message to the
// manager), and the caller sends it and reports the model's reply
// (SetSending, SetError, SetAsked, or closing the form).
type FlowCardOverlay struct {
	card FlowCardView
	// text is the typed text; typing says the keys go to it rather than to
	// the numbered list.
	text   []rune
	typing bool
	// sending marks a request sent and unanswered; err is the refusal shown
	// in place of the hints, note the line an ask's success leaves.
	sending bool
	err     string
	note    string
	width   int
	height  int
	// scroll is how many lines of the discussion are hidden below its
	// window, and window the window's height at the last render.
	scroll, window int
}

var _ Overlay = (*FlowCardOverlay)(nil)

// cloneOptions copies options, which hold no reference.
func cloneOptions(options []FlowCardOption) []FlowCardOption { return slices.Clone(options) }

// cloneThread copies thread and each turn's options.
func cloneThread(thread []FlowCardTurn) []FlowCardTurn {
	thread = slices.Clone(thread)
	for i := range thread {
		thread[i].Options = cloneOptions(thread[i].Options)
	}
	return thread
}

// sameTurn reports whether a and b are the same entry of a discussion.
func sameTurn(a, b FlowCardTurn) bool {
	return a.Owner == b.Owner && a.Text == b.Text && a.Replying == b.Replying && a.Failed == b.Failed &&
		slices.Equal(a.Options, b.Options)
}

// NewFlowCardOverlay opens the form on a copy of c. A card with nothing to
// pick starts in the field; one with options or words starts on them, and
// `tab` moves to the field when it has one.
func NewFlowCardOverlay(c FlowCardView) *FlowCardOverlay {
	c.Paths = slices.Clone(c.Paths)
	c.Words = slices.Clone(c.Words)
	c.Options = cloneOptions(c.Options)
	c.Meanings = maps.Clone(c.Meanings)
	c.Thread = cloneThread(c.Thread)
	o := &FlowCardOverlay{card: c, width: 70, window: flowCardThreadLines}
	o.typing = o.hasField() && len(o.picks()) == 0
	return o
}

// hasField reports whether the card has a text field: it takes a typed
// answer, or offers a discussion.
func (o *FlowCardOverlay) hasField() bool { return o.card.FreeText || o.card.Discuss }

// lastReply is the index of the newest reply that proposed options, the one
// whose options the keys pick, or -1 for none. A later reply in prose alone,
// or a turn that failed, leaves those options standing.
func (o *FlowCardOverlay) lastReply() int {
	for i := len(o.card.Thread) - 1; i >= 0; i-- {
		if t := o.card.Thread[i]; !t.Owner && len(t.Options) > 0 {
			return i
		}
	}
	return -1
}

// picks are the answers the number keys send, in their order: the card's
// options, its words, then the options of the newest reply that has some.
func (o *FlowCardOverlay) picks() []string {
	var p []string
	for _, opt := range o.card.Options {
		p = append(p, opt.Answer)
	}
	p = append(p, o.card.Words...)
	if i := o.lastReply(); i >= 0 {
		for _, opt := range o.card.Thread[i].Options {
			p = append(p, opt.Answer)
		}
	}
	return p
}

// SetThread replaces the discussion and the replying state with a fresher
// look at the same card. The question stays as it opened. A look that
// changed neither changes nothing; one that did takes the window back to
// the newest entry, and the note an ask left goes. Every view change in the
// fleet brings a look, so resetting on each would undo the owner's scroll.
func (o *FlowCardOverlay) SetThread(thread []FlowCardTurn, earlier int, replying bool) {
	if replying == o.card.Replying && earlier == o.card.Earlier && slices.EqualFunc(thread, o.card.Thread, sameTurn) {
		return
	}
	o.card.Thread = cloneThread(thread)
	o.card.Earlier = earlier
	o.card.Replying = replying
	o.scroll = 0
	o.note = ""
}

// SetAsked ends an ask's hold on its success: the field empties and the form
// says the manager was asked, until its reply comes.
func (o *FlowCardOverlay) SetAsked() {
	o.sending = false
	o.text = nil
	o.err = ""
	o.note = "asked the manager"
}

// SetSending marks an answer as sent and unanswered: the form holds its
// state and ignores every key but the one that closes it.
func (o *FlowCardOverlay) SetSending(sending bool) { o.sending = sending }

// SetError shows the model's refusal in the form and ends the hold, so the
// owner can answer again. The next edit clears it.
func (o *FlowCardOverlay) SetError(msg string) {
	o.err = msg
	o.sending = false
}

// HandleKeyPress processes one key press. closed reports that the form
// should be dismissed (esc or ctrl+c, which also work while a request is in
// flight); act says what text is to be sent as: an answer (a number key's
// option or word, the typed text on Enter when the card offers no
// discussion, or on ctrl+s when it takes a typed answer) or a message to the
// manager (the typed text on Enter, when the card offers a discussion and
// the manager is not replying). Typed text has its outer spaces cut.
func (o *FlowCardOverlay) HandleKeyPress(msg tea.KeyPressMsg) (closed bool, text string, act FlowCardAct) {
	key := msg.String()
	if key == "esc" || key == "ctrl+c" {
		return true, "", FlowCardNone
	}
	if o.sending {
		return false, "", FlowCardNone
	}
	switch key {
	case "pgup":
		o.scroll += max(o.window, 1)
		return false, "", FlowCardNone
	case "pgdown":
		o.scroll = max(o.scroll-max(o.window, 1), 0)
		return false, "", FlowCardNone
	case "tab":
		if o.hasField() && len(o.picks()) > 0 {
			o.typing = !o.typing
			o.err = ""
		}
		return false, "", FlowCardNone
	}
	if !o.typing {
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			if n, picks := int(key[0]-'1'), o.picks(); n < len(picks) {
				o.err = ""
				return false, picks[n], FlowCardAnswer
			}
		}
		return false, "", FlowCardNone
	}
	typed := strings.TrimSpace(string(o.text))
	switch key {
	case "enter":
		switch {
		case typed == "" || o.spent():
		case !o.card.Discuss:
			o.err = ""
			return false, typed, FlowCardAnswer
		case !o.card.Replying:
			o.err = ""
			return false, typed, FlowCardAsk
		}
	case "ctrl+s":
		if o.card.FreeText && typed != "" {
			o.err = ""
			return false, typed, FlowCardAnswer
		}
	case "backspace":
		if n := len(o.text); n > 0 {
			o.text = o.text[:n-1]
		}
		o.edited()
	case "ctrl+u":
		o.text = nil
		o.edited()
	default:
		if msg.Text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
			o.text = append(o.text, []rune(msg.Text)...)
			o.edited()
		}
	}
	return false, "", FlowCardNone
}

// spent reports whether the card's discussion has had its turns: it has a
// thread but offers no more. Enter, which asked until then, answers nothing
// there; an answer takes ctrl+s, as an accidental answer can't be taken back.
func (o *FlowCardOverlay) spent() bool { return !o.card.Discuss && len(o.card.Thread) > 0 }

// edited clears what the last request left: its refusal, or its note.
func (o *FlowCardOverlay) edited() {
	o.err = ""
	o.note = ""
}

// HandleKey satisfies the Overlay interface. The app calls HandleKeyPress,
// for the answer.
func (o *FlowCardOverlay) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	closed, _, _ := o.HandleKeyPress(msg)
	return closed, nil
}

// SetSize satisfies the Overlay interface: the form fits the width, and its
// discussion scrolls within what the height leaves.
func (o *FlowCardOverlay) SetSize(width, height int) {
	o.width = width
	o.height = height
}

// View satisfies the Overlay interface.
func (o *FlowCardOverlay) View() string { return o.Render() }

var flowCardTitleStyle, flowCardLabelStyle, flowCardNormalStyle, flowCardHintStyle, flowCardErrStyle lipgloss.Style

func init() { ui.RegisterThemeHook(rebuildFlowCardStyles) }

func rebuildFlowCardStyles() {
	flowCardTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(ui.Accent)
	flowCardLabelStyle = lipgloss.NewStyle().Bold(true).Foreground(ui.Text)
	flowCardNormalStyle = lipgloss.NewStyle().Foreground(ui.Text)
	flowCardHintStyle = lipgloss.NewStyle().Foreground(ui.Faint)
	flowCardErrStyle = lipgloss.NewStyle().Foreground(ui.ErrorColor)
}

// clipLines keeps the first n lines of s, the last of them an ellipsis when
// s had more.
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n-1], "\n") + "\n…"
}

// Render draws the form: the question's parts, the numbered options and
// words, the discussion in a window that fits what the height leaves, the
// field, and the footer.
func (o *FlowCardOverlay) Render() string {
	// The box is o.width wide with its border (lipgloss v2), and its padding
	// takes two columns each side.
	inner := max(o.width, 50) - 6
	para := lipgloss.NewStyle().Width(inner)
	text := func(s string, lines int) string {
		return flowCardNormalStyle.Render(clipLines(para.Render(ui.CleanText(s)), lines)) + "\n"
	}
	// lines keeps s's own line breaks (CleanText would turn them into
	// spaces), cleaning and wrapping each line, and cuts to n rows.
	lines := func(s string, n int) string {
		var rows []string
		for _, line := range strings.Split(s, "\n") {
			rows = append(rows, para.Render(ui.CleanText(line)))
		}
		return flowCardNormalStyle.Render(clipLines(strings.Join(rows, "\n"), n)) + "\n"
	}

	var b strings.Builder
	title, pipeline := pipelineTitles[o.card.Kind]
	if !pipeline {
		title = "Flow question · " + o.card.Kind
	}
	b.WriteString(flowCardTitleStyle.Render(ui.CleanText(title)) + "\n")
	var where []string
	for _, p := range []string{o.card.Session, o.card.Run, o.card.Story} {
		if p != "" {
			where = append(where, ui.CleanText(p))
		}
	}
	if len(where) > 0 {
		b.WriteString(flowCardHintStyle.Render(para.Render(strings.Join(where, " · "))) + "\n")
	}
	b.WriteString("\n")

	if o.card.Context != "" {
		b.WriteString(flowCardLabelStyle.Render("What happened") + "\n")
		b.WriteString(text(o.card.Context, flowCardNoteLines) + "\n")
	}
	main := o.card.Ask
	if main == "" {
		main = o.card.Text
	}
	mainLines := flowCardTextLines
	if pipeline {
		mainLines = flowCardGateLines
	}
	b.WriteString(lines(main, mainLines))
	notes := []struct{ label, text string }{{"The spec says", o.card.Reading}}
	if !slices.ContainsFunc(o.card.Options, func(opt FlowCardOption) bool { return opt.Recommended }) {
		// An option the manager picked carries its own mark.
		notes = append(notes, struct{ label, text string }{"The manager recommends", o.card.Recommend})
	}
	for _, s := range notes {
		if s.text != "" {
			b.WriteString("\n" + flowCardLabelStyle.Render(s.label) + "\n")
			b.WriteString(text(s.text, flowCardNoteLines))
		}
	}
	if len(o.card.Paths) > 0 {
		b.WriteString("\n" + flowCardLabelStyle.Render("Paths") + "\n")
		for i, p := range o.card.Paths {
			if i == flowCardPathLines {
				b.WriteString(flowCardHintStyle.Render(fmt.Sprintf("+%d more", len(o.card.Paths)-flowCardPathLines)) + "\n")
				break
			}
			b.WriteString(text(p, 2))
		}
	}

	pick := flowCardNormalStyle
	if o.typing {
		pick = flowCardHintStyle
	}
	n := 0
	if len(o.card.Options) > 0 || len(o.card.Words) > 0 || o.hasField() {
		b.WriteString("\n")
	}
	for _, opt := range o.card.Options {
		n++
		b.WriteString(o.option(pick, para, n, opt))
	}
	for _, w := range o.card.Words {
		n++
		b.WriteString(pick.Render(para.Render(fmt.Sprintf("  %d  %s", n, ui.CleanText(w)))) + "\n")
		if m := o.card.Meanings[w]; m != "" {
			b.WriteString(flowCardHintStyle.Render(lipgloss.NewStyle().Width(inner).PaddingLeft(5).Render(ui.CleanText(m))) + "\n")
		}
	}
	top := b.String()

	var field string
	if o.hasField() {
		line, style := "> "+ui.CleanText(string(o.text)), flowCardHintStyle
		if o.typing {
			line, style = line+"_", flowCardNormalStyle
		}
		field = style.Render(para.Render(line)) + "\n"
		if o.card.Kind == skeletonGate {
			field = flowCardHintStyle.Render(para.Render("Or send the skeleton back with a note:")) + "\n" + field
		}
	}

	var foot strings.Builder
	foot.WriteString("\n")
	switch {
	case o.card.Replying:
		foot.WriteString(flowCardHintStyle.Render("the manager is replying…") + "\n")
	case o.spent():
		foot.WriteString(flowCardHintStyle.Render("the discussion has had its turns: answer the question") + "\n")
	case o.note != "":
		foot.WriteString(flowCardHintStyle.Render(o.note) + "\n")
	}
	switch {
	case o.sending:
		foot.WriteString(flowCardHintStyle.Render("sending…"))
	case o.err != "":
		foot.WriteString(flowCardErrStyle.Render(para.Render(ui.CleanText(o.err))))
	default:
		foot.WriteString(flowCardHintStyle.Render(para.Render(o.hints())))
	}

	thread := o.threadLines(pick, para, n)
	var discussion string
	if len(thread) > 0 {
		// The border and the padding take four lines, the label and the
		// blank line above it two, and the earlier count one more.
		o.window = flowCardThreadLines
		if o.height > 0 {
			used := lipgloss.Height(top) + lipgloss.Height(field) + lipgloss.Height(foot.String()) + 4 + 2
			if o.card.Earlier > 0 {
				used++
			}
			o.window = max(o.height-used, flowCardThreadMin)
		}
		o.scroll = min(o.scroll, max(len(thread)-o.window, 0))
		end := len(thread) - o.scroll
		begin := max(end-o.window, 0)
		label := "Discussion"
		if len(thread) > o.window {
			label = fmt.Sprintf("Discussion · lines %d-%d of %d", begin+1, end, len(thread))
		}
		discussion = "\n" + flowCardLabelStyle.Render(label) + "\n"
		if o.card.Earlier > 0 && begin == 0 {
			discussion += flowCardHintStyle.Render(fmt.Sprintf("%d earlier entries not shown", o.card.Earlier)) + "\n"
		}
		discussion += strings.Join(thread[begin:end], "\n") + "\n"
	}

	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.Accent).
		Padding(1, 2).
		Width(max(o.width, 50))
	return border.Render(top + discussion + field + foot.String())
}

// option draws one option numbered n: its answer, a mark on the one the
// manager picked, and what it does with its pro and con under it. n 0 draws
// it with a dash, for an older reply's options, which no key picks.
func (o *FlowCardOverlay) option(style, para lipgloss.Style, n int, opt FlowCardOption) string {
	num := "-"
	if n > 0 {
		num = fmt.Sprint(n)
	}
	line := fmt.Sprintf("  %s  %s", num, ui.CleanText(opt.Answer))
	if opt.Recommended {
		line += "  · the manager's pick"
	}
	out := style.Render(para.Render(line)) + "\n"
	if opt.Note != "" {
		out += flowCardHintStyle.Render(lipgloss.NewStyle().Width(para.GetWidth()).PaddingLeft(5).Render(ui.CleanText(opt.Note))) + "\n"
	}
	return out
}

// threadLines draws the discussion as lines, oldest first: each entry's
// author, its text, and a reply's options, the last reply's numbered on from
// n.
func (o *FlowCardOverlay) threadLines(pick, para lipgloss.Style, n int) []string {
	last := o.lastReply()
	var b strings.Builder
	for i, turn := range o.card.Thread {
		who := "manager"
		switch {
		case turn.Owner:
			who = "you"
		case turn.Replying:
			who = "manager · replying…"
		}
		b.WriteString(flowCardLabelStyle.Render(who) + "\n")
		if turn.Text != "" {
			b.WriteString(flowCardNormalStyle.Render(para.Render(ui.CleanText(turn.Text))) + "\n")
		}
		if turn.Failed != "" {
			b.WriteString(flowCardErrStyle.Render(para.Render("no reply: "+ui.CleanText(turn.Failed))) + "\n")
		}
		for _, opt := range turn.Options {
			num := 0
			if i == last {
				n++
				num = n
			}
			b.WriteString(o.option(pick, para, num, opt))
		}
	}
	s := strings.TrimSuffix(b.String(), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// hints is the footer's key help for the form as it stands.
func (o *FlowCardOverlay) hints() string {
	var h []string
	picks := len(o.picks())
	switch {
	case o.typing && (o.card.Discuss || o.spent()):
		if o.card.Discuss && !o.card.Replying {
			h = append(h, "enter ask the manager")
		}
		if o.card.FreeText {
			h = append(h, "ctrl+s send as the answer")
		}
	case o.typing:
		h = append(h, "enter send")
	case picks == 1:
		h = append(h, "1 answer")
	case picks > 1:
		h = append(h, fmt.Sprintf("1-%d answer", min(picks, 9)))
	}
	if o.hasField() && picks > 0 {
		switch {
		case o.typing:
			h = append(h, "tab pick an answer")
		case o.card.Discuss:
			h = append(h, "tab write to the manager")
		case o.card.Kind == skeletonGate:
			h = append(h, "tab type a note")
		default:
			h = append(h, "tab type an answer")
		}
	}
	if len(o.card.Thread) > 0 {
		h = append(h, "pgup/pgdown scroll")
	}
	return strings.Join(append(h, "esc close"), " · ")
}
