package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/subagent"
	"github.com/aidan-bailey/loom/session/transcript"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const webConv = "0c6f9a52-3b1d-4e7a-9f20-6d1b8e4c2a11"

// apiWithTranscript is a fixture Claude session whose launch named a
// transcript of lines, as a restored record carries it.
func apiWithTranscript(t *testing.T, title string, lines ...string) *session.Instance {
	t.Helper()
	path := filepath.Join(t.TempDir(), webConv+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Status: session.Paused, Program: "claude",
		ClaudeSessionID: webConv, ClaudeTranscriptPath: path,
	}, t.TempDir())
	require.NoError(t, err)
	return inst
}

// apiWithWorktree is a fixture Running session on a new repository whose
// file gained a line since the base commit; it returns the base's SHA.
func apiWithWorktree(t *testing.T, title string) (*session.Instance, string) {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("one\n"), 0o644))
	git("add", ".")
	git("commit", "-qm", "init")
	base := git("rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "notes.md"), []byte("one\ntwo\n"), 0o644))
	inst, err := session.FromInstanceData(session.InstanceData{
		Title: title, Path: repo, Status: session.Paused, Program: "claude",
		Worktree: session.GitWorktreeData{RepoPath: repo, WorktreePath: repo, SessionName: title, BranchName: "main", BaseCommitSHA: base},
	}, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, inst.TransitionTo(session.Running))
	return inst, base
}

// readAnswer makes a read whose job the loop holds, runs the job as the
// loop would, and returns the handler's answer.
func (e *apiEnv) readAnswer(path string) apiAnswer {
	e.t.Helper()
	ch := e.async(http.MethodGet, path, nil)
	job := e.heldJob()
	e.finish(job())
	return e.answer(ch)
}

// tracked reports whether the layer still tracks request req.
func (e *apiEnv) tracked(req core.ReqID) bool {
	e.layer.reqs.mu.Lock()
	defer e.layer.reqs.mu.Unlock()
	_, ok := e.layer.reqs.entries[req]
	return ok
}

var talkLines = []string{
	`{"type":"user","timestamp":"2026-10-23T12:20:00.000Z","promptSource":"typed","message":{"role":"user","content":"open the PR"}}`,
	`{"type":"assistant","timestamp":"2026-10-23T12:20:05.000Z","cwd":"/w","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"gh pr create"}}]}}`,
	`{"type":"assistant","timestamp":"2026-10-23T12:20:09.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Opened **#318**."}]}}`,
}

func TestAPI_TurnsIsAPageOfTheConversation(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiWithTranscript(t, "talk", talkLines...)}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.JSONEq(t, `{
		"conversation": "`+webConv+`",
		"turns": [{
			"id": 0, "at": "2026-10-23T12:20:00Z", "from": "you", "name": "", "text": "open the PR",
			"cut": false, "command": false, "partial": false,
			"items": [
				{"kind": "steps", "at": "2026-10-23T12:20:05Z", "total": 1,
				 "steps": [{"tool": "Bash", "summary": "gh pr create", "at": "2026-10-23T12:20:05Z", "state": "pending", "finished": false}]},
				{"kind": "text", "at": "2026-10-23T12:20:09Z",
				 "blocks": [{"t": "p", "c": [{"t": "text", "v": "Opened "}, {"t": "strong", "c": [{"t": "text", "v": "#318"}]}, {"t": "text", "v": "."}]}],
				 "text": "Opened **#318**."}
			]
		}],
		"earlier": null, "reset": false, "skipped": 0
	}`, string(got.body), "a text item crosses as its tree, with its Markdown beside it")
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "turns", session: env.ids["talk"], result: "200 ok"},
		"logged without its content")
	assert.False(t, env.tracked(env.lastReq()), "an answered read holds no Reply")
}

func TestAPI_TurnsSendATextItemsMarkdownAsWritten(t *testing.T) {
	// An image, a relative link and raw HTML: what the tree loses.
	const said = "See ![the graph](docs/graph.png) and [the spec](docs/spec.md).\n\n<details>open</details>\n"
	inst := apiWithTranscript(t, "talk",
		`{"type":"user","timestamp":"2026-12-06T09:00:00.000Z","promptSource":"typed","message":{"role":"user","content":"report"}}`,
		`{"type":"assistant","timestamp":"2026-12-06T09:00:05.000Z","message":{"role":"assistant","content":[{"type":"text","text":"See ![the graph](docs/graph.png) and [the spec](docs/spec.md).\n\n<details>open</details>\n"}]}}`,
	)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var page turnsJSON
	require.NoError(t, json.Unmarshal(got.body, &page))
	require.Len(t, page.Turns, 1)
	require.Len(t, page.Turns[0].Items, 1)
	item := page.Turns[0].Items[0]
	assert.Equal(t, itemKind(transcript.KindText), item.Kind)
	assert.Equal(t, said, item.Text, "the Markdown exactly as Claude wrote it")
	assert.NotEmpty(t, item.Blocks, "the tree still crosses beside it")
	assert.False(t, item.Truncated)
}

func TestTurnsOf_ACutTextItemSendsItsKeptTextAndSaysItIsTruncated(t *testing.T) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	out := turnsOf(transcript.Page{Turns: []transcript.Turn{{
		At: at, From: transcript.FromYou, Text: "report",
		Items: []transcript.Item{{Kind: transcript.KindText, At: at, Text: "The first 64 KiB", Cut: true}},
	}}})

	require.Len(t, out.Turns, 1)
	require.Len(t, out.Turns[0].Items, 1)
	item := out.Turns[0].Items[0]
	assert.Equal(t, "The first 64 KiB", item.Text)
	assert.True(t, item.Truncated, "a cut text says so, so a client never takes it for the whole reply")
}

func TestAPI_TurnsTakesItsCursorsAndRefusesBadOnes(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiWithTranscript(t, "talk", talkLines...)}})
	base := fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"])

	for _, q := range []string{"?before=-1", "?before=x", "?after=1.5", "?before=10&after=20"} {
		status, out := env.do(http.MethodGet, base+q, nil)
		assert.Equal(t, http.StatusBadRequest, status, q)
		assert.NotEmpty(t, apiErrorOf(t, out), q)
	}
	assert.Empty(t, env.loop.JobsForTest(), "a refused query reaches no model")

	got := env.readAnswer(base + "?conversation=an-earlier-one")
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var page turnsJSON
	require.NoError(t, json.Unmarshal(got.body, &page))
	assert.True(t, page.Reset, "another conversation's turns are replaced")
	assert.Len(t, page.Turns, 1)
}

func TestTurnsOf_MapsThinkingStepsAndTheAgentPage(t *testing.T) {
	at := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	page := transcript.Page{
		Conversation: webConv,
		Turns: []transcript.Turn{{
			At: at, From: transcript.FromBrief, Text: "Map the tree.",
			Items: []transcript.Item{
				{Kind: transcript.KindThinking, At: at, Text: "Still in design.", Cut: true},
				{Kind: transcript.KindThinking, At: at, Text: "Next."},
				{Kind: transcript.KindSteps, At: at, Total: 2, Steps: []transcript.Step{
					{ID: "t1", Tool: "Agent", Summary: "map", At: at, State: transcript.StateDone, Agent: "a1f00dcafe0001", Finished: true},
					{ID: "t2", Tool: "Bash", At: at, State: transcript.StatePending},
				}},
			},
		}},
		Agent: &transcript.AgentInfo{
			ID: "a1f00dcafe0001", Type: "Explore", Description: "map", Teammate: true,
			State: transcript.AgentRunning, Started: at, Missing: true,
		},
	}

	got, err := json.Marshal(turnsOf(page))
	require.NoError(t, err)

	assert.JSONEq(t, `{
		"conversation": "`+webConv+`",
		"turns": [{
			"id": 0, "at": "2026-11-06T09:00:00Z", "from": "brief", "name": "", "text": "Map the tree.",
			"cut": false, "command": false, "partial": false,
			"items": [
				{"kind": "thinking", "at": "2026-11-06T09:00:00Z", "text": "Still in design.", "truncated": true},
				{"kind": "thinking", "at": "2026-11-06T09:00:00Z", "text": "Next."},
				{"kind": "steps", "at": "2026-11-06T09:00:00Z", "total": 2, "steps": [
					{"tool": "Agent", "summary": "map", "at": "2026-11-06T09:00:00Z", "state": "done", "agent": "a1f00dcafe0001", "finished": true},
					{"tool": "Bash", "summary": "", "at": "2026-11-06T09:00:00Z", "state": "pending", "finished": false}
				]}
			]
		}],
		"earlier": null, "reset": false, "skipped": 0,
		"agent": {"id": "a1f00dcafe0001", "type": "Explore", "description": "map", "teammate": true,
			"state": "running", "started": "2026-11-06T09:00:00Z", "missing": true}
	}`, string(got), "a thinking item is text and truncated; a step names its agent only when it has one")

	page.Agent = nil
	got, err = json.Marshal(turnsOf(page))
	require.NoError(t, err)
	assert.NotContains(t, string(got), `"agent":{`, "a conversation page has no agent object")
}

// agentFixture writes a subagent's own transcript and meta file beside the
// session's transcript, as Claude lays them out.
func agentFixture(t *testing.T, inst *session.Instance, agentID, meta string, lines ...string) {
	t.Helper()
	_, path := inst.ClaudeSession()
	dir := subagent.SubagentsDir(path)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	if meta != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "agent-"+agentID+".meta.json"), []byte(meta), 0o600))
	}
	if len(lines) > 0 {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "agent-"+agentID+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	}
}

func TestAPI_TurnsLinkAnAgentStepToItsSubagentAndKeepThinkingText(t *testing.T) {
	inst := apiWithTranscript(t, "talk",
		`{"type":"user","timestamp":"2026-11-06T09:00:00.000Z","promptSource":"typed","message":{"role":"user","content":"survey the tree"}}`,
		`{"type":"assistant","timestamp":"2026-11-06T09:00:02.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sig"},{"type":"thinking","thinking":"Still in design: items 1 and 2 are worked out.","signature":"sig"},{"type":"redacted_thinking","data":"x"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-06T09:00:05.000Z","cwd":"/w","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_agent1","name":"Agent","input":{"description":"map the tree","subagent_type":"Explore","prompt":"Map the tree."}}]}}`,
		`{"type":"assistant","timestamp":"2026-11-06T09:00:06.000Z","cwd":"/w","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_agent2","name":"Task","input":{"description":"later survey","prompt":"Survey."}}]}}`,
		`{"type":"user","timestamp":"2026-11-06T09:00:40.000Z","toolUseResult":{"agentId":"a1f00dcafe0001","status":"completed"},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_agent1","content":"done"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-06T09:00:45.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Mapped."}]}}`,
	)
	agentFixture(t, inst, "a1f00dcafe0001",
		`{"agentType":"Explore","description":"map the tree","toolUseId":"toolu_agent1","finished":true}`)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)

	var page turnsJSON
	require.NoError(t, json.Unmarshal(got.body, &page))
	require.Len(t, page.Turns, 1)
	assert.Nil(t, page.Agent, "a conversation page has no agent object")
	var thinking []itemJSON
	steps := map[string]stepJSON{}
	for _, it := range page.Turns[0].Items {
		switch it.Kind {
		case transcript.KindThinking:
			thinking = append(thinking, it)
		case transcript.KindSteps:
			for _, s := range it.Steps {
				steps[s.Summary] = s
			}
		}
	}
	require.Len(t, thinking, 1, "a blank and a redacted thinking block add nothing")
	assert.Equal(t, "Still in design: items 1 and 2 are worked out.", thinking[0].Text)
	assert.False(t, thinking[0].Truncated)
	assert.Empty(t, thinking[0].Blocks, "thinking crosses as text, not as a tree")

	linked := steps["map the tree"]
	assert.Equal(t, "Agent", linked.Tool)
	assert.Equal(t, "a1f00dcafe0001", linked.Agent)
	assert.True(t, linked.Finished, "meta says finished")
	unlinked := steps["later survey"]
	assert.Equal(t, "Task", unlinked.Tool)
	assert.Empty(t, unlinked.Agent, "no meta and no result: no link is guessed")
	assert.False(t, unlinked.Finished)

	assert.Contains(t, string(got.body), `"agent":"a1f00dcafe0001"`)
	assert.Contains(t, string(got.body), `"finished":true`)
	assert.NotContains(t, string(got.body), `"agent":""`, "an unlinked step leaves the key out")
}

func TestAPI_TurnsOfASubagentAreItsOwnWithItsAgentPage(t *testing.T) {
	inst := apiWithTranscript(t, "talk", talkLines...)
	agentFixture(t, inst, "a1f00dcafe0001",
		`{"agentType":"Explore","description":"map the tree","toolUseId":"toolu_agent1","finished":true}`,
		`{"type":"user","isSidechain":true,"agentId":"a1f00dcafe0001","timestamp":"2026-11-06T09:00:01.000Z","message":{"role":"user","content":"Map the tree and report."}}`,
		`{"type":"assistant","isSidechain":true,"agentId":"a1f00dcafe0001","timestamp":"2026-11-06T09:00:04.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Mapped."}]}}`,
	)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	base := fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"])

	got := env.readAnswer(base + "?agent=a1f00dcafe0001")
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var page turnsJSON
	require.NoError(t, json.Unmarshal(got.body, &page))
	require.NotNil(t, page.Agent)
	assert.Equal(t, agentPageJSON{
		ID: "a1f00dcafe0001", Type: "Explore", Description: "map the tree",
		State: transcript.AgentFinished, Started: "2026-11-06T09:00:01Z",
	}, *page.Agent)
	require.Len(t, page.Turns, 1)
	assert.Equal(t, turnFrom(transcript.FromBrief), page.Turns[0].From)
	assert.Equal(t, "Map the tree and report.", page.Turns[0].Text)
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "turns", session: env.ids["talk"], result: "200 ok"})

	gone := env.readAnswer(base + "?agent=a2e2e2e2e2e2")
	require.Equal(t, http.StatusOK, gone.status, "an agent with no file is a page, not an error; body: %s", gone.body)
	var empty turnsJSON
	require.NoError(t, json.Unmarshal(gone.body, &empty))
	require.NotNil(t, empty.Agent)
	assert.True(t, empty.Agent.Missing)
	assert.Equal(t, "a2e2e2e2e2e2", empty.Agent.ID)
	assert.Equal(t, agentPageState(transcript.AgentUnknown), empty.Agent.State, "no meta file, no state")
	assert.Empty(t, empty.Agent.Started)
	assert.Empty(t, empty.Turns)

	main := env.readAnswer(base + "?agent=")
	require.Equal(t, http.StatusOK, main.status, "body: %s", main.body)
	var conv turnsJSON
	require.NoError(t, json.Unmarshal(main.body, &conv))
	assert.Nil(t, conv.Agent, "an empty agent reads the conversation")
	require.Len(t, conv.Turns, 1)
	assert.Equal(t, "open the PR", conv.Turns[0].Text)
}

func TestAPI_TurnsRefusesABadAgentID(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiWithTranscript(t, "talk", talkLines...)}})
	base := fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"])

	for _, c := range []struct{ query, id string }{
		{"?agent=..", ".."},
		{"?agent=.", "."},
		{"?agent=a%2Fb", "a/b"},
		{"?agent=a%5Cb", `a\b`},
		{"?agent=..%2F..%2Fx", "../../x"},
	} {
		status, out := env.do(http.MethodGet, base+c.query, nil)
		assert.Equal(t, http.StatusBadRequest, status, c.query)
		assert.Equal(t, fmt.Sprintf("agent %q: not an agent id", c.id), apiErrorOf(t, out), c.query)
	}
	assert.Empty(t, env.loop.JobsForTest(), "a refused query reaches no model")
}

func TestAPI_DiffIsTheWorktreesPatch(t *testing.T) {
	inst, base := apiWithWorktree(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/diff", env.ids["live"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.JSONEq(t, `{"base": "`+base+`", "head": "`+base+`", "against": "base", "files": [{
		"path": "notes.md", "old_path": "", "status": "M", "binary": false, "added": 1, "removed": 0, "omitted": "",
		"hunks": [{"header": "@@ -1 +1,2 @@", "lines": [" one", "+two"], "cut": []}]
	}]}`, string(got.body))
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "diff", session: env.ids["live"], result: "200 ok"})
}

// TestAPI_DiffAnswersTheBranchsTipAsItsHead: the head Weaver sends back on a
// land is the session branch's tip, not the base the diff is against.
func TestAPI_DiffAnswersTheBranchsTipAsItsHead(t *testing.T) {
	inst, _, tip := apiOnBranch(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/diff", env.ids["live"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var p patchJSON
	require.NoError(t, json.Unmarshal(got.body, &p))
	assert.Equal(t, tip, p.Head)
	assert.NotEqual(t, p.Base, p.Head)
	require.Len(t, p.Files, 1)
	assert.Equal(t, "landed.txt", p.Files[0].Path)
}

// TestAPI_DiffAgainstHeadIsWhatIsNotCommitted: against the head, the diff
// holds only what the agent has not committed, untracked files included, on
// the head it names; against the base, the committed work too. A clean tree
// answers an empty list, never null.
func TestAPI_DiffAgainstHeadIsWhatIsNotCommitted(t *testing.T) {
	inst, repo, tip := apiOnBranch(t, "live")
	clean, _, cleanTip := apiOnBranch(t, "clean")
	require.NoError(t, os.WriteFile(filepath.Join(inst.GetWorktreePath(), "wip.txt"), []byte("wip\n"), 0o644))
	out, err := exec.Command("git", "-C", repo, "rev-parse", "main").Output()
	require.NoError(t, err)
	base := strings.TrimSpace(string(out))
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst, clean}})
	read := func(title, query string) (patchJSON, []byte) {
		t.Helper()
		got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/diff%s", env.ids[title], query))
		require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
		var p patchJSON
		require.NoError(t, json.Unmarshal(got.body, &p))
		return p, got.body
	}
	paths := func(p patchJSON) map[string]fileStatus {
		out := map[string]fileStatus{}
		for _, f := range p.Files {
			out[f.Path] = f.Status
		}
		return out
	}

	p, _ := read("live", "?against=head")
	assert.Equal(t, diffAgainst("head"), p.Against)
	assert.Equal(t, tip, p.Head)
	assert.Equal(t, base, p.Base, "base is the session's base commit in both modes")
	assert.Equal(t, map[string]fileStatus{"wip.txt": "A"}, paths(p))

	p, _ = read("live", "?against=base")
	assert.Equal(t, diffAgainst("base"), p.Against)
	assert.Equal(t, map[string]fileStatus{"landed.txt": "A", "wip.txt": "A"}, paths(p))

	p, body := read("clean", "?against=head")
	assert.Equal(t, cleanTip, p.Head)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &raw))
	assert.JSONEq(t, `[]`, string(raw["files"]), "nothing uncommitted is an empty list")
}

func TestAPI_DiffAgainstAnythingElseIs400(t *testing.T) {
	inst, _ := apiWithWorktree(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	for _, v := range []string{"HEAD", "tip", "Base"} {
		status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/diff?against=%s", env.ids["live"], v), nil)
		assert.Equal(t, http.StatusBadRequest, status, v)
		assert.Equal(t, fmt.Sprintf("against %q: want base or head", v), apiErrorOf(t, out), v)
	}
	assert.Empty(t, env.loop.JobsForTest(), "a refused query reaches no model")
}

// TestAPI_DiffOfAnUnknownSessionIs404BeforeABadAgainstIs400: the route
// resolves {id} before it decodes the query, as the turns route does, so a
// caller naming no session of its own learns nothing of the query's rules.
func TestAPI_DiffOfAnUnknownSessionIs404BeforeABadAgainstIs400(t *testing.T) {
	inst, _ := apiWithWorktree(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	status, out := env.do(http.MethodGet, "/api/v1/sessions/999999/diff?against=tip", nil)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, "no such session", apiErrorOf(t, out))
	assert.Empty(t, env.loop.JobsForTest(), "a refused query reaches no model")
}

func TestAPI_CommandsListsTheSessionsCommands(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "live", session.Running)}})
	env.rb.commands = &core.CommandsView{
		At: time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC),
		Entries: []core.CommandEntry{
			{Name: "compact", Description: "Clear history but keep a summary", Source: "builtin", Args: "optional", Runnable: true},
			{Name: "config", Description: "Open config panel", Source: "builtin", Args: "none", Refusal: "/config opens a dialog a chat cannot answer"},
			{Name: "flow:retro", Description: "Run a retro", Source: "plugin", Plugin: "flow", Args: "none", Runnable: true},
			{Name: "release", Description: "Cut a release", Source: "project", Args: "required", Runnable: true},
		},
	}

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/commands", env.ids["live"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.JSONEq(t, `{"at": "2026-12-11T09:30:00Z", "commands": [
		{"name": "compact", "description": "Clear history but keep a summary", "source": "builtin", "plugin": "", "args": "optional", "runnable": true, "refusal": ""},
		{"name": "config", "description": "Open config panel", "source": "builtin", "plugin": "", "args": "none", "runnable": false, "refusal": "/config opens a dialog a chat cannot answer"},
		{"name": "flow:retro", "description": "Run a retro", "source": "plugin", "plugin": "flow", "args": "none", "runnable": true, "refusal": ""},
		{"name": "release", "description": "Cut a release", "source": "project", "plugin": "", "args": "required", "runnable": true, "refusal": ""}
	]}`, string(got.body))
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "commands", session: env.ids["live"], result: "200 ok"})
}

func TestAPI_CommandsOfAPausedSessionIs409(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "resting", session.Paused)}})

	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/commands", env.ids["resting"]), nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "list the commands of resting: the session is not running (Paused)", apiErrorOf(t, out))
}

func TestAPI_TurnsOfASessionClaudeHasNotStartedInIsAnEmptyPage(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "fresh", session.Ready)}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["fresh"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.JSONEq(t, `{"conversation": "", "turns": [], "earlier": null, "reset": false, "skipped": 0}`, string(got.body))
}

func TestAPI_AReadTheModelRefusesIs409WithItsText(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "resting", session.Paused)}})

	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d/diff", env.ids["resting"]), nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, "read the diff of resting: the session is not running (Paused)", apiErrorOf(t, out))
}

func TestAPI_ReadsOfAWorkspaceTerminalOrAnUnknownSessionAre404(t *testing.T) {
	term, err := session.NewInstance(session.InstanceOptions{Title: "term", Path: t.TempDir(), Program: "claude", IsWorkspaceTerminal: true})
	require.NoError(t, err)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{term}})
	for _, path := range []string{
		fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["term"]),
		fmt.Sprintf("/api/v1/sessions/%d/diff", env.ids["term"]),
		fmt.Sprintf("/api/v1/sessions/%d/mockup", env.ids["term"]),
		"/api/v1/sessions/999999/turns",
		"/api/v1/sessions/999999/diff",
		"/api/v1/sessions/999999/mockup",
	} {
		status, out := env.do(http.MethodGet, path, nil)
		assert.Equal(t, http.StatusNotFound, status, path)
		assert.Equal(t, "no such session", apiErrorOf(t, out), path)
	}
}

func TestAPI_AReadIsNotTrackedOnceAnsweredAndATimedOutOneIs504(t *testing.T) {
	inst, _ := apiWithWorktree(t, "live")
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	path := fmt.Sprintf("/api/v1/sessions/%d/diff", env.ids["live"])

	got := env.readAnswer(path)
	require.Equal(t, http.StatusOK, got.status)
	assert.False(t, env.tracked(env.lastReq()), "an answered read holds no Reply")

	late := env.lateRecorder()
	env.layer.reqs.timeout = 100 * time.Millisecond
	ch := env.async(http.MethodGet, path, nil)
	job := env.heldJob()
	slow := env.answer(ch)
	assert.Equal(t, http.StatusGatewayTimeout, slow.status)
	assert.Equal(t, "loom did not answer in time", apiErrorOf(t, slow.body))
	assert.False(t, env.tracked(env.lastReq()))

	env.finish(job())
	select {
	case n := <-late:
		t.Fatalf("a read's late Reply reached the stream: %+v", n)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSessionOf_ClaudeSaysTheSessionRunsClaude(t *testing.T) {
	assert.True(t, sessionOf(1, core.InstanceView{Program: "claude"}).Claude)
	assert.True(t, sessionOf(1, core.InstanceView{Program: "claude --model opus"}).Claude)
	assert.False(t, sessionOf(1, core.InstanceView{Program: "aider"}).Claude)
}

func TestTurnsOf_EveryFromKindAndStateIsInItsUnion(t *testing.T) {
	u := unions()
	in := func(typ reflect.Type, word string) bool {
		return slices.Contains(u[typ].values, word)
	}
	var steps []transcript.Step
	for _, st := range []string{transcript.StatePending, transcript.StateDone, transcript.StateFailed, transcript.StateInterrupted} {
		steps = append(steps, transcript.Step{Tool: "Bash", State: st})
	}
	var items []transcript.Item
	for _, k := range []string{transcript.KindText, transcript.KindThinking, transcript.KindSteps, transcript.KindCompacted, transcript.KindNote} {
		items = append(items, transcript.Item{Kind: k, Text: "x", Steps: steps})
	}
	var turns []transcript.Turn
	for _, from := range []string{transcript.FromYou, transcript.FromPlugin, transcript.FromPeer, transcript.FromTask, transcript.FromBrief} {
		turns = append(turns, transcript.Turn{From: from, Items: items})
	}
	froms := map[turnFrom]bool{}
	kinds := map[itemKind]bool{}
	states := map[stepState]bool{}
	for _, agent := range []string{transcript.AgentRunning, transcript.AgentFinished, transcript.AgentUnknown} {
		out := turnsOf(transcript.Page{Turns: turns, Agent: &transcript.AgentInfo{ID: "a", State: agent}})
		require.NotNil(t, out.Agent)
		assert.True(t, in(reflect.TypeFor[agentPageState](), string(out.Agent.State)), "agent %q", out.Agent.State)
		for _, tj := range out.Turns {
			froms[tj.From] = true
			assert.True(t, in(reflect.TypeFor[turnFrom](), string(tj.From)), "from %q", tj.From)
			for _, ij := range tj.Items {
				kinds[ij.Kind] = true
				assert.True(t, in(reflect.TypeFor[itemKind](), string(ij.Kind)), "kind %q", ij.Kind)
				for _, sj := range ij.Steps {
					states[sj.State] = true
					assert.True(t, in(reflect.TypeFor[stepState](), string(sj.State)), "state %q", sj.State)
				}
			}
		}
	}
	assert.Len(t, froms, 5, "each of the five From words")
	assert.Len(t, kinds, 5, "each Kind word")
	assert.Len(t, states, 4, "each step State word")
}

func TestPatchOf_EveryStatusAndOmittedIsInItsUnion(t *testing.T) {
	u := unions()
	var files []git.FilePatch
	for _, st := range []string{git.StatusAdded, git.StatusModified, git.StatusDeleted, git.StatusRenamed, git.StatusCopied} {
		files = append(files, git.FilePatch{Path: "f", Status: st})
	}
	for _, om := range []string{"", git.OmittedLines, git.OmittedBudget} {
		files = append(files, git.FilePatch{Path: "g", Status: git.StatusModified, Omitted: om})
	}
	out := patchOf(git.Patch{Base: "abc", Files: files})
	require.Len(t, out.Files, len(files))
	for _, f := range out.Files {
		assert.Contains(t, u[reflect.TypeFor[fileStatus]()].values, string(f.Status))
		assert.Contains(t, u[reflect.TypeFor[fileOmitted]()].values, string(f.Omitted))
	}
}

// newWorkspaceDef is a registry entry for a new workspace named name: a
// temp dir as its path, whose .loom dir holds the config and state files the
// daemon loads one from.
func newWorkspaceDef(t *testing.T, name string) config.Workspace {
	t.Helper()
	def := config.Workspace{Name: name, Path: t.TempDir()}
	dir := config.WorkspaceConfigDir(&def)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, config.ConfigFileName), []byte(`{"default_program":"claude"}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, config.StateFileName), []byte(`{"instances":[]}`), 0o644))
	return def
}

// writeRegistry makes the registry file hold exactly defs, in that order.
func (e *apiEnv) writeRegistry(defs ...config.Workspace) {
	e.t.Helper()
	require.NoError(e.t, config.SaveWorkspaceRegistry(&config.WorkspaceRegistry{Workspaces: defs}))
}

func (e *apiEnv) workspaces() (int, workspaceListJSON, []byte) {
	e.t.Helper()
	status, out := e.do(http.MethodGet, "/api/v1/workspaces", nil)
	var got workspaceListJSON
	if status == http.StatusOK {
		require.NoError(e.t, json.Unmarshal(out, &got), "body: %s", out)
	}
	return status, got, out
}

func TestAPI_WorkspacesAreTheRegisteredServedOnesInRegistryOrder(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	beta, alpha := newWorkspaceDef(t, "beta"), newWorkspaceDef(t, "alpha")
	env.writeRegistry(beta, env.def, alpha)

	global := false
	for _, v := range env.layer.client.Workspaces() {
		global = global || v.Name == ""
	}
	require.True(t, global, "the global workspace is served")

	status, got, out := env.workspaces()
	require.Equal(t, http.StatusOK, status, string(out))
	assert.Equal(t, workspaceListJSON{{"beta", "beta"}, {"toy", "toy"}, {"alpha", "alpha"}}, got)
	for _, e := range got {
		assert.NotEmpty(t, e.Name)
	}
}

func TestAPI_WorkspacesRereadTheRegistry(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	_, got, _ := env.workspaces()
	assert.Equal(t, workspaceListJSON{{"toy", "toy"}}, got)

	late := newWorkspaceDef(t, "late")
	env.writeRegistry(env.def, late)
	status, got, out := env.workspaces()
	require.Equal(t, http.StatusOK, status, string(out))
	assert.Equal(t, workspaceListJSON{{"toy", "toy"}, {"late", "late"}}, got)
}

func TestAPI_WorkspacesNameADirectoryRegisteredTwiceByEachEntry(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	alias := config.Workspace{Name: "alias", Path: env.def.Path}
	env.writeRegistry(env.def, alias)

	status, got, out := env.workspaces()
	require.Equal(t, http.StatusOK, status, string(out))
	assert.Equal(t, workspaceListJSON{{"toy", "toy"}, {"alias", "toy"}}, got)
}

func TestServedFor_NeverMatchesTheGlobalWorkspaceOrAnUnservedEntry(t *testing.T) {
	toy := config.Workspace{Name: "toy", Path: t.TempDir()}
	toyDir := config.WorkspaceConfigDir(&toy)
	twin := config.Workspace{Name: "twin", Path: t.TempDir()}
	global := core.WorkspaceView{ID: 1, Name: "", Label: "global", ConfigDir: config.WorkspaceConfigDir(&twin)}
	served := []core.WorkspaceView{global, {ID: 2, Name: "toy", Label: "toy", ConfigDir: toyDir}}

	_, ok := servedFor(config.Workspace{Name: "ghost", Path: t.TempDir()}, served)
	assert.False(t, ok, "a path no view holds")

	_, ok = servedFor(twin, []core.WorkspaceView{global})
	assert.False(t, ok, "the global twin: a view with no name")
	_, ok = servedFor(config.Workspace{Name: "", Path: toy.Path}, served)
	assert.False(t, ok, "an entry with no name")

	moved := config.Workspace{Name: "toy", Path: t.TempDir()}
	_, ok = servedFor(moved, served)
	assert.False(t, ok, "a name re-registered at another directory")

	for _, name := range []string{"toy", "alias"} {
		v, ok := servedFor(config.Workspace{Name: name, Path: toy.Path}, served)
		assert.True(t, ok, name)
		assert.Equal(t, core.WorkspaceID(2), v.ID, name)
	}
}

func TestAPI_WorkspacesWithAnUnreadableRegistryIs503(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	global := os.Getenv(config.EnvGlobalDir)
	require.NoError(t, os.WriteFile(filepath.Join(global, "workspaces.json"), []byte("not json"), 0o644))

	status, out := env.do(http.MethodGet, "/api/v1/workspaces", nil)
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "the workspace registry could not be read", apiErrorOf(t, out))
	assert.NotContains(t, string(out), global)
	assert.NotContains(t, string(out), "workspaces.json")
}

func TestAPI_SessionIsTheObjectTheStreamCarries(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running), apiInstance(t, "two", session.Paused)}})
	hubHolds := func(id core.InstanceID) (sessionJSON, bool) {
		env.layer.hub.mu.Lock()
		defer env.layer.hub.mu.Unlock()
		for _, s := range env.layer.hub.fleet.sessions[env.ws] {
			if s.ID == id {
				return s, true
			}
		}
		return sessionJSON{}, false
	}
	require.Eventually(t, func() bool {
		_, one := hubHolds(env.ids["one"])
		_, two := hubHolds(env.ids["two"])
		return one && two
	}, 5*time.Second, 10*time.Millisecond, "the hub never held both sessions")

	for _, title := range []string{"one", "two"} {
		id := env.ids[title]
		status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", id), nil)
		require.Equal(t, http.StatusOK, status, string(out))
		mine, _ := hubHolds(id)
		want, err := json.Marshal(mine)
		require.NoError(t, err)
		assert.JSONEq(t, string(want), string(out), title)
		var got sessionJSON
		require.NoError(t, json.Unmarshal(out, &got))
		assert.Equal(t, env.ws, got.Workspace)
	}
}

func TestAPI_SessionCarriesItsJobsBadge(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	id := env.ids["one"]
	env.layer.hub.mu.Lock()
	env.layer.hub.fleet.jobs = map[core.InstanceID]sessionJobs{id: {label: "2 running"}}
	env.layer.hub.mu.Unlock()

	status, out := env.do(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", id), nil)
	require.Equal(t, http.StatusOK, status, string(out))
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &raw))
	assert.JSONEq(t, `"2 running"`, string(raw["jobs_label"]))
	assert.JSONEq(t, `[]`, string(raw["jobs"]))
}

func TestAPI_SessionOfAnUnknownIDOrAWorkspaceTerminalIs404(t *testing.T) {
	term, err := session.NewInstance(session.InstanceOptions{Title: "term", Path: t.TempDir(), Program: "claude", IsWorkspaceTerminal: true})
	require.NoError(t, err)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{term}})
	for _, id := range []string{fmt.Sprint(env.ids["term"]), "999999", "0", "abc", "9007199254740993"} {
		status, out := env.do(http.MethodGet, "/api/v1/sessions/"+id, nil)
		assert.Equal(t, http.StatusNotFound, status, id)
		assert.Equal(t, "no such session", apiErrorOf(t, out), id)
	}
}

func TestAPI_SessionNeedsADevice(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "one", session.Running)}})
	status, out, _ := env.send(http.MethodGet, fmt.Sprintf("/api/v1/sessions/%d", env.ids["one"]), nil, false)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.NotEmpty(t, apiErrorOf(t, out))
	assert.Empty(t, env.logged(), "the model saw nothing")
}

const webOther = "1d2e3f40-5a6b-4c7d-8e9f-a0b1c2d3e4f5"

// withOtherConversation writes a second conversation, headless and older,
// beside inst's transcript, with one subagent, and returns the project dir.
func withOtherConversation(t *testing.T, inst *session.Instance) string {
	t.Helper()
	_, path := inst.ClaudeSession()
	dir := filepath.Dir(path)
	require.NoError(t, os.WriteFile(filepath.Join(dir, webOther+".jsonl"), []byte(
		`{"type":"user","timestamp":"2026-10-23T11:00:00.000Z","entrypoint":"sdk-cli","promptSource":"typed","message":{"role":"user","content":"judge the plan"}}`+"\n"+
			`{"type":"assistant","timestamp":"2026-10-23T11:00:04.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Approved."}]}}`+"\n"), 0o600))
	sub := filepath.Join(dir, webOther, "subagents")
	require.NoError(t, os.MkdirAll(sub, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "agent-c3.jsonl"), []byte(
		`{"type":"user","isSidechain":true,"timestamp":"2026-10-23T11:00:01.000Z","message":{"role":"user","content":"Read the spec."}}`+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "agent-c3.meta.json"), []byte(`{"agentType":"Explore","description":"read the spec","finished":true}`), 0o600))
	return dir
}

func TestAPI_ChatsListsTheSessionsConversations(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	inst := apiWithTranscript(t, "talk", talkLines...)
	dir := withOtherConversation(t, inst)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/chats", env.ids["talk"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var out chatsJSON
	require.NoError(t, json.Unmarshal(got.body, &out))
	require.Len(t, out.Conversations, 2)
	other, current := out.Conversations[0], out.Conversations[1]
	assert.Equal(t, chatConversationJSON{
		ID: webOther, Entrypoint: "sdk-cli", Current: false, Started: "2026-10-23T11:00:00Z",
		Updated: other.Updated, Bytes: fileSize(t, filepath.Join(dir, webOther+".jsonl")),
	}, other)
	assert.Equal(t, webConv, current.ID)
	assert.True(t, current.Current)
	assert.NotEmpty(t, current.Updated)
	require.Len(t, out.Agents, 1)
	assert.Equal(t, chatAgentJSON{
		ID: "c3", Conversation: webOther, Type: "Explore", Description: "read the spec",
		State: "finished", Started: "2026-10-23T11:00:01Z",
		Bytes: fileSize(t, filepath.Join(dir, webOther, "subagents", "agent-c3.jsonl")),
	}, out.Agents[0])
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "chats", session: env.ids["talk"], result: "200 ok"})
	assert.False(t, env.tracked(env.lastReq()), "an answered read holds no Reply")
}

func TestAPI_ChatsOfASessionWithNoChatsIsEmptyLists(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "fresh", session.Paused)}})

	got := env.readAnswer(fmt.Sprintf("/api/v1/sessions/%d/chats", env.ids["fresh"]))
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.JSONEq(t, `{"conversations":[],"agents":[]}`, string(got.body))
}

func TestAPI_TurnsOfReadsAnotherConversation(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	inst := apiWithTranscript(t, "talk", talkLines...)
	withOtherConversation(t, inst)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	base := fmt.Sprintf("/api/v1/sessions/%d/turns?of=%s", env.ids["talk"], webOther)

	got := env.readAnswer(base)
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	var page turnsJSON
	require.NoError(t, json.Unmarshal(got.body, &page))
	assert.Equal(t, webOther, page.Conversation)
	require.Len(t, page.Turns, 1)
	assert.Equal(t, "judge the plan", page.Turns[0].Text)
	require.Len(t, page.Turns[0].Items, 1)
	assert.Equal(t, "Approved.", page.Turns[0].Items[0].Text, "another conversation's text item carries its Markdown too")
	assert.Nil(t, page.Earlier, "the whole conversation: no earlier page")

	sub := env.readAnswer(base + "&agent=c3")
	require.Equal(t, http.StatusOK, sub.status, "body: %s", sub.body)
	require.NoError(t, json.Unmarshal(sub.body, &page))
	require.NotNil(t, page.Agent)
	assert.Equal(t, "c3", page.Agent.ID)
	require.Len(t, page.Turns, 1)
	assert.Equal(t, "Read the spec.", page.Turns[0].Text)
}

func TestAPI_TurnsOfThatIsNoConversationIDIs400(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiWithTranscript(t, "talk", talkLines...)}})
	base := fmt.Sprintf("/api/v1/sessions/%d/turns", env.ids["talk"])

	for _, of := range []string{"..%2Fx", "a%2Fb", strings.ToUpper(webOther), webOther + ".jsonl", "%2Fetc%2Fpasswd"} {
		status, out := env.do(http.MethodGet, base+"?of="+of, nil)
		assert.Equal(t, http.StatusBadRequest, status, of)
		assert.Contains(t, apiErrorOf(t, out), "not a conversation id", of)
	}
	assert.Empty(t, env.loop.JobsForTest(), "a refused query reaches no model")
}

// archiveAnswer requests the session's chat archive with header set, plays
// the loop's part for the export job, and returns the answer.
func (e *apiEnv) archiveAnswer(id core.InstanceID, header http.Header) apiAnswer {
	e.t.Helper()
	ch := make(chan apiAnswer, 1)
	go func() {
		req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/api/v1/sessions/%d/chats/archive", e.addr, id), nil)
		if err != nil {
			ch <- apiAnswer{err: err}
			return
		}
		for k, vs := range header {
			req.Header[k] = vs
		}
		req.AddCookie(e.cookie)
		resp, err := httpClient().Do(req)
		if err != nil {
			ch <- apiAnswer{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		ch <- apiAnswer{status: resp.StatusCode, header: resp.Header, body: data, err: err}
	}()
	job := e.heldJob()
	e.finish(job())
	return e.answer(ch)
}

func TestAPI_ChatsArchiveStreamsTheZip(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	inst := apiWithTranscript(t, "talk", talkLines...)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	id := env.ids["talk"]

	got := env.archiveAnswer(id, nil)
	require.Equal(t, http.StatusOK, got.status, "body: %s", got.body)
	assert.Equal(t, "application/zip", got.header.Get("Content-Type"))
	zips, err := filepath.Glob(filepath.Join(session.ClaudeChatArchiveDir(inst.ConfigDir), "*.zip"))
	require.NoError(t, err)
	require.Len(t, zips, 1)
	assert.Equal(t, `attachment; filename="`+filepath.Base(zips[0])+`"`, got.header.Get("Content-Disposition"))
	want, err := os.ReadFile(zips[0])
	require.NoError(t, err)
	assert.Equal(t, want, got.body, "the archive's bytes")
	zr, err := zip.NewReader(bytes.NewReader(got.body), int64(len(got.body)))
	require.NoError(t, err)
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	assert.Contains(t, names, webConv+".jsonl")
	assert.Contains(t, env.logged(), loggedAction{device: "phone", name: "chats_archive", session: id, result: "200 ok"})

	part := env.archiveAnswer(id, http.Header{"Range": {"bytes=0-9"}})
	require.Equal(t, http.StatusPartialContent, part.status)
	assert.Equal(t, want[:10], part.body, "a range resumes a download")
}

// TestAPI_ChatsArchiveResumesOnlyTheSameZip: every request snapshots
// afresh, so a resumed download names the zip it began with (If-Range with
// the ETag) and gets the whole new zip when that one was replaced, never
// the new zip's bytes spliced onto the old one's.
func TestAPI_ChatsArchiveResumesOnlyTheSameZip(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	inst := apiWithTranscript(t, "talk", talkLines...)
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{inst}})
	id := env.ids["talk"]
	// A paused session's chats are older than a snapshot's slack (2 s),
	// which reads anything newer as changed and writes the zip again.
	_, transcript := inst.ClaudeSession()
	old := time.Now().Add(-time.Hour)
	require.NoError(t, filepath.WalkDir(filepath.Dir(transcript), func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, old, old)
	}))

	first := env.archiveAnswer(id, nil)
	require.Equal(t, http.StatusOK, first.status, "body: %s", first.body)
	etag := first.header.Get("ETag")
	require.NotEmpty(t, etag, "the archive names its version")

	same := env.archiveAnswer(id, http.Header{"Range": {"bytes=0-9"}, "If-Range": {etag}})
	require.Equal(t, http.StatusPartialContent, same.status, "an unchanged zip resumes")
	assert.Equal(t, first.body[:10], same.body)
	assert.Equal(t, etag, same.header.Get("ETag"))

	withOtherConversation(t, inst)
	changed := env.archiveAnswer(id, http.Header{"Range": {"bytes=0-9"}, "If-Range": {etag}})
	require.Equal(t, http.StatusOK, changed.status, "a replaced zip is sent whole")
	assert.NotEqual(t, etag, changed.header.Get("ETag"))
	assert.NotEqual(t, first.body, changed.body)
	zips, err := filepath.Glob(filepath.Join(session.ClaudeChatArchiveDir(inst.ConfigDir), "*.zip"))
	require.NoError(t, err)
	require.Len(t, zips, 1)
	want, err := os.ReadFile(zips[0])
	require.NoError(t, err)
	assert.Equal(t, want, changed.body)
}

func TestAPI_ChatsArchiveOfASessionWithNoChatsIs409(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{apiInstance(t, "fresh", session.Paused)}})

	got := env.archiveAnswer(env.ids["fresh"], nil)
	assert.Equal(t, http.StatusConflict, got.status)
	assert.Equal(t, "application/json", got.header.Get("Content-Type"))
	assert.Contains(t, apiErrorOf(t, got.body), "fresh has no chats to export")
}

// fileSize is the size of the file at path.
func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	require.NoError(t, err)
	return fi.Size()
}
