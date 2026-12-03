// Package flowcore is the half of flow's two engines that they share: the
// state both save (Common), the question kinds and their answers, the agent
// run records, the report-line parsers and the replaying engine (Engine and
// Track), which a host plugs its own parts into through Hooks. The run
// engine (internal/flowrun) and the draft engine (internal/flowdraft) are
// its hosts, and each reaches the daemon only through its own Effects.
package flowcore

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A run's statuses.
const (
	Running   = "running" // an engine works on it, or is to
	Parked    = "parked"  // an open question waits for the manager
	Done      = "done"
	Stopped   = "stopped"   // the manager answered stop
	Cancelled = "cancelled" // loom flow run cancel
)

// Ended reports whether status is a run's end.
func Ended(status string) bool { return status == Done || status == Stopped || status == Cancelled }

// Common is the state both engines save: what identifies a run or a draft,
// its memo, its open question and its answers. flowrun.State and
// flowdraft.State embed it first, so their JSON documents hold its keys.
type Common struct {
	Schema      int                        `json:"schema"`
	ID          string                     `json:"id"`
	Status      string                     `json:"status"`
	Plan        string                     `json:"plan"`
	Spec        string                     `json:"spec"`
	Base        string                     `json:"base"`
	Start       string                     `json:"start"` // UTC, RFC 3339
	End         string                     `json:"end,omitempty"`
	Roster      string                     `json:"roster"`
	Profile     string                     `json:"profile"`
	Managers    []string                   `json:"managers"`
	Engine      int64                      `json:"engine,omitempty"` // the latest engine job
	Agents      []string                   `json:"agents"`           // every agent run, in dispatch order
	Memo        map[string]json.RawMessage `json:"memo"`
	Question    *Question                  `json:"question,omitempty"`
	Answers     []Answer                   `json:"answers,omitempty"`
	Threads     map[string][]Turn          `json:"threads,omitempty"` // each parked question's discussion, by key (Turn)
	Why         string                     `json:"why,omitempty"`
	AutoResumed bool                       `json:"auto_resumed,omitempty"`
	// Pipeline is the id of the pipeline record that started this engine, ""
	// for an engine started by hand; set once by start --pipeline, never changed.
	Pipeline string `json:"pipeline,omitempty"`
	// Rebuilt on every pass (planning amendment 2).
	Phase string   `json:"phase,omitempty"`
	Notes []string `json:"notes,omitempty"`
}

// Question is a parked run's open question (spec §5.4).
type Question struct {
	Key   string   `json:"key"`
	Kind  string   `json:"kind"`
	Story string   `json:"story,omitempty"`
	Text  string   `json:"text"`
	Paths []string `json:"paths,omitempty"`
	// At is the head the engine last recorded when it parked on the
	// question, which loom flow run answer compares HEAD with.
	At string `json:"at,omitempty"`

	// Ask, Reading and Recommend are what the manager made of the question
	// when it handed it to the owner (spec §4): the question as the owner
	// should read it, what the spec says on it, and the answer it would give.
	// Empty when the manager was not asked, or said nothing.
	Ask       string `json:"ask,omitempty"`
	Reading   string `json:"reading,omitempty"`
	Recommend string `json:"recommend,omitempty"`
	// Context and Options are the manager's CONTEXT: and OPTION: lines when
	// it handed the question over, the options its question refuses
	// dropped, and a ready redo first when the judge gave up on form
	// (Judge.Redo). Manager is the name of the last manager step that
	// handled the question, whose Claude session a discussion continues.
	Context string   `json:"context,omitempty"`
	Options []Option `json:"options,omitempty"`
	Manager string   `json:"manager,omitempty"`

	// Last marks the last round of a draft question (the fifth), which takes
	// only stop or continue whatever its kind. It is set by the engine that
	// asks the question, never read from the key.
	Last bool `json:"last,omitempty"`
}

// Where an answer came from (loom flow run answer --from): FromSpec when
// the manager settled it without the owner (from the spec, the plan or the
// code), FromOwner when it asked the owner. The record counts them, so a
// run says how many questions a judge could have answered (part 3c's
// evidence).
const (
	FromSpec  = "spec"
	FromOwner = "owner"
	// FromManager is an answer the engine's judge took from flow:manager's
	// ANSWER: line, or from a policy (usage-limit's wait): no session
	// answered it. The record counts answers by source (spec §8).
	FromManager = "manager"
)

// Answer is an answered question, with the session that answered it and
// where the answer came from.
type Answer struct {
	Question
	Answer  string `json:"answer"`
	Session string `json:"session,omitempty"`
	From    string `json:"from,omitempty"`
	// Head is the HEAD the run took with the answer: the manager's own
	// commits to the run's spec and plan since At, or "".
	Head string `json:"head,omitempty"`
	// Thread is the question's discussion with the manager, if any.
	Thread []Turn `json:"thread,omitempty"`
}

// Committed is a commit the engine asked for: its head, or, when a hook
// refused it, the tail of the hook's output (capped by the effect; never
// assume it is the whole output) and no head.
type Committed struct {
	Head    string
	Refused string
}

// Answer records text as the answer to st's open question, from session,
// with where it came from (FromSpec, FromOwner or FromManager) and the HEAD the run
// takes with it (Answer.Head, or ""), and sets st running; CheckAnswer has
// passed it.
func (st *Common) Answer(text, session, from, head string) error {
	if st.Status != Parked || st.Question == nil {
		return errors.New("the run has no open question")
	}
	if from != FromSpec && from != FromOwner && from != FromManager {
		return fmt.Errorf("an answer comes from %q, %q or %q, not %q", FromSpec, FromOwner, FromManager, from)
	}
	text = strings.TrimSpace(text)
	raw, err := json.Marshal(text)
	if err != nil {
		return err
	}
	if st.Memo == nil {
		st.Memo = map[string]json.RawMessage{}
	}
	st.Memo["q:"+st.Question.Key] = raw
	if head != "" {
		took, err := json.Marshal(head)
		if err != nil {
			return err
		}
		st.Memo["took:"+st.Question.Key] = took
	}
	st.Answers = append(st.Answers, Answer{Question: *st.Question, Answer: text, Session: session, From: from, Head: head, Thread: st.Threads[st.Question.Key]})
	delete(st.Threads, st.Question.Key)
	if session != "" && !slices.Contains(st.Managers, session) {
		st.Managers = append(st.Managers, session)
	}
	st.Question, st.Status = nil, Running
	return nil
}
