package overlay

import (
	"fmt"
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
	// flowCardGateLines is the same for a pipeline card, whose text is the
	// gate's own lines (the skeleton's stories, the draft's summary).
	flowCardGateLines = 20
	// flowCardNoteLines is the same for the reading and the recommendation,
	// which the manager writes as one line each.
	flowCardNoteLines = 4
	// flowCardPathLines is how many paths the card lists before "+N more".
	flowCardPathLines = 6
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

// FlowCardView is the question a FlowCardOverlay shows, copied from the
// daemon's card (core.FlowCard) when the overlay opens: ui/overlay imports no
// core, and a copy cannot change under the person reading it.
type FlowCardView struct {
	// Session is the title of the session the card is on, Run the name of
	// its run.
	Session, Run string
	// Kind is the question's kind, Story the story it concerns ("" for none).
	Kind, Story string
	// Text is the question as the engine asked it; Ask, Reading and
	// Recommend are the manager's wording of it, each "" when it gave none.
	Text, Ask, Reading, Recommend string
	// Paths are the files the question points at.
	Paths []string
	// Words are the answers the kind takes as listed words, numbered from 1
	// on the card; FreeText says it also takes a typed answer.
	Words []string
	// FreeText says the kind takes a typed answer.
	FreeText bool
}

// FlowCardOverlay is the TUI's answer form for a flow's question: the card's
// parts, a numbered list of its words and, for a kind that takes text, a
// field. It owns no request: HandleKeyPress reports an answer to send (a
// word, or the typed text), and the caller sends it and reports the model's
// reply (SetSending, SetError, or closing the form).
type FlowCardOverlay struct {
	card FlowCardView
	// text is the typed answer; typing says the keys go to it rather than to
	// the word list.
	text   []rune
	typing bool
	// sending marks an answer sent and unanswered; err is the refusal shown
	// in place of the hints.
	sending bool
	err     string
	width   int
}

var _ Overlay = (*FlowCardOverlay)(nil)

// NewFlowCardOverlay opens the form on a copy of c. A card that takes only
// text starts in the field; one that lists words starts on them, and `tab`
// moves to the field when it takes text too.
func NewFlowCardOverlay(c FlowCardView) *FlowCardOverlay {
	c.Paths = slices.Clone(c.Paths)
	c.Words = slices.Clone(c.Words)
	return &FlowCardOverlay{card: c, typing: c.FreeText && len(c.Words) == 0, width: 70}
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
// should be dismissed (esc or ctrl+c, which also work while an answer is in
// flight); submit reports an answer to send, which is answer: a listed word,
// or the typed text with its outer spaces cut.
func (o *FlowCardOverlay) HandleKeyPress(msg tea.KeyPressMsg) (closed bool, answer string, submit bool) {
	key := msg.String()
	if key == "esc" || key == "ctrl+c" {
		return true, "", false
	}
	if o.sending {
		return false, "", false
	}
	if key == "tab" {
		if o.card.FreeText && len(o.card.Words) > 0 {
			o.typing = !o.typing
			o.err = ""
		}
		return false, "", false
	}
	if !o.typing {
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			if n := int(key[0] - '1'); n < len(o.card.Words) {
				o.err = ""
				return false, o.card.Words[n], true
			}
		}
		return false, "", false
	}
	switch key {
	case "enter":
		if a := strings.TrimSpace(string(o.text)); a != "" {
			o.err = ""
			return false, a, true
		}
	case "backspace":
		if n := len(o.text); n > 0 {
			o.text = o.text[:n-1]
		}
		o.err = ""
	case "ctrl+u":
		o.text = nil
		o.err = ""
	default:
		if msg.Text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0 {
			o.text = append(o.text, []rune(msg.Text)...)
			o.err = ""
		}
	}
	return false, "", false
}

// HandleKey satisfies the Overlay interface. The app calls HandleKeyPress,
// for the answer.
func (o *FlowCardOverlay) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	closed, _, _ := o.HandleKeyPress(msg)
	return closed, nil
}

// SetSize satisfies the Overlay interface; the form uses the width.
func (o *FlowCardOverlay) SetSize(width, _ int) { o.width = width }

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

// Render draws the form.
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

	main := o.card.Ask
	if main == "" {
		main = o.card.Text
	}
	mainLines := flowCardTextLines
	if pipeline {
		mainLines = flowCardGateLines
	}
	b.WriteString(lines(main, mainLines))
	for _, s := range []struct{ label, text string }{{"The spec says", o.card.Reading}, {"The manager recommends", o.card.Recommend}} {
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

	if len(o.card.Words) > 0 || o.card.FreeText {
		b.WriteString("\n")
	}
	for i, w := range o.card.Words {
		style := flowCardNormalStyle
		if o.typing {
			style = flowCardHintStyle
		}
		b.WriteString(style.Render(fmt.Sprintf("  %d  %s", i+1, ui.CleanText(w))) + "\n")
	}
	if o.card.FreeText {
		if o.card.Kind == skeletonGate {
			b.WriteString(flowCardHintStyle.Render(para.Render("Or send the skeleton back with a note:")) + "\n")
		}
		line, style := "> "+ui.CleanText(string(o.text)), flowCardHintStyle
		if o.typing {
			line, style = line+"_", flowCardNormalStyle
		}
		b.WriteString(style.Render(para.Render(line)) + "\n")
	}

	b.WriteString("\n")
	switch {
	case o.sending:
		b.WriteString(flowCardHintStyle.Render("sending…"))
	case o.err != "":
		b.WriteString(flowCardErrStyle.Render(para.Render(ui.CleanText(o.err))))
	default:
		b.WriteString(flowCardHintStyle.Render(para.Render(o.hints())))
	}
	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ui.Accent).
		Padding(1, 2).
		Width(max(o.width, 50))
	return border.Render(b.String())
}

// hints is the footer's key help for the form as it stands.
func (o *FlowCardOverlay) hints() string {
	var h []string
	switch {
	case o.typing:
		h = append(h, "enter send")
	case len(o.card.Words) == 1:
		h = append(h, "1 answer")
	case len(o.card.Words) > 1:
		h = append(h, fmt.Sprintf("1-%d answer", len(o.card.Words)))
	}
	if o.card.FreeText && len(o.card.Words) > 0 {
		if o.typing {
			h = append(h, "tab pick a word")
		} else if o.card.Kind == skeletonGate {
			h = append(h, "tab type a note")
		} else {
			h = append(h, "tab type an answer")
		}
	}
	return strings.Join(append(h, "esc close"), " · ")
}
