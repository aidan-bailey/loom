package core

import (
	"encoding/json"
	"github.com/aidan-bailey/loom/feedback"
	"github.com/aidan-bailey/loom/remote/wire"

	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/buildsweep"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/mockup"
	"github.com/aidan-bailey/loom/session/transcript"
)

// The events whose fields hold an error encode it as a WireError, which
// keeps the message and the sentinel identities clients test (errors.Is).
// Every other event encodes as plain JSON.

type noticeJSON struct {
	Err  *WireError `json:",omitempty"`
	Info string     `json:",omitempty"`
	Req  ReqID      `json:",omitempty"`
}

// MarshalJSON encodes n with its error as a WireError.
func (n Notice) MarshalJSON() ([]byte, error) {
	return json.Marshal(noticeJSON{Err: ToWire(n.Err), Info: n.Info, Req: n.Req})
}

// UnmarshalJSON decodes a Notice MarshalJSON encoded.
func (n *Notice) UnmarshalJSON(b []byte) error {
	var j noticeJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*n = Notice{Err: FromWire(j.Err), Info: j.Info, Req: j.Req}
	return nil
}

type replyJSON struct {
	Req       ReqID
	ID        InstanceID
	Err       *WireError `json:",omitempty"`
	Notice    *WireError `json:",omitempty"`
	Issue     github.Issue
	Turns     transcript.Page
	Diff      git.Patch
	Mockup    mockup.Page
	JobLog    sched.LogRead
	Sweep     buildsweep.Report
	Job       sched.JobID
	Route     JobRoute
	Beliefs   sched.BeliefsPage
	Agent     AgentPage
	Note      feedback.NoteID
	Message   string `json:",omitempty"`
	Flow      FlowView
	Flows     FlowsView
	FlowDoc   FlowDocView
	Watch     WatchView
	LandQueue LandQueueView

	Terminal        string
	Enrollment      WorkerEnrollment
	WorkspaceRemote WorkspaceRemote
	WorkerFrames    []wire.Frame
	Chats           transcript.Index
	ChatArchive     session.ChatArchive
	Landing         git.Landing
	Pushed          git.Pushed
	Commands        CommandsView
	Interrupted     bool
}

// MarshalJSON encodes r with its errors as WireErrors.
func (r Reply) MarshalJSON() ([]byte, error) {
	return json.Marshal(replyJSON{Req: r.Req, ID: r.ID, Err: ToWire(r.Err), Notice: ToWire(r.Notice), Issue: r.Issue, Turns: r.Turns, Diff: r.Diff, Mockup: r.Mockup, JobLog: r.JobLog, Sweep: r.Sweep, Job: r.Job, Route: r.Route, Beliefs: r.Beliefs, Agent: r.Agent, Note: r.Note, Message: r.Message, Flow: r.Flow, Flows: r.Flows, FlowDoc: r.FlowDoc, Watch: r.Watch, LandQueue: r.LandQueue, Terminal: r.Terminal, Enrollment: r.Enrollment, WorkspaceRemote: r.WorkspaceRemote, WorkerFrames: r.WorkerFrames, Chats: r.Chats, ChatArchive: r.ChatArchive, Landing: r.Landing, Pushed: r.Pushed, Commands: r.Commands, Interrupted: r.Interrupted})
}

// UnmarshalJSON decodes a Reply MarshalJSON encoded.
func (r *Reply) UnmarshalJSON(b []byte) error {
	var j replyJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*r = Reply{Req: j.Req, ID: j.ID, Err: FromWire(j.Err), Notice: FromWire(j.Notice), Issue: j.Issue, Turns: j.Turns, Diff: j.Diff, Mockup: j.Mockup, JobLog: j.JobLog, Sweep: j.Sweep, Job: j.Job, Route: j.Route, Beliefs: j.Beliefs, Agent: j.Agent, Note: j.Note, Message: j.Message, Flow: j.Flow, Flows: j.Flows, FlowDoc: j.FlowDoc, Watch: j.Watch, LandQueue: j.LandQueue, Terminal: j.Terminal, Enrollment: j.Enrollment, WorkspaceRemote: j.WorkspaceRemote, WorkerFrames: j.WorkerFrames, Chats: j.Chats, ChatArchive: j.ChatArchive, Landing: j.Landing, Pushed: j.Pushed, Commands: j.Commands, Interrupted: j.Interrupted}
	return nil
}
