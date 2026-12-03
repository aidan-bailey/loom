package web

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	neturl "net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aidan-bailey/loom/attention"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/internal/flowrun"
	"github.com/aidan-bailey/loom/internal/flowview"
	"github.com/aidan-bailey/loom/session"
)

// The decisions behind a push: which transition of which session is one, and
// what it says. push.go owns the queue, the sender and the route.

const (
	pushWaiting   = "waiting"
	pushFinished  = "finished"
	pushDone      = "done"
	pushEscalated = "escalated"
	// pushAsks is a flow run's question for the owner (a flow card);
	// pushFlowEnded a flow run's end.
	pushAsks      = "asks"
	pushFlowEnded = "flow_ended"
)

// pushFinishedBody is what a finished push says: the session's last message
// stays out of it, since a lock screen shows the body to whoever holds the
// phone. A done push shows the stop classifier's one-line gist instead
// (pushDoneBody), the owner's choice (stop verdicts spec §2).
const pushFinishedBody = "Finished; ready for your next message"

// pushJob is one push worked out from a transition, before it is addressed to
// any device. Badge counts the sessions that need you across every workspace
// once the transition is applied.
type pushJob struct {
	Kind    string
	Session core.InstanceID
	Title   string
	Body    string
	Badge   int
	// Mockup: the push opens the session's mockup tab (opensMockup).
	Mockup bool
	// Workspace and Issue name an escalated push's issue, which has no
	// session: its Topic is made from them.
	Workspace core.WorkspaceID
	Issue     int
	// Plan is the plan of the flow an asks or flow_ended push is about: it
	// opens that flow's board, not the newest one.
	Plan string
}

// pushPayload is the JSON the service worker reads (sw.js: data.<key>).
type pushPayload struct {
	Kind    string          `json:"kind"`
	Session core.InstanceID `json:"session"`
	Title   string          `json:"title"`
	Body    string          `json:"body"`
	Badge   int             `json:"badge"`
	URL     string          `json:"url"`
}

// payload is the job as the service worker receives it, before encryption.
func (j pushJob) payload() ([]byte, error) {
	url := fmt.Sprintf("/#s/%d", j.Session)
	if j.Mockup {
		url += "/mockup"
	}
	if j.Kind == pushEscalated {
		url = "/"
	}
	if j.Kind == pushAsks || j.Kind == pushFlowEnded {
		url = fmt.Sprintf("/#s/%d/flow", j.Session)
		if j.Plan != "" {
			url += "?plan=" + neturl.QueryEscape(j.Plan)
		}
	}
	return json.Marshal(pushPayload{
		Kind:    j.Kind,
		Session: j.Session,
		Title:   j.Title,
		Body:    j.Body,
		Badge:   j.Badge,
		URL:     url,
	})
}

// urgency is the push's Urgency header: a session waiting for you is worth
// waking the phone, a finished one can wait for its next wake.
func (j pushJob) urgency() string {
	if j.Kind == pushWaiting || j.Kind == pushEscalated || j.Kind == pushAsks {
		return "high"
	}
	return "normal"
}

// topic is the push's Topic header, one per session, so a phone that was
// offline gets only each session's latest push: the session ID's 8 bytes,
// big-endian, as unpadded base64url, always 11 characters. Apple refuses a
// Topic whose length is 1 mod 4 (spec, "Push"), so "s<id>" would fail for
// every 4- and 8-digit ID.
//
// An escalated push has no session: its topic is one per workspace and issue,
// the same 8 bytes with the top bit set (a session's ID never has it), from
// the workspace ID's low 31 bits and the issue number, so an offline phone
// keeps each escalation.
func (j pushJob) topic() string {
	id := uint64(j.Session)
	if j.Kind == pushEscalated {
		id = 1<<63 | (uint64(j.Workspace)&0x7fffffff)<<32 | uint64(uint32(j.Issue))
	}
	return base64.RawURLEncoding.EncodeToString(binary.BigEndian.AppendUint64(nil, id))
}

// pushSeen is what the last projection showed of one session, and what its
// current wait has pushed: pushedReason and pushedDetail are the last
// non-empty reason and tool summary a Prompting stretch pushed (or began
// with, after a baseline), which a later projection is compared with.
type pushSeen struct {
	status       session.Status
	pushedReason string
	pushedDetail string
	// owed is set while a Running→Ready edge waits on its turn's verdict
	// (VerdictPending); judged is the last turn (VerdictStop) whose verdict
	// the watch acted on, or saw in a baseline.
	owed   bool
	judged time.Time
}

// pushWatch works out the pushes a projection implies by comparing each
// session with the last one it saw. The first projection of a workspace is a
// baseline and implies nothing, so a daemon restart sends no flood. It is
// touched by one goroutine, the drain's.
type pushWatch struct {
	seen  map[core.WorkspaceID]map[core.InstanceID]pushSeen
	needs map[core.WorkspaceID]int
	// since is when each workspace's baseline was taken: a turn that ended
	// before it never pushes, since a restart replays every session's last
	// turn and its verdict comes back after the baseline.
	since map[core.WorkspaceID]time.Time
	now   func() time.Time

	// escalated is each served workspace's escalations as the last
	// projection listed them: present once the workspace's watch has loaded
	// (Watch.Loaded) and so has a baseline.
	escalated map[core.WorkspaceID]map[escalationKey]bool

	// flows is what each workspace's last projection showed of its
	// sessions' flows; a workspace with no entry has no baseline yet.
	flows map[core.WorkspaceID]map[core.InstanceID]flowSeen
}

// flowKey is a flow card as the watch tells one from another: the run and
// the card's key, so a run's next question is a new card.
type flowKey struct {
	run, key string
}

// flowSeen is what one session's flows showed in the last projection: the
// cards it listed and the runs it showed as running or parked.
type flowSeen struct {
	cards map[flowKey]bool
	live  map[string]bool
}

// escalationKey identifies one escalation of a workspace: its issue and the
// moment the watcher recorded it, so an issue escalated again is a new one.
type escalationKey struct {
	issue int
	at    int64
}

func newPushWatch() *pushWatch {
	return &pushWatch{
		seen:      map[core.WorkspaceID]map[core.InstanceID]pushSeen{},
		needs:     map[core.WorkspaceID]int{},
		since:     map[core.WorkspaceID]time.Time{},
		escalated: map[core.WorkspaceID]map[escalationKey]bool{},
		flows:     map[core.WorkspaceID]map[core.InstanceID]flowSeen{},
		now:       time.Now,
	}
}

// forget drops what it knows of every workspace the model no longer serves,
// so one served again starts over with a baseline.
func (w *pushWatch) forget(served []core.WorkspaceView) {
	keep := make(map[core.WorkspaceID]bool, len(served))
	for _, v := range served {
		keep[v.ID] = true
	}
	for ws := range w.seen {
		if !keep[ws] {
			delete(w.seen, ws)
			delete(w.needs, ws)
			delete(w.since, ws)
		}
	}
	for ws := range w.escalated {
		if !keep[ws] {
			delete(w.escalated, ws)
		}
	}
	for ws := range w.flows {
		if !keep[ws] {
			delete(w.flows, ws)
		}
	}
}

// observe takes a workspace's whole projection and returns the pushes it
// implies, in the projection's order:
//   - waiting: a session enters Prompting, or stays in it with a non-empty
//     reason or tool summary that differs from the last non-empty one the
//     stretch pushed, or appears already Prompting after the workspace's
//     baseline. A reason or summary that is cleared, or returns to the one
//     already pushed, is the same wait; leaving Prompting ends the stretch.
//     A needs_you verdict on a turn pushes waiting too;
//   - done: a done verdict on a turn;
//   - finished: a started session goes from Running to Ready. While the stop
//     classifier judges the turn (VerdictPending) the push is owed instead,
//     and the verdict decides it: finished for stopped or for no verdict at
//     all, none for waiting, and dropped when the session leaves Ready first.
//
// A turn's verdict (VerdictStop) pushes at most once, and a turn that ended
// before the workspace's baseline never pushes. Workspace terminals never
// push and are not counted.
func (w *pushWatch) observe(ws core.WorkspaceID, views []core.InstanceView) []pushJob {
	prev, baselined := w.seen[ws]
	if !baselined {
		w.since[ws] = w.now()
	}
	since := w.since[ws]
	next := make(map[core.InstanceID]pushSeen, len(views))
	needs := 0
	var jobs []pushJob
	for _, v := range views {
		if v.IsWorkspaceTerminal {
			continue
		}
		before, known := prev[v.ID]
		now := pushSeen{status: v.Status, owed: before.owed, judged: before.judged}
		entering := v.Status == session.Prompting && (!known || before.status != session.Prompting)
		changed := false
		switch {
		case entering:
			now.pushedReason, now.pushedDetail = v.WaitReason, v.WaitDetail
		case v.Status == session.Prompting:
			now.pushedReason, now.pushedDetail = before.pushedReason, before.pushedDetail
			if v.WaitReason != "" && v.WaitReason != before.pushedReason {
				now.pushedReason, changed = v.WaitReason, true
			}
			if v.WaitDetail != "" && v.WaitDetail != before.pushedDetail {
				now.pushedDetail, changed = v.WaitDetail, true
			}
		}
		if group, _ := groupOf(v); group == groupNeedsYou {
			needs++
		}
		if !baselined {
			if v.VerdictStop.After(now.judged) {
				now.judged = v.VerdictStop
			}
			next[v.ID] = now
			continue
		}
		finished := known && before.status == session.Running && v.Status == session.Ready && v.Started
		switch {
		case entering || changed:
			jobs = append(jobs, pushJob{Kind: pushWaiting, Session: v.ID, Title: pushTitle(v), Body: pushWaitBody(v), Mockup: opensMockup(v)})
		case finished && (v.VerdictPending || v.Verdict != ""):
			now.owed = true
		case finished:
			jobs = append(jobs, finishedJob(v))
		}
		if v.Status != session.Ready {
			now.owed = false
		}
		if job, ok := verdictPush(v, &now, since); ok {
			jobs = append(jobs, job)
		}
		next[v.ID] = now
	}
	w.seen[ws], w.needs[ws] = next, needs
	badge := w.badge()
	for i := range jobs {
		jobs[i].Badge = badge
	}
	return jobs
}

// observeFlows takes a workspace's whole projection, right after observe
// counted it, and returns the pushes its sessions' flows imply, in the
// projection's order. A workspace's first projection is a baseline: it
// records every card and every running or parked run and pushes nothing, so
// a daemon restart sends no flood. After it:
//   - asks: a flow with a card whose run and key the session's previous
//     projection did not list pushes once, as the baseline of a session new
//     after it lists nothing;
//   - flow_ended: a flow whose run (or draft) the previous projection showed
//     running or parked and whose status is now ended (flowrun.Ended) pushes
//     once. A run or draft first seen ended, or whose engine is only lost,
//     pushes nothing, nor does an engine that is its pipeline's own (ownEngine):
//     its gate-run and pipeline-ended cards say it.
//
// What it remembers is rebuilt from the projection, so it never outgrows the
// views, and workspace terminals are skipped.
func (w *pushWatch) observeFlows(ws core.WorkspaceID, views []core.InstanceView) []pushJob {
	prev, baselined := w.flows[ws]
	next := make(map[core.InstanceID]flowSeen, len(views))
	var jobs []pushJob
	for _, v := range views {
		if v.IsWorkspaceTerminal {
			continue
		}
		before := prev[v.ID]
		seen := flowSeen{cards: map[flowKey]bool{}, live: map[string]bool{}}
		for _, f := range v.Flows {
			if f.Card != nil {
				key := flowKey{run: f.Card.Run, key: f.Card.Key}
				seen.cards[key] = true
				if baselined && !before.cards[key] {
					jobs = append(jobs, cardPush(v, f))
				}
			}
			switch {
			case f.Run == "":
			case f.Status == flowrun.Running || f.Status == flowrun.Parked:
				seen.live[f.Run] = true
			case baselined && flowrun.Ended(f.Status) && before.live[f.Run] && !ownEngine(f):
				jobs = append(jobs, pushJob{Kind: pushFlowEnded, Session: v.ID, Title: pushTitle(v), Body: flowEndedBody(f), Plan: f.Plan})
			}
		}
		next[v.ID] = seen
	}
	w.flows[ws] = next
	badge := w.badge()
	for i := range jobs {
		jobs[i].Badge = badge
	}
	return jobs
}

// cardPush is the push of a flow card new since the last projection: a
// pipeline card says its gate or its end, every other card its ask. A gate
// card and an unreadable one are asks (the Waiting toggle, high urgency); a
// pipeline's end is a flow end (the Finished toggle).
func cardPush(v core.InstanceView, f core.FlowSummary) pushJob {
	job := pushJob{Kind: pushAsks, Session: v.ID, Title: pushTitle(v), Plan: f.Plan}
	title := pushPlain(f.Title, 80)
	switch f.Card.Kind {
	case core.FlowCardGateDraft:
		job.Body = title + ": approve the skeleton"
	case core.FlowCardGateRun:
		job.Body = title + ": drafted, start the run?"
	case core.FlowCardPipelineUnreadable:
		job.Body = title + ": the pipeline needs fixing by hand"
	case core.FlowCardPipelineEnded:
		outcome := ""
		if f.Pipeline != nil {
			outcome = pushPlain(f.Pipeline.Outcome, attention.MaxGist)
		}
		if outcome == "" {
			outcome = "ended"
		}
		job.Kind, job.Body = pushFlowEnded, title+": "+outcome
	default:
		job.Body = flowAsksBody(f.Card)
	}
	return job
}

// ownEngine reports whether f's engine is its pipeline's own: a record this
// build reads and an engine that names it. Such an engine's end is said by
// the pipeline's cards, so it pushes none of its own; a record of a newer
// loom, which this build never moves, announces nothing else.
func ownEngine(f core.FlowSummary) bool {
	return f.Pipeline != nil && !f.Pipeline.Newer() && f.EnginePipeline == f.Pipeline.ID
}

// flowEndedBody is a flow end's push body: the plan's title and how the
// engine ended, "drafted" for a draft that ended done.
func flowEndedBody(f core.FlowSummary) string {
	if f.Kind == flowview.KindDraft && f.Status == flowrun.Done {
		return pushPlain(f.Title, 80) + ": drafted"
	}
	return pushPlain(f.Title, 80) + ": " + f.Status
}

// flowAsksBody is a flow card's push body: the manager's ask, else the
// question's text, one line cut to the gist's length.
func flowAsksBody(c *core.FlowCard) string {
	text := c.Ask
	if pushPlain(text, 1) == "" {
		text = c.Text
	}
	if text = pushPlain(text, attention.MaxGist); text != "" {
		return "flow asks: " + text
	}
	return "flow asks"
}

// finishedJob is v's finished push.
func finishedJob(v core.InstanceView) pushJob {
	return pushJob{Kind: pushFinished, Session: v.ID, Title: pushTitle(v), Body: pushFinishedBody, Mockup: opensMockup(v)}
}

// verdictPush is the push v's verdict implies, at most one per turn. A
// verdict on a Ready session's turn the watch has not acted on (VerdictStop
// after seen.judged) pushes as its kind says (needs_you waiting, done done,
// stopped finished when the turn owed a push, waiting nothing), unless the
// turn ended before the workspace's baseline (since). A pending call that
// ended with no verdict pays an owed push as finished. It updates seen.
func verdictPush(v core.InstanceView, seen *pushSeen, since time.Time) (pushJob, bool) {
	switch {
	case v.Status == session.Ready && v.Verdict != "" && v.VerdictStop.After(seen.judged):
		owed := seen.owed
		seen.judged, seen.owed = v.VerdictStop, false
		if v.VerdictStop.Before(since) {
			return pushJob{}, false
		}
		switch v.Verdict {
		case attention.NeedsYou:
			return pushJob{Kind: pushWaiting, Session: v.ID, Title: pushTitle(v), Body: pushWaitBody(v), Mockup: opensMockup(v)}, true
		case attention.Done:
			return pushJob{Kind: pushDone, Session: v.ID, Title: pushTitle(v), Body: pushDoneBody(v), Mockup: opensMockup(v)}, true
		case attention.Stopped:
			if owed {
				return finishedJob(v), true
			}
		}
	case seen.owed && !v.VerdictPending && v.Verdict == "":
		seen.owed = false
		return finishedJob(v), true
	}
	return pushJob{}, false
}

// opensMockup reports whether a push for v opens its mockup tab: its
// brainstorm companion's screen changed in the session's latest turn and
// no dialog waits on the session view, where it is answered. The app's
// fleet row follows the same rule (opensMockup in static/js/fleet.mjs).
func opensMockup(v core.InstanceView) bool {
	return v.Mockup.Screen != "" && v.Mockup.Fresh && len(v.Asks) == 0
}

// pushTitle is the notification's title: the session's.
func pushTitle(v core.InstanceView) string {
	if title := pushPlain(v.Title, 80); title != "" {
		return title
	}
	return "loom"
}

// pushWaitBody says why the session waits: what a stopped turn asks (the
// stop classifier's gist), else Claude's reason, then the tool summary of a
// permission request.
func pushWaitBody(v core.InstanceView) string {
	if v.Status == session.Ready && v.Verdict == attention.NeedsYou {
		if gist := pushPlain(v.VerdictGist, attention.MaxGist); gist != "" {
			return "asks: " + gist
		}
		return "Asks you"
	}
	reason := pushPlain(v.WaitReason, 80)
	detail := pushPlain(v.WaitDetail, 200)
	switch {
	case reason != "" && detail != "":
		return reason + " · " + detail
	case reason != "":
		return reason
	case detail != "":
		return detail
	}
	return "Waiting for you"
}

// pushDoneBody says what a done session finished: the stop classifier's
// gist, which a lock screen shows (stop verdicts spec §2).
func pushDoneBody(v core.InstanceView) string {
	if gist := pushPlain(v.VerdictGist, attention.MaxGist); gist != "" {
		return "Done: " + gist
	}
	return "Done"
}

// pushPlain makes s one line of at most limit runes: control characters and
// runs of white space become one space, and a longer text is cut with "…".
// It keeps a payload far under the 4096-byte record a push may carry.
func pushPlain(s string, limit int) string {
	flat := strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if utf8.RuneCountInString(flat) <= limit {
		return flat
	}
	return string([]rune(flat)[:limit-1]) + "…"
}

// badge counts the sessions that need you across every workspace, as the last
// projections left them.
func (w *pushWatch) badge() int {
	badge := 0
	for _, n := range w.needs {
		badge += n
	}
	return badge
}

// observeEscalations takes every served workspace's view and returns the
// escalated pushes it implies, one for each escalation of its watcher summary
// (Watch.Escalations) that the workspace's previous projection did not list,
// in the views' order and, within a workspace, the summary's. A workspace's
// baseline is its first projection whose Watch.Loaded is true: the watcher's
// memory loads on its first poll, so a projection before that lists nothing,
// and a baseline taken there would push every escalation the memory holds
// once it loads. A projection that is not loaded (the switch off, or a
// restart before the first poll) pushes nothing and drops the baseline, so
// the next loaded one starts over. forget drops a workspace the model no
// longer serves, so one served again starts over. The summary holds at most
// the 20 newest, so an escalation leaving it is never pushed again.
func (w *pushWatch) observeEscalations(views []core.WorkspaceView) []pushJob {
	var jobs []pushJob
	for _, v := range views {
		if !v.Watch.Loaded {
			delete(w.escalated, v.ID)
			continue
		}
		prev, baselined := w.escalated[v.ID]
		next := make(map[escalationKey]bool, len(v.Watch.Escalations))
		for _, e := range v.Watch.Escalations {
			key := escalationKey{issue: e.Issue, at: e.At.UnixNano()}
			next[key] = true
			if baselined && !prev[key] {
				jobs = append(jobs, escalationJob(v, e))
			}
		}
		w.escalated[v.ID] = next
	}
	badge := w.badge()
	for i := range jobs {
		jobs[i].Badge = badge
	}
	return jobs
}

// escalationJob is e's escalated push: the title names the workspace and the
// issue, the body the reason the watcher recorded, each one line.
func escalationJob(v core.WorkspaceView, e core.WatchEscalation) pushJob {
	label := pushPlain(v.Label, 80)
	if label == "" {
		label = "loom"
	}
	body := pushPlain(e.Reason, 200)
	if body == "" {
		body = "Escalated"
	}
	return pushJob{
		Kind:      pushEscalated,
		Title:     pushPlain(fmt.Sprintf("%s: issue #%d escalated", label, e.Issue), 80),
		Body:      body,
		Workspace: v.ID,
		Issue:     e.Issue,
	}
}
