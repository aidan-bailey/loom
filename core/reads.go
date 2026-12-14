package core

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/transcript"
)

// turnsResult is ReadTurns' job result, chatsResult ReadChats',
// chatArchiveResult ExportChats' and diffResult ReadDiff's.
type turnsResult struct {
	page transcript.Page
	err  error
}

type chatsResult struct {
	index transcript.Index
	err   error
}

type chatArchiveResult struct {
	archive session.ChatArchive
	err     error
}

type diffResult struct {
	patch git.Patch
	err   error
}

// ReadTurns reads a page of session id's conversation from Claude's
// transcript (transcript.Read) in a job, and answers with the Reply's
// Turns. The transcript is the one the session's launch named
// (Instance.ClaudeSession, read here on the loop). A conversation that has
// not begun is an empty page, not a refusal: loom learns the transcript
// only from Claude's SessionStart, and Claude writes it only at its first
// record, so a chat opened as the session starts would otherwise show an
// error until it is read again (readTurnsJob). With query.Of set it reads that
// conversation of the session's Claude project dir instead
// (Instance.ChatDir, found in the job), which needs no transcript named; an
// Of that is no conversation ID is refused here, before any file is read.
func (m *Model) ReadTurns(id InstanceID, query transcript.Query, req ReqID) {
	inst, _, ok := m.admit(opReadTurns, id, req)
	if !ok {
		return
	}
	if query.Of != "" {
		if !transcript.ValidConversationID(query.Of) {
			m.refuse(req, id, fmt.Errorf("%s %s: of %q: not a conversation id", opReadTurns, inst.Title, query.Of))
			return
		}
		m.spawn(m.track(req, id, readTurnsOfJob(inst, query)))
		return
	}
	conversation, path := inst.ClaudeSession()
	m.spawn(m.track(req, id, readTurnsJob(path, conversation, query)))
}

// readTurnsJob is ReadTurns' job: it reads only the file. With no
// transcript named yet the page is empty, and with one Claude has not
// written yet (or has since lost) it is an empty page of that
// conversation; any other failure to read it is the Reply's error.
func readTurnsJob(path, conversation string, query transcript.Query) Job {
	return func() any {
		if conversation == "" || path == "" {
			return turnsResult{}
		}
		page, err := transcript.Read(path, conversation, query)
		if errors.Is(err, fs.ErrNotExist) {
			return turnsResult{page: transcript.Page{Conversation: conversation}}
		}
		return turnsResult{page: page, err: err}
	}
}

// readTurnsOfJob is ReadTurns' job for query.Of: it finds the session's
// project dir through the instance's own locks, as readDiffJob reads the
// patch, and reads that conversation's file there.
func readTurnsOfJob(inst *session.Instance, query transcript.Query) Job {
	return func() any {
		dir, err := inst.ChatDir()
		if err != nil {
			return turnsResult{err: err}
		}
		if dir == "" {
			return turnsResult{err: fmt.Errorf("%s %s: it has no chats", opReadTurns, inst.Title)}
		}
		page, err := transcript.Read(filepath.Join(dir, query.Of+".jsonl"), query.Of, query)
		return turnsResult{page: page, err: err}
	}
}

// ReadChats lists session id's chats (transcript.List of Instance.ChatDir)
// in a job, and answers with the Reply's Chats; the conversation the
// session's launch named, read here on the loop, is marked Current. A
// session with no project dir answers an empty index, and one whose dir
// cannot be told (several match, or projects/ is unreadable) is refused
// with ChatDir's words.
func (m *Model) ReadChats(id InstanceID, req ReqID) {
	inst, _, ok := m.admit(opReadChats, id, req)
	if !ok {
		return
	}
	current, _ := inst.ClaudeSession()
	m.spawn(m.track(req, id, readChatsJob(inst, current)))
}

// readChatsJob is ReadChats' job.
func readChatsJob(inst *session.Instance, current string) Job {
	return func() any {
		dir, err := inst.ChatDir()
		if err != nil {
			return chatsResult{err: err}
		}
		if dir == "" {
			return chatsResult{index: transcript.Index{Conversations: []transcript.ConversationFile{}, Agents: []transcript.AgentFile{}}}
		}
		index, err := transcript.List(dir, current)
		return chatsResult{index: index, err: err}
	}
}

// ExportChats refreshes session id's chat archive (Instance.ExportChat) in a
// job, and answers with the Reply's ChatArchive: where the zip is on the
// daemon's host. A session with no chats is refused.
func (m *Model) ExportChats(id InstanceID, req ReqID) {
	inst, _, ok := m.admit(opExportChats, id, req)
	if !ok {
		return
	}
	m.spawn(m.track(req, id, func() any {
		archive, err := inst.ExportChat()
		return chatArchiveResult{archive: archive, err: err}
	}))
}

// ReadDiff reads session id's worktree diff against its base commit or,
// with git.AgainstHead, its branch's head (Instance.ReadPatch) in a job, and
// answers with the Reply's Diff. Nothing is cached: the patch is the
// requester's alone.
func (m *Model) ReadDiff(id InstanceID, against git.DiffAgainst, req ReqID) {
	inst, _, ok := m.admit(opReadDiff, id, req)
	if !ok {
		return
	}
	m.spawn(m.track(req, id, readDiffJob(inst, against)))
}

// readDiffJob is ReadDiff's job. It runs git off the loop through the
// instance's own locks, as the tick's probe does.
func readDiffJob(inst *session.Instance, against git.DiffAgainst) Job {
	return func() any {
		patch, err := inst.ReadPatch(against)
		return diffResult{patch: patch, err: err}
	}
}
