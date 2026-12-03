package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strconv"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/transcript"
)

// The chats routes let a caller copy a session's chats before the session
// goes (Weaver, before it kills a session it created): the index of every
// conversation and subagent transcript, which the turns route then pages
// through with ?of=, and the raw chat archive zip.

// chatsJSON is GET /api/v1/sessions/{id}/chats: every transcript of the
// session's Claude project dir, each list ordered by started, then id, and
// never null.
type chatsJSON struct {
	Conversations []chatConversationJSON `json:"conversations"`
	Agents        []chatAgentJSON        `json:"agents"`
}

// chatConversationJSON is one conversation: its id, which the turns route's
// of names; Claude's own entrypoint ("cli" interactive, "sdk-cli" claude -p,
// "" unknown); whether it is the one the session's launch named; its first
// timestamp ("" when it has none), its file's mtime and size.
type chatConversationJSON struct {
	ID         string `json:"id"`
	Entrypoint string `json:"entrypoint"`
	Current    bool   `json:"current"`
	Started    string `json:"started"`
	Updated    string `json:"updated"`
	Bytes      int64  `json:"bytes"`
}

// chatAgentJSON is one subagent's transcript, which the turns route reads
// with of set to its conversation and agent to its id, described as the
// turns route's agent page describes it.
type chatAgentJSON struct {
	ID           string         `json:"id"`
	Conversation string         `json:"conversation"`
	Type         string         `json:"type"`
	Description  string         `json:"description"`
	Teammate     bool           `json:"teammate"`
	State        agentPageState `json:"state"`
	Started      string         `json:"started"`
	Missing      bool           `json:"missing"`
	Bytes        int64          `json:"bytes"`
}

// chatsOf is the index's JSON.
func chatsOf(idx transcript.Index) chatsJSON {
	out := chatsJSON{
		Conversations: make([]chatConversationJSON, 0, len(idx.Conversations)),
		Agents:        make([]chatAgentJSON, 0, len(idx.Agents)),
	}
	for _, c := range idx.Conversations {
		out.Conversations = append(out.Conversations, chatConversationJSON{
			ID: c.ID, Entrypoint: c.Entrypoint, Current: c.Current,
			Started: stamp(c.Started), Updated: stamp(c.Updated), Bytes: c.Bytes,
		})
	}
	for _, a := range idx.Agents {
		out.Agents = append(out.Agents, chatAgentJSON{
			ID: a.ID, Conversation: a.Conversation, Type: a.Type, Description: a.Description,
			Teammate: a.Teammate, State: agentPageState(a.State), Started: stamp(a.Started),
			Missing: a.Missing, Bytes: a.Bytes,
		})
	}
	return out
}

// readChats answers GET /api/v1/sessions/{id}/chats.
func (l *Layer) readChats(c *call, _ struct{}) (chatsJSON, error) {
	id, err := c.readSession()
	if err != nil {
		return chatsJSON{}, err
	}
	reply, err := c.read(func(req core.ReqID) { l.client.ReadChats(id, req) })
	if err != nil {
		return chatsJSON{}, err
	}
	return chatsOf(reply.Chats), nil
}

// readChatsArchive answers GET /api/v1/sessions/{id}/chats/archive: the
// model refreshes the session's chat archive zip and names it, and the
// layer, which runs in the daemon beside it, streams the file it opened, so
// a later snapshot renaming a new zip into place does not disturb the
// download. Each request may snapshot a new zip, so the answer carries the
// opened zip's ETag (archiveETag): a resume that sends it as If-Range gets
// the rest of the same zip, or the whole new one once it was replaced, never
// the two spliced. While loom's archive dir can't be written, the zip is the
// fallback export, marked by a Loom-Chat-Archive: fallback header
// (chatArchiveHeader). Refusals are JSON. The zip's content is never logged.
func (l *Layer) readChatsArchive(w http.ResponseWriter, r *http.Request, device string) {
	a := actionLog{device: device, name: "chats_archive"}
	id, ok := l.readSession(w, r, &a)
	if !ok {
		return
	}
	reply, ok := l.readAnswering(w, r, a, func(req core.ReqID) { l.client.ExportChats(id, req) }, l.refuse)
	if !ok {
		return
	}
	f, err := os.Open(reply.ChatArchive.Path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.For("web").Error("web.chats_archive_failed", "session", id, "err", err)
		}
		l.refuse(w, a, http.StatusConflict, "the chat archive could not be read")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		log.For("web").Error("web.chats_archive_failed", "session", id, "err", err)
		l.refuse(w, a, http.StatusConflict, "the chat archive could not be read")
		return
	}
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(reply.ChatArchive.Name))
	w.Header().Set("ETag", archiveETag(fi))
	if reply.ChatArchive.ArchiveErr != "" {
		// loom's archive dir was unavailable: this is the fallback export,
		// beside the workspace, not the archive itself.
		w.Header().Set(chatArchiveHeader, "fallback")
	}
	l.serveFile(w, r, a, reply.ChatArchive.Name, "application/zip", f)
}

// chatArchiveHeader marks a chat archive download that is the fallback
// export (session.ChatArchive.ArchiveErr), written beside the workspace
// because loom's archive dir could not be written.
const chatArchiveHeader = "Loom-Chat-Archive"

// archiveETag is a strong validator for the zip fi describes: its size and
// its mtime, which claudetmp.Snapshot stamps from the start of each walk,
// so two snapshots that differ never share one.
func archiveETag(fi os.FileInfo) string {
	return fmt.Sprintf(`"%x-%x"`, fi.Size(), fi.ModTime().UnixNano())
}
