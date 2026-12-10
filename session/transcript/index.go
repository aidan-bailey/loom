package transcript

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/session/subagent"
)

// headBudget is the most List reads from the start of a conversation's file
// to find its first timestamp and its entrypoint. Tests shrink it.
var headBudget int64 = 1 << 20

// conversationID is the shape of a Claude session ID: a lowercase UUID.
var conversationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidConversationID reports whether id is a Claude session ID, a
// lowercase UUID, so that id+".jsonl" names a file directly in a project
// dir and nowhere else. Check one from a query with this before it joins a
// path.
func ValidConversationID(id string) bool {
	return conversationID.MatchString(id)
}

// Index is what a Claude project dir holds: every conversation's
// transcript and every subagent's, each list ordered by Started, then ID.
// Neither list is nil.
type Index struct {
	Conversations []ConversationFile
	Agents        []AgentFile
}

// ConversationFile is one conversation's transcript, <dir>/<ID>.jsonl.
type ConversationFile struct {
	ID string
	// Entrypoint is Claude's own value from the first record that carries
	// one ("cli" for an interactive session, "sdk-cli" for claude -p), ""
	// when none in the first headBudget bytes does.
	Entrypoint string
	// Current marks the conversation the caller named as its session's.
	Current bool
	// Started is the first timestamp in the first headBudget bytes, zero
	// when there is none; Updated is the file's mtime.
	Started time.Time
	Updated time.Time
	Bytes   int64
}

// AgentFile is one subagent's transcript, <dir>/<Conversation>/subagents/
// agent-<ID>.jsonl, described as the turns route describes it.
type AgentFile struct {
	AgentInfo
	Conversation string
	Bytes        int64
}

// List lists the transcripts in dir, a Claude project dir: each regular
// <id>.jsonl whose id is a conversation ID, and each regular
// agent-<id>.jsonl in its subagents folder. It reads only the head of each
// conversation and an agent's first line and sidecar, never a whole file.
// current marks the conversation of that ID. An unreadable dir is an error;
// a file or subagents folder that cannot be read is left out.
func List(dir, current string) (Index, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Index{}, fmt.Errorf("transcript: list %s: %w", dir, err)
	}
	idx := Index{Conversations: []ConversationFile{}, Agents: []AgentFile{}}
	for _, e := range entries {
		id, ok := conversationName(e)
		if !ok {
			continue
		}
		path := filepath.Join(dir, e.Name())
		c, ok := conversationFile(path, id)
		if !ok {
			continue
		}
		c.Current = id == current
		idx.Conversations = append(idx.Conversations, c)
		idx.Agents = append(idx.Agents, agentFiles(path, id)...)
	}
	sort.Slice(idx.Conversations, func(i, j int) bool {
		a, b := idx.Conversations[i], idx.Conversations[j]
		if !a.Started.Equal(b.Started) {
			return a.Started.Before(b.Started)
		}
		return a.ID < b.ID
	})
	sort.Slice(idx.Agents, func(i, j int) bool {
		a, b := idx.Agents[i], idx.Agents[j]
		if !a.Started.Equal(b.Started) {
			return a.Started.Before(b.Started)
		}
		return a.ID < b.ID
	})
	return idx, nil
}

// Paths lists the transcripts List indexes in dir, by the same names and
// without reading them: conversations are the paths of the regular
// <conversation id>.jsonl files, sorted, and agents maps each conversation's
// path to the paths of the regular agent-<agent id>.jsonl files in its
// subagents folder, sorted (a conversation with none has no entry). An
// unreadable dir is an error; an unreadable subagents folder lists none.
func Paths(dir string) (conversations []string, agents map[string][]string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("transcript: list %s: %w", dir, err)
	}
	conversations, agents = []string{}, map[string][]string{}
	for _, e := range entries {
		if _, ok := conversationName(e); !ok {
			continue
		}
		path := filepath.Join(dir, e.Name())
		conversations = append(conversations, path)
		sub := subagent.SubagentsDir(path)
		subEntries, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, se := range subEntries {
			if _, ok := agentName(se); ok {
				agents[path] = append(agents[path], filepath.Join(sub, se.Name()))
			}
		}
	}
	// os.ReadDir returns entries sorted by name already; sort anyway so the
	// contract doesn't rest on it.
	sort.Strings(conversations)
	for _, paths := range agents {
		sort.Strings(paths)
	}
	return conversations, agents, nil
}

// conversationName is the conversation ID e names, and whether e is a
// conversation's transcript: a regular <conversation id>.jsonl.
func conversationName(e os.DirEntry) (string, bool) {
	id, ok := strings.CutSuffix(e.Name(), ".jsonl")
	if !ok || !e.Type().IsRegular() || !ValidConversationID(id) {
		return "", false
	}
	return id, true
}

// agentName is the agent ID e names, and whether e is a subagent's
// transcript: a regular agent-<agent id>.jsonl.
func agentName(e os.DirEntry) (string, bool) {
	name := e.Name()
	if !e.Type().IsRegular() || !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".jsonl") {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl")
	if !subagent.ValidAgentID(id) {
		return "", false
	}
	return id, true
}

// conversationFile describes the conversation id whose transcript is at
// path, false when it cannot be opened.
func conversationFile(path, id string) (ConversationFile, bool) {
	f, size, err := openFile(path)
	if err != nil {
		return ConversationFile{}, false
	}
	defer f.Close()
	c := ConversationFile{ID: id, Bytes: size}
	if fi, err := f.Stat(); err == nil {
		c.Updated = fi.ModTime()
	}
	c.Started, c.Entrypoint = head(f, size)
	return c, true
}

// head is the first timestamp and the first entrypoint among the lines in
// the first headBudget bytes of r, each zero when none has one. A line
// longer than lineLimit, or one that is not JSON, is skipped.
func head(r io.ReaderAt, size int64) (time.Time, string) {
	br := bufio.NewReader(io.LimitReader(io.NewSectionReader(r, 0, size), headBudget))
	var started time.Time
	entrypoint := ""
	for started.IsZero() || entrypoint == "" {
		line, err := readLine(br)
		if line != nil {
			var rec struct {
				Timestamp  time.Time `json:"timestamp"`
				Entrypoint string    `json:"entrypoint"`
			}
			if json.Unmarshal(line, &rec) == nil {
				if started.IsZero() {
					started = rec.Timestamp
				}
				if entrypoint == "" {
					entrypoint = rec.Entrypoint
				}
			}
		}
		if err != nil {
			break
		}
	}
	return started, entrypoint
}

// readLine reads one whole line from br, without its newline: nil, with no
// error, for a line longer than lineLimit, which is read past; and nil with
// the error at the end of the input, an unfinished last line included.
func readLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, err := br.ReadSlice('\n')
		if !long {
			line = append(line, part...)
			if int64(len(line)) > lineLimit {
				long, line = true, nil
			}
		}
		switch {
		case err == bufio.ErrBufferFull:
			continue
		case err != nil:
			return nil, err
		case long:
			return nil, nil
		default:
			return line[:len(line)-1], nil
		}
	}
}

// agentFiles lists the subagent transcripts of the conversation whose
// transcript is at path; an unreadable subagents folder lists none.
func agentFiles(path, conversation string) []AgentFile {
	dir := subagent.SubagentsDir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []AgentFile
	for _, e := range entries {
		id, ok := agentName(e)
		if !ok {
			continue
		}
		f, size, err := openFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, AgentFile{AgentInfo: agentInfo(path, id, f, size), Conversation: conversation, Bytes: size})
		f.Close()
	}
	return out
}
