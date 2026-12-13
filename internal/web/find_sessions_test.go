package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// findQuery is GET /api/v1/sessions's path for a workspace and a title.
func findQuery(workspace, title string) string {
	return "/api/v1/sessions?" + url.Values{"workspace": {workspace}, "title": {title}}.Encode()
}

// matchesOf decodes a 200 answer of GET /api/v1/sessions, as
// matchesOf(t)(status, body), so a call answering both can be passed whole.
func matchesOf(t *testing.T) func(status int, body []byte) sessionMatchListJSON {
	return func(status int, body []byte) sessionMatchListJSON {
		t.Helper()
		require.Equal(t, http.StatusOK, status, string(body))
		var got sessionMatchListJSON
		require.NoError(t, json.Unmarshal(body, &got), "body: %s", body)
		return got
	}
}

// TestIntegrationListener_FindSessionsListsTheTokensOwnSessionsOfExactlyThatTitle:
// a caller whose create got no clear answer asks whether it landed, by the
// workspace and title it sent. It learns its own session's ID and creation
// time to the nanosecond, never of a session another token or the phone
// created, and only under exactly that title.
func TestIntegrationListener_FindSessionsListsTheTokensOwnSessionsOfExactlyThatTitle(t *testing.T) {
	env, addr, tokens := integrationEnv(t, []*session.Instance{
		ownedInstance(t, "mine", "weaver"), ownedInstance(t, "theirs", "other"), ownedInstance(t, "phones", ""),
	}, "weaver", "other")
	find := func(token, workspace, title string) (int, []byte) {
		return answerOf(t, integrationDo(t, addr, token, http.MethodGet, findQuery(workspace, title), ""))
	}
	mine := env.view(env.ids["mine"])

	for _, workspace := range []string{"toy", strconv.FormatUint(uint64(env.ws), 10)} {
		for _, title := range []string{"mine", "  mine\t"} {
			got := matchesOf(t)(find(tokens["weaver"], workspace, title))
			require.Len(t, got, 1, "%s %q", workspace, title)
			assert.Equal(t, env.ids["mine"], got[0].ID)
			at, err := time.Parse(time.RFC3339Nano, got[0].CreatedAt)
			require.NoError(t, err)
			assert.True(t, at.Equal(mine.CreatedAt), "%s is the record's creation time to the nanosecond, %s", got[0].CreatedAt, mine.CreatedAt)
			assert.Equal(t, time.UTC, at.Location())
		}
	}

	for _, title := range []string{"theirs", "phones", "min", "Mine", "mine2", "mi*", "toy"} {
		status, body := find(tokens["weaver"], "toy", title)
		assert.Equal(t, http.StatusOK, status, "%q: %s", title, body)
		assert.JSONEq(t, "[]", string(body), "%q: none of the token's own", title)
	}
	got := matchesOf(t)(find(tokens["other"], "toy", "theirs"))
	require.Len(t, got, 1)
	assert.Equal(t, env.ids["theirs"], got[0].ID, "each token finds its own")

	for _, tc := range []struct{ query, want string }{
		{"/api/v1/sessions?title=mine", "workspace: no such workspace"},
		{findQuery("", "mine"), "workspace: no such workspace"},
		{findQuery("nope", "mine"), "workspace: no such workspace"},
		{findQuery("99999", "mine"), "workspace: no such workspace"},
		{"/api/v1/sessions?workspace=toy", "title cannot be empty"},
		{findQuery("toy", " "), "title cannot be empty"},
	} {
		status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodGet, tc.query, ""))
		assert.Equal(t, http.StatusBadRequest, status, "%s: %s", tc.query, body)
		assert.Equal(t, tc.want, apiErrorOf(t, body), tc.query)
	}
}

// TestIntegrationListener_FindSessionsFindsWhatTheTokensCreateMade: the
// lookup answers the ID the create would have answered, had its answer come.
func TestIntegrationListener_FindSessionsFindsWhatTheTokensCreateMade(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver")
	env.layer.reqs.timeout = 10 * time.Second

	status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodPost, "/api/v1/sessions", `{"workspace": "toy", "title": "fix it"}`))
	require.Equal(t, http.StatusCreated, status, string(body))
	var made createdJSON
	require.NoError(t, json.Unmarshal(body, &made))

	got := matchesOf(t)(answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodGet, findQuery("toy", "fix it"), "")))
	require.Len(t, got, 1)
	assert.Equal(t, made.ID, got[0].ID)
}

// TestIntegrationListener_ACreateTheModelRefusesForATakenTitleIs409: a
// create that passed the layer's title check while another create of the
// title was still on its way to the model is refused there, and the token
// gets the 409 it would have got from the layer's own check.
func TestIntegrationListener_ACreateTheModelRefusesForATakenTitleIs409(t *testing.T) {
	env, addr, tokens := integrationEnv(t, nil, "weaver")
	env.layer.reqs.timeout = 10 * time.Second
	env.rb.mu.Lock()
	env.rb.beforeCreate = func(ws core.WorkspaceID, spec core.NewInstance) {
		// The create already past the check, unstarted: only its title matters.
		env.rb.Loop.Create(ws, core.NewInstance{Title: spec.Title, Path: spec.Path, Program: spec.Program, CreatedBy: spec.CreatedBy}, 0)
	}
	env.rb.mu.Unlock()

	status, body := answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodPost, "/api/v1/sessions", `{"workspace": "toy", "title": "twice"}`))
	assert.Equal(t, http.StatusConflict, status, string(body))
	assert.Equal(t, `toy already has a session titled "twice"`, apiErrorOf(t, body))

	got := matchesOf(t)(answerOf(t, integrationDo(t, addr, tokens["weaver"], http.MethodGet, findQuery("toy", "twice"), "")))
	assert.Len(t, got, 1, "one session under the title, the first create's")
}

// TestAPI_FindSessionsShowsThePhoneEverySessionOfTheTitle: the phone is the
// owner, as on the {id} routes, so it is not held to a token's sessions.
func TestAPI_FindSessionsShowsThePhoneEverySessionOfTheTitle(t *testing.T) {
	env := newAPIEnv(t, apiFixture{insts: []*session.Instance{
		ownedInstance(t, "theirs", "weaver"), ownedInstance(t, "phones", ""),
	}})
	for _, title := range []string{"theirs", "phones"} {
		got := matchesOf(t)(env.do(http.MethodGet, findQuery("toy", title), nil))
		require.Len(t, got, 1, title)
		assert.Equal(t, env.ids[title], got[0].ID)
	}
	status, body := env.do(http.MethodGet, findQuery("toy", "nobody"), nil)
	assert.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, "[]", string(body))
}

// TestAPI_FindSessionsTakesTheWorkspaceCreateTakes: create tells a name from
// an ID by its JSON type; a query has none, so a registered name is tried
// first and all digits are an ID only when no workspace has that name. Digits
// that would be either, or that the registry can't rule out as a name, are
// refused rather than guessed.
func TestAPI_FindSessionsTakesTheWorkspaceCreateTakes(t *testing.T) {
	env := newAPIEnv(t, apiFixture{})
	env.layer.reqs.timeout = 10 * time.Second
	year := newWorkspaceDef(t, "2026")
	env.writeRegistry(env.def, year)
	status, out := env.created(map[string]any{"workspace": "2026", "title": "x"})
	require.Equal(t, http.StatusCreated, status, string(out))
	var made createdJSON
	require.NoError(t, json.Unmarshal(out, &made))

	got := matchesOf(t)(env.do(http.MethodGet, findQuery("2026", "x"), nil))
	require.Len(t, got, 1, "a name of digits alone is the workspace of that name")
	assert.Equal(t, made.ID, got[0].ID)
	status, body := env.do(http.MethodGet, findQuery("toy", "x"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, "[]", string(body), "not another workspace's")

	digits := strconv.FormatUint(uint64(env.ws), 10)
	status, out = env.created(map[string]any{"workspace": env.ws, "title": "y"})
	env.requireCreatedIn(status, out, env.ws)
	assert.Len(t, matchesOf(t)(env.do(http.MethodGet, findQuery(digits, "y"), nil)), 1, "digits no workspace is named are the ID")

	env.writeRegistry(env.def, year, newWorkspaceDef(t, digits))
	status, body = env.do(http.MethodGet, findQuery(digits, "y"), nil)
	assert.Equal(t, http.StatusBadRequest, status, string(body))
	assert.Equal(t, fmt.Sprintf("workspace: %q is one workspace's name and another's ID", digits), apiErrorOf(t, body))

	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv(config.EnvGlobalDir), "workspaces.json"), []byte("not json"), 0o644))
	for _, workspace := range []string{"toy", digits} {
		status, body = env.do(http.MethodGet, findQuery(workspace, "y"), nil)
		assert.Equal(t, http.StatusBadRequest, status, "%s: %s", workspace, body)
		assert.Equal(t, "workspace: no such workspace", apiErrorOf(t, body), "an unreadable registry, by %s", workspace)
	}
}
