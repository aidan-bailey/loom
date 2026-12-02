package flowview

import (
	"os"
	"path/filepath"
	"time"

	"github.com/aidan-bailey/loom/internal/flowcore"
)

// replyMax is the most of a reply's text a card carries, in bytes; a longer
// one is cut and names its report.
const replyMax = 6 << 10

// ThreadEntry is one entry of a parked question's discussion as its card
// shows it (spec docs/superpowers/specs/2026-12-02-manager-card-discussion-design.md
// §5): the owner's message (Owner), or the manager's reply to it, read from
// the turn's agent record: its text and options, Replying while the record
// says the turn runs, with Job its agent job (core, which holds the queue,
// judges whether the job still runs), or Failed saying why it ended without
// one. Run names the turn.
type ThreadEntry struct {
	Owner    bool
	Text     string
	Options  []flowcore.Option
	Replying bool
	Job      int64
	Failed   string
	Run      string
}

// threadOf is turns as entries: each owner message, then the manager's
// reply from its turn's record in agents, whose options keep takes.
func threadOf(agents string, turns []flowcore.Turn, keep func(flowcore.Option) bool) []ThreadEntry {
	var out []ThreadEntry
	for _, tu := range turns {
		out = append(out, ThreadEntry{Owner: true, Text: tu.Text, Run: tu.Run}, replyOf(agents, tu.Run, keep))
	}
	return out
}

// replyOf is the manager's entry for turn run.
func replyOf(agents, run string, keep func(flowcore.Option) bool) ThreadEntry {
	e := ThreadEntry{Run: run}
	rec, err := flowcore.LoadAgent(agents, run)
	switch {
	case err != nil:
		e.Failed = "its record can't be read: " + err.Error()
		return e
	case !rec.Ended():
		e.Replying = true
		if n := len(rec.Jobs); n > 0 {
			e.Job = int64(rec.Jobs[n-1].ID)
		}
		return e
	}
	path := filepath.Join(agents, run, "report.md")
	report, err := os.ReadFile(path)
	if err != nil || rec.Report == "" {
		e.Failed = rec.Why
		if e.Failed == "" {
			e.Failed = rec.Status
		}
		return e
	}
	text, opts := flowcore.ReadReply(string(report))
	if len(text) > replyMax {
		text = cutUTF8(text, replyMax) + "… (the whole reply: " + path + ")"
	}
	e.Text = text
	for _, o := range opts {
		if keep(o) {
			e.Options = append(e.Options, o)
		}
	}
	return e
}

// threadMod is the newest mtime of turns' records and reports in agents, the
// zero time for none: a reply lands in those files alone, and the flow's
// Updated, which reads a board again on a client, must move with it.
func threadMod(agents string, turns []flowcore.Turn) time.Time {
	var t time.Time
	for _, tu := range turns {
		for _, p := range []string{flowcore.AgentPath(agents, tu.Run), filepath.Join(agents, tu.Run, "report.md")} {
			if info, err := os.Stat(p); err == nil && info.ModTime().After(t) {
				t = info.ModTime()
			}
		}
	}
	return t
}

// cutUTF8 is s cut to at most n bytes, never inside a rune.
func cutUTF8(s string, n int) string {
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// keepOption is the check an option of q's thread passes: the answer q
// takes, in a draft when draft is set, never stop, and on a draft's last
// round only continue (the judge's own rule, flowcore.Judge).
func keepOption(q flowcore.Question, draft bool) func(flowcore.Option) bool {
	return func(o flowcore.Option) bool {
		switch {
		case o.Answer == "" || o.Answer == flowcore.WordStop:
			return false
		case q.Last:
			return o.Answer == flowcore.WordContinue
		case draft:
			_, err := flowcore.CheckDraftAnswer(q.Kind, o.Answer)
			return err == nil
		}
		_, err := flowcore.CheckAnswer(q.Kind, o.Answer)
		return err == nil
	}
}

// discussOf is the open question q's thread in c, whether its card offers a
// discussion (the run has a spec and the thread is under its limit), and
// the newest mtime of its turns' files (threadMod).
func discussOf(stateDir string, c *flowcore.Common, q flowcore.Question, draft bool) ([]ThreadEntry, bool, time.Time) {
	turns := c.Threads[q.Key]
	agents := filepath.Join(stateDir, "agents")
	return threadOf(agents, turns, keepOption(q, draft)), c.Spec != "" && len(turns) < flowcore.DiscussTurns, threadMod(agents, turns)
}
