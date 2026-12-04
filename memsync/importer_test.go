package memsync_test

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/memsync/weavertest"
	"github.com/aidan-bailey/loom/session/claudetmp"
)

// claudeProjectsMemory is Claude's own memory dir for the fixture's
// repository under its Claude config dir.
func claudeProjectsMemory(t *testing.T, f *fixture) string {
	t.Helper()
	key, truncated := claudetmp.DirName(physical(t, f.repo))
	require.False(t, truncated)
	return filepath.Join(f.claude, "projects", key, "memory")
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
}

// importPuts is the paths the import pushed, sorted.
func importPuts(f *fixture) []string {
	var out []string
	for _, r := range f.requests("PUT file") {
		if r.Meta.Agent == memsync.AgentImport {
			out = append(out, r.Path)
		}
	}
	sort.Strings(out)
	return out
}

var oldMemories = map[string]string{
	"a.md":        "A",
	"sub/b.md":    "B",
	"MEMORY.md":   "- old index",
	".hidden.md":  "h",
	"bad name.md": "x",
	"notes.txt":   "n",
}

func TestImport_EmptyAndNeverWrittenImportsOnce(t *testing.T) {
	f := newFixture(t)
	writeFiles(t, claudeProjectsMemory(t, f), oldMemories)

	require.NotEmpty(t, f.launch().Dir)
	assert.Equal(t, []string{"a.md", "sub/b.md"}, importPuts(f))
	for _, r := range f.requests("PUT file") {
		assert.Equal(t, memsync.Meta{Workspace: wsName, Session: title, Agent: memsync.AgentImport}, r.Meta)
	}
	assert.Equal(t, map[string]string{"a.md": "A", "sub/b.md": "B"}, f.stub.Files(repoID))
	assert.Equal(t, "A", f.read("a.md"), "the imported files load into the dir")
	assert.Equal(t, "- [a](a.md)\n- [sub/b](sub/b.md)\n", f.read(memsync.IndexFile))
	decided, _ := f.state()
	assert.True(t, decided)

	// A Weaver that again reports an empty, never-written store (a fresh
	// one) gets no second import: the decision is Loom's record.
	fresh := weavertest.New(t)
	fresh.AddRepo(memsync.Repository{ID: repoID, URL: repoURL})
	f.stub = fresh
	f.s.SetConnection(f.conn())
	f.clock.advance(time.Minute + time.Second)
	require.NotEmpty(t, f.launch().Dir)
	require.NotEmpty(t, f.requests("GET memories"))
	assert.Empty(t, importPuts(f))
}

func TestImport_EmptyButWrittenDoesNotImport(t *testing.T) {
	f := newFixture(t)
	writeFiles(t, claudeProjectsMemory(t, f), oldMemories)
	f.stub.SetFile(repoID, "x.md", "x")
	f.deleteInWeaver("x.md") // emptied on purpose

	require.NotEmpty(t, f.launch().Dir)
	assert.Empty(t, importPuts(f))
	decided, _ := f.state()
	assert.True(t, decided)
}

func TestImport_FlagAbsentSkipsAndWarnsOnce(t *testing.T) {
	f := newFixture(t)
	writeFiles(t, claudeProjectsMemory(t, f), oldMemories)
	f.stub.OmitEverWritten(true)
	warning := "memory sync: Weaver doesn't report whether " + repoURL + " ever had memories; the one-time import waits for a Weaver that does"

	require.NotEmpty(t, f.launch().Dir)
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Empty(t, importPuts(f))
	f.eventually(func() bool { return f.notices.count(warning) == 1 }, "warned")
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, 1, f.notices.count(warning), "once per daemon run")
	decided, _ := f.state()
	assert.False(t, decided)

	f.stub.OmitEverWritten(false)
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Equal(t, []string{"a.md", "sub/b.md"}, importPuts(f), "undecided: a Weaver that reports the flag gets the import")
}

func TestImport_SourceOrder(t *testing.T) {
	f := newFixture(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFiles(t, filepath.Join(home, "mem"), map[string]string{"user.md": "U"})
	writeFiles(t, claudeProjectsMemory(t, f), map[string]string{"project.md": "P"})
	writeFiles(t, f.claude, map[string]string{"settings.json": `{"autoMemoryDirectory": "~/mem"}`})

	require.NotEmpty(t, f.launch().Dir)
	assert.Equal(t, []string{"user.md"}, importPuts(f), "the user's own setting beats Claude's projects dir")
}

func TestImport_ProjectsDirUnderClaudeConfigDirEnv(t *testing.T) {
	f := newFixture(t)
	env := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", env)
	key, _ := claudetmp.DirName(physical(t, f.repo))
	writeFiles(t, filepath.Join(env, "projects", key, "memory"), map[string]string{"env.md": "E"})

	req := f.req(memsync.LaunchWait)
	req.ClaudeConfigDir = ""
	require.NotEmpty(t, f.s.Launch(req).Dir)
	assert.Equal(t, []string{"env.md"}, importPuts(f))
}

func TestImport_SkipsMemoryMDAndInvalidNames(t *testing.T) {
	f := newFixture(t)
	writeFiles(t, claudeProjectsMemory(t, f), oldMemories)
	require.NotEmpty(t, f.launch().Dir)
	for _, r := range f.requests("PUT file") {
		assert.True(t, memsync.ValidPath(r.Path), r.Path)
	}
	assert.Equal(t, []string{"a.md", "sub/b.md"}, importPuts(f))
}

func TestImport_PartialFailureIsRetriedNextLaunch(t *testing.T) {
	f := newFixture(t)
	writeFiles(t, claudeProjectsMemory(t, f), map[string]string{"a.md": "A", "sub/b.md": "B"})
	f.tripper.setFail(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut && r.URL.Query().Get("path") == "sub/b.md" {
			return nil, errors.New("connection reset")
		}
		return nil, nil
	})

	require.NotEmpty(t, f.launch().Dir)
	assert.Equal(t, map[string]string{"a.md": "A"}, f.stub.Files(repoID))
	decided, _ := f.state()
	assert.False(t, decided, "a part-way import is not decided")
	f.eventually(func() bool {
		return f.notices.count(title+": memory not synced with Weaver (unreachable); using the local copy") == 1
	}, "the launch is warned")

	f.tripper.setFail(nil)
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Equal(t, map[string]string{"a.md": "A", "sub/b.md": "B"}, f.stub.Files(repoID))
	decided, _ = f.state()
	assert.True(t, decided)
}

func TestImport_NeverChangesTheSourceDir(t *testing.T) {
	f := newFixture(t)
	src := claudeProjectsMemory(t, f)
	writeFiles(t, src, oldMemories)
	before := snapshotTree(t, src)

	require.NotEmpty(t, f.launch().Dir)
	require.NotEmpty(t, importPuts(f))
	time.Sleep(50 * time.Millisecond) // polls run too
	assert.Equal(t, before, snapshotTree(t, src))
}

type treeEntry struct {
	content string
	mode    fs.FileMode
	mod     time.Time
}

func snapshotTree(t *testing.T, root string) map[string]treeEntry {
	t.Helper()
	out := map[string]treeEntry{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		e := treeEntry{mode: fi.Mode(), mod: fi.ModTime()}
		if !d.IsDir() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.content = string(data)
		}
		out[p] = e
		return nil
	}))
	return out
}

func TestImport_AResumedImportKeepsALaterEdit(t *testing.T) {
	f := newFixture(t, withSettle(time.Hour))
	writeFiles(t, claudeProjectsMemory(t, f), map[string]string{"a.md": "A", "sub/b.md": "B"})
	f.tripper.setFail(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut && r.URL.Query().Get("path") == "sub/b.md" {
			return nil, errors.New("connection reset")
		}
		return nil, nil
	})
	require.NotEmpty(t, f.launch().Dir) // a.md imported, sub/b.md not
	f.tripper.setFail(nil)
	f.clock.advance(time.Second) // past the backoff
	f.write("a.md", "A2")
	require.NoError(t, f.s.Report(f.dir(), "a.md", memsync.Attribution{Agent: memsync.AgentClaude}))
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "A2" }, "the edit is pushed")

	require.NotEmpty(t, f.relaunch().Dir) // the import resumes
	assert.Equal(t, map[string]string{"a.md": "A2", "sub/b.md": "B"}, f.stub.Files(repoID), "only what was left out is imported")
	assert.Equal(t, "A2", f.read("a.md"))
	decided, _ := f.state()
	assert.True(t, decided)
}

func TestImport_AnUnreadableSourceFileIsSkippedAndTheImportDecided(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file this user can't read")
	}
	f := newFixture(t)
	src := claudeProjectsMemory(t, f)
	writeFiles(t, src, map[string]string{"a.md": "A", "locked.md": "L"})
	require.NoError(t, os.Chmod(filepath.Join(src, "locked.md"), 0))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(src, "locked.md"), 0o600) })

	require.NotEmpty(t, f.launch().Dir)
	assert.Equal(t, []string{"a.md"}, importPuts(f))
	decided, _ := f.state()
	assert.True(t, decided, "a file that can't be read never keeps the import open")
	f.write("a.md", "A2")
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "A2" }, "a later edit is pushed")
	require.NotEmpty(t, f.relaunch().Dir)
	assert.Equal(t, "A2", f.stub.Files(repoID)["a.md"], "no later load imports over it")
	assert.Equal(t, []string{"a.md"}, importPuts(f))
}
