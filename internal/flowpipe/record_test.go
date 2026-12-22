package flowpipe

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlainID(t *testing.T) {
	for _, ok := range []string{"plan", "a.b_c-1", "2026-11-30-x"} {
		assert.True(t, PlainID(ok), ok)
	}
	for _, bad := range []string{"", ".hidden", ".", "..", "a/b", "a:b", "a b"} {
		assert.False(t, PlainID(bad), bad)
	}
}

func TestKeys_RoundTrip(t *testing.T) {
	assert.Equal(t, "gate:p:submitted", GateKey("p", "submitted"))
	kind, id, state, ok := ParseKey(GateKey("p", "submitted"))
	assert.True(t, ok)
	assert.Equal(t, []string{"gate", "p", "submitted"}, []string{kind, id, state})

	assert.Equal(t, "ended:p", EndedKey("p"))
	kind, id, state, ok = ParseKey(EndedKey("p"))
	assert.True(t, ok)
	assert.Equal(t, []string{"ended", "p", ""}, []string{kind, id, state})

	assert.Equal(t, "pipeline:/x/p.json", UnreadableKey("/x/p.json"))
	for _, bad := range []string{UnreadableKey("/x/p.json"), "", "gate:p", "gate::submitted", "gate:p:", "ended:", "question:3"} {
		_, _, _, ok := ParseKey(bad)
		assert.False(t, ok, bad)
	}
}

func TestLaunch_RoundTrip(t *testing.T) {
	assert.Equal(t, "pipeline:7:plan", LaunchOf(7, "plan"))
	s, id, ok := ParseLaunch("pipeline:7:plan")
	assert.True(t, ok)
	assert.Equal(t, uint64(7), s)
	assert.Equal(t, "plan", id)
	for _, bad := range []string{"pipeline:0:p", "pipeline:x:p", "pipeline:-1:p", "pipeline:7:", "pipeline:7:a/b", "pipeline:7:a:b", "pipeline:7", "other:7:p"} {
		_, _, ok := ParseLaunch(bad)
		assert.False(t, ok, bad)
	}
}

func TestRecord_LiveAndNewer(t *testing.T) {
	for _, s := range []string{StateSubmitted, StateDrafting, StateDrafted, StateRunning} {
		assert.True(t, (&Record{State: s}).Live(), s)
	}
	for _, s := range []string{StateEnded, StateCancelled} {
		assert.False(t, (&Record{State: s}).Live(), s)
	}
	assert.False(t, (&Record{Schema: 0}).Newer())
	assert.False(t, (&Record{Schema: 1}).Newer())
	assert.True(t, (&Record{Schema: 2}).Newer())
}

func TestPaths(t *testing.T) {
	assert.Equal(t, "/s/pipelines", Dir("/s"))
	assert.Equal(t, "/s/pipelines/p.json", Path("/s", "p"))
	assert.Equal(t, "/g/loom-flow/p", CopyDir("/g", "p"))
}

func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(b, &m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestRecord_JSONKeys(t *testing.T) {
	full := Record{
		Schema: 1, ID: "p", State: StateRunning, Plan: "a", Spec: "b", Part: "1 of 2", Budget: "x",
		Session: 3, Title: "t", Account: "acc", Launch: "l", Draft: "d", Run: "r",
		Submitted: "s", Approved: "a", DraftedAt: "d", Started: "s", EndedAt: "e",
		Outcome: "o", Dismissed: true, Failure: "f",
		Stories: []Entry{{ID: "1", Title: "t", Tier: "x", Form: "brief"}}, Estimate: "e",
	}
	want := []string{"account", "approved", "budget", "dismissed", "draft", "drafted_at", "ended_at", "estimate",
		"failure", "id", "launch", "outcome", "part", "plan", "run", "schema", "session", "spec", "started",
		"state", "stories", "submitted", "title"}
	assert.Equal(t, want, jsonKeys(t, full))
	assert.Equal(t, []string{"form", "id", "tier", "title"}, jsonKeys(t, full.Stories[0]))

	minimal := Record{}
	assert.Equal(t, []string{"budget", "estimate", "id", "plan", "schema", "session", "spec", "state", "stories", "submitted", "title"},
		jsonKeys(t, minimal))
}

func fullRecord(id string) *Record {
	return &Record{
		Schema: Schema, ID: id, State: StateRunning, Plan: "docs/p.md", Spec: "docs/s.md", Part: "1 of 2", Budget: "draft $1",
		Session: 3, Title: "t", Account: "acc", Launch: LaunchOf(3, id), Draft: "d", Run: "r",
		Submitted: "2026-11-30T00:00:00Z", Approved: "a", DraftedAt: "d", Started: "s", EndedAt: "e",
		Outcome: "o", Dismissed: true, Failure: "f",
		Stories: []Entry{{ID: "1", Title: "t", Tier: "x", Form: "brief"}}, Estimate: "est",
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestSaveLoad_RoundTrip(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	path := Path(state, "p")
	in := fullRecord("p")
	require.NoError(t, Save(path, in))
	out, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, *in, *out)
	di, err := os.Stat(Dir(state))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

func TestSave_RefusesBadRecords(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	first := fullRecord("p")
	require.NoError(t, Save(path, first))

	big := fullRecord("p")
	for i := 0; i < 2000; i++ {
		big.Stories = append(big.Stories, Entry{ID: "s", Title: strings.Repeat("x", 200), Tier: "t", Form: "f"})
	}
	newer := fullRecord("p")
	newer.Schema = 2
	bad := func(f func(r *Record)) *Record { r := fullRecord("p"); f(r); return r }
	cases := map[string]*Record{
		"newer":          newer,
		"bad id":         bad(func(r *Record) { r.ID = "a/b" }),
		"id is not stem": bad(func(r *Record) { r.ID = "q" }),
		"empty state":    bad(func(r *Record) { r.State = "" }),
		"unknown state":  bad(func(r *Record) { r.State = "paused" }),
		"long estimate":  bad(func(r *Record) { r.Estimate = strings.Repeat("e", MaxEstimate+1) }),
		"long encoding":  big,
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, Save(path, r))
			got, err := Load(path)
			require.NoError(t, err)
			assert.Equal(t, *first, *got)
		})
	}

	t.Run("a refusal creates no directory", func(t *testing.T) {
		for name, r := range cases {
			missing := filepath.Join(t.TempDir(), "none", "p.json")
			assert.Error(t, Save(missing, r), name)
			_, err := os.Stat(filepath.Dir(missing))
			assert.True(t, errors.Is(err, os.ErrNotExist), name)
		}
	})

	t.Run("the bounds spare their edge", func(t *testing.T) {
		r := fullRecord("p")
		r.Estimate = strings.Repeat("e", MaxEstimate)
		require.NoError(t, Save(path, r))

		r = fullRecord("p")
		r.Title = ""
		enc, err := json.MarshalIndent(r, "", "  ")
		require.NoError(t, err)
		r.Title = strings.Repeat("x", MaxRecord-(len(enc)+1))
		require.NoError(t, Save(path, r))
		fi, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, int64(MaxRecord), fi.Size())
		got, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, r.Title, got.Title)

		over := *r
		over.Title += "x"
		assert.Error(t, Save(path, &over))
		got, err = Load(path)
		require.NoError(t, err)
		assert.Equal(t, r.Title, got.Title)
	})
}

func TestSave_ReplacesTheRecordWhole(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	a, b := fullRecord("p"), fullRecord("p")
	a.Title, b.Title = "first", "second"
	require.NoError(t, Save(path, a))
	require.NoError(t, Save(path, b))
	assert.Equal(t, []string{"p.json"}, entries(t, dir))
	got, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "second", got.Title)
}

func TestLoad_Refusals(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
		return p
	}

	_, err := Load(filepath.Join(dir, "missing.json"))
	assert.True(t, errors.Is(err, os.ErrNotExist))
	_, err = os.Stat(filepath.Join(dir, "missing.json"))
	assert.True(t, errors.Is(err, os.ErrNotExist))

	cases := []struct{ name, file, body, want string }{
		{"over the bound", "big.json", strings.Repeat(" ", MaxRecord+1), "over 256 KiB"},
		{"bad json", "bad.json", "{", "bad JSON"},
		{"no id", "noid.json", `{"id":""}`, "no id"},
		{"id not the stem", "p.json", `{"schema":1,"id":"q","state":"submitted"}`, `id "q" is not the file's name`},
		{"id with a path", "r.json", `{"schema":1,"id":"../r","state":"submitted"}`, "is not the file's name"},
		{"unknown state", "s.json", `{"schema":1,"id":"s","state":"paused"}`, `unknown state "paused"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec, err := Load(write(c.file, c.body))
			assert.Nil(t, rec)
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
		})
	}

	t.Run("exactly the bound loads", func(t *testing.T) {
		body := `{"schema":1,"id":"pad","state":"submitted"}`
		body += strings.Repeat(" ", MaxRecord-len(body))
		rec, err := Load(write("pad.json", body))
		require.NoError(t, err)
		assert.Equal(t, "pad", rec.ID)
	})
}

func TestLoad_ANewerRecordLoads(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "n.json")
	require.NoError(t, os.WriteFile(p, []byte(`{"schema":2,"id":"n","state":"frozen","future":true}`), 0o600))
	rec, err := Load(p)
	require.NoError(t, err)
	assert.True(t, rec.Newer())
	assert.Equal(t, "frozen", rec.State)

	m := filepath.Join(dir, "m.json")
	require.NoError(t, os.WriteFile(m, []byte(`{"schema":2,"id":"other","state":"frozen"}`), 0o600))
	_, err = Load(m)
	assert.Error(t, err)
}

func TestCreate_WritesAFreePath(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	path := Path(state, "p")
	in := fullRecord("p")
	require.NoError(t, Create(path, in))
	out, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, *in, *out)
	di, err := os.Stat(Dir(state))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), di.Mode().Perm())
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	assert.Equal(t, []string{"p.json"}, entries(t, Dir(state)))
}

func TestCreate_RefusesAnExistingFile(t *testing.T) {
	for _, existing := range []string{"", "{"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "p.json")
		a, b := fullRecord("p"), fullRecord("p")
		a.Title, b.Title = "A", "B"
		if existing == "" {
			require.NoError(t, Save(path, a))
		} else {
			require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))
		}
		before, err := os.ReadFile(path)
		require.NoError(t, err)

		err = Create(path, b)
		require.Error(t, err)
		assert.True(t, errors.Is(err, os.ErrExist))
		assert.Contains(t, err.Error(), path)
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, before, after)
		assert.Equal(t, []string{"p.json"}, entries(t, dir))
		if existing == "" {
			got, err := Load(path)
			require.NoError(t, err)
			assert.Equal(t, "A", got.Title)
		}
	}
}

func TestCreate_RefusesBadRecords(t *testing.T) {
	big := fullRecord("p")
	for i := 0; i < 2000; i++ {
		big.Stories = append(big.Stories, Entry{ID: "s", Title: strings.Repeat("x", 200)})
	}
	newer := fullRecord("p")
	newer.Schema = 2
	bad := func(f func(r *Record)) *Record { r := fullRecord("p"); f(r); return r }
	cases := map[string]*Record{
		"newer":          newer,
		"bad id":         bad(func(r *Record) { r.ID = "a/b" }),
		"id is not stem": bad(func(r *Record) { r.ID = "q" }),
		"empty state":    bad(func(r *Record) { r.State = "" }),
		"long estimate":  bad(func(r *Record) { r.Estimate = strings.Repeat("e", MaxEstimate+1) }),
		"long encoding":  big,
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "none", "p.json")
			assert.Error(t, Create(path, r))
			_, err := os.Stat(filepath.Dir(path))
			assert.True(t, errors.Is(err, os.ErrNotExist))
		})
	}
}

func TestCreate_OneOfTwoWritersWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	const n = 16
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := fullRecord("p")
			r.Title = fmt.Sprint(i)
			<-start
			errs[i] = Create(path, r)
		}()
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, err := range errs {
		if err == nil {
			assert.Equal(t, -1, winner, "two writers won")
			winner = i
			continue
		}
		assert.True(t, errors.Is(err, os.ErrExist), "%d: %v", i, err)
	}
	require.NotEqual(t, -1, winner)
	got, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprint(winner), got.Title)
	assert.Equal(t, []string{"p.json"}, entries(t, dir))
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

func TestList(t *testing.T) {
	state := t.TempDir()
	files, err := List(state)
	require.NoError(t, err)
	assert.Empty(t, files)

	require.NoError(t, Save(Path(state, "b"), fullRecord("b")))
	require.NoError(t, Save(Path(state, "a"), fullRecord("a")))
	writeFile(t, Path(state, "bad"), "{")
	writeFile(t, filepath.Join(Dir(state), "notes.txt"), "x")
	writeFile(t, filepath.Join(Dir(state), "c.json.tmp.1"), "{}")
	files, err = List(state)
	require.NoError(t, err)
	require.Len(t, files, 3)
	for i, stem := range []string{"a", "b", "bad"} {
		assert.Equal(t, Path(state, stem), files[i].Path)
	}
	assert.NoError(t, files[0].Err)
	assert.Equal(t, "a", files[0].Rec.ID)
	assert.Equal(t, "b", files[1].Rec.ID)
	assert.Error(t, files[2].Err)
	assert.Nil(t, files[2].Rec)

	plain := t.TempDir()
	writeFile(t, Dir(plain), "x")
	_, err = List(plain)
	assert.Error(t, err)
}

func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		require.NoError(t, err)
		if d.IsDir() {
			out[p] = "dir"
			return nil
		}
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		out[p] = string(b)
		return nil
	}))
	return out
}

func TestNextID_SkipsHeldIds(t *testing.T) {
	state := t.TempDir()
	next := func() string {
		t.Helper()
		before := snapshot(t, state)
		id, err := NextID(state, "plan")
		require.NoError(t, err)
		assert.Equal(t, before, snapshot(t, state))
		return id
	}
	assert.Equal(t, "plan", next())
	writeFile(t, Path(state, "plan"), "{}")
	assert.Equal(t, "plan-2", next())
	writeFile(t, Path(state, "plan-2"), "{")
	assert.Equal(t, "plan-3", next())

	other := t.TempDir()
	writeFile(t, Path(other, "plan"), "{}")
	writeFile(t, Path(other, "plan-3"), "{}")
	before := snapshot(t, other)
	id, err := NextID(other, "plan")
	require.NoError(t, err)
	assert.Equal(t, "plan-2", id)
	assert.Equal(t, before, snapshot(t, other))

	bad := t.TempDir()
	writeFile(t, Path(bad, "plan"), "{")
	before = snapshot(t, bad)
	id, err = NextID(bad, "plan")
	require.NoError(t, err)
	assert.Equal(t, "plan-2", id)
	assert.Equal(t, before, snapshot(t, bad))
}

func TestNextID_SkipsIdsEngineStatesName(t *testing.T) {
	for _, sub := range []string{"runs", "drafts"} {
		t.Run(sub, func(t *testing.T) {
			state := t.TempDir()
			writeFile(t, filepath.Join(state, sub, "x.json"), `{"pipeline":"plan"}`)
			id, err := NextID(state, "plan")
			require.NoError(t, err)
			assert.Equal(t, "plan-2", id)
		})
	}
	state := t.TempDir()
	writeFile(t, filepath.Join(state, "runs", "r1.json"), `{"pipeline":"plan"}`)
	writeFile(t, filepath.Join(state, "drafts", "d1.json"), `{"pipeline":"plan-2"}`)
	id, err := NextID(state, "plan")
	require.NoError(t, err)
	assert.Equal(t, "plan-3", id)

	quiet := t.TempDir()
	writeFile(t, filepath.Join(quiet, "runs", "a.json"), `{"pipeline":""}`)
	writeFile(t, filepath.Join(quiet, "runs", "b.json"), `{"pipeline":"other"}`)
	writeFile(t, filepath.Join(quiet, "runs", "torn.json"), `{`)
	writeFile(t, filepath.Join(quiet, "drafts", "notes.txt"), `{"pipeline":"plan"}`)
	id, err = NextID(quiet, "plan")
	require.NoError(t, err)
	assert.Equal(t, "plan", id)
}

func TestNextID_RefusesWhatItCannotProve(t *testing.T) {
	for _, stem := range []string{"", ".a", "a/b", "../x"} {
		_, err := NextID(t.TempDir(), stem)
		assert.Error(t, err, stem)
	}
	for _, name := range []string{"runs", "drafts", "pipelines"} {
		state := t.TempDir()
		writeFile(t, filepath.Join(state, name), "x")
		id, err := NextID(state, "plan")
		assert.Error(t, err, name)
		assert.Empty(t, id, name)
	}
	for _, sub := range []string{"runs", "drafts"} {
		state := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(state, sub, "x.json"), 0o755))
		id, err := NextID(state, "plan")
		assert.Error(t, err, sub)
		assert.Empty(t, id, sub)
	}
}

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		require.NoError(t, os.MkdirAll(p, 0o755))
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestRemoveCopy_RemovesTheCopyAndNothingElse(t *testing.T) {
	g := filepath.Join(t.TempDir(), "g")
	writeFile(t, filepath.Join(g, "HEAD"), "ref")
	writeFile(t, filepath.Join(g, "loom-flow", "p", "sub", "f"), "x")
	mkdirs(t, filepath.Join(g, "loom-flow", "q"))

	require.NoError(t, RemoveCopy(g, "p"))
	assert.False(t, exists(filepath.Join(g, "loom-flow", "p")))
	assert.True(t, exists(filepath.Join(g, "loom-flow", "q")))
	assert.True(t, exists(filepath.Join(g, "loom-flow")))
	assert.True(t, exists(filepath.Join(g, "HEAD")))
	assert.NoError(t, RemoveCopy(g, "p"))

	assert.NoError(t, RemoveCopy(filepath.Join(t.TempDir(), "nope"), "p"))
	bare := t.TempDir()
	assert.NoError(t, RemoveCopy(bare, "p"))
	assert.True(t, exists(bare))
}

func TestRemoveCopy_RefusesWhatIsNotTheCopy(t *testing.T) {
	tmp := t.TempDir()
	g := filepath.Join(tmp, "g")
	writeFile(t, filepath.Join(g, "HEAD"), "ref")
	writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
	writeFile(t, filepath.Join(tmp, "sentinel"), "x")

	for _, id := range []string{"", "..", ".hidden", "a/b", "../x"} {
		assert.Error(t, RemoveCopy(g, id), id)
	}
	assert.Error(t, RemoveCopy("rel/g", "p"))
	for _, p := range []string{filepath.Join(g, "HEAD"), filepath.Join(g, "loom-flow", "p", "f"), filepath.Join(tmp, "sentinel")} {
		assert.True(t, exists(p), p)
	}
}

func TestRemoveCopy_FollowsNoLinkOut(t *testing.T) {
	t.Run("loom-flow is a link out", func(t *testing.T) {
		tmp := t.TempDir()
		g := filepath.Join(tmp, "g")
		out := filepath.Join(tmp, "out")
		writeFile(t, filepath.Join(out, "p", "keep"), "x")
		mkdirs(t, g)
		require.NoError(t, os.Symlink(out, filepath.Join(g, "loom-flow")))
		assert.Error(t, RemoveCopy(g, "p"))
		assert.True(t, exists(filepath.Join(out, "p", "keep")))
	})
	t.Run("the copy is a link", func(t *testing.T) {
		tmp := t.TempDir()
		g := filepath.Join(tmp, "g")
		out := filepath.Join(tmp, "out")
		writeFile(t, filepath.Join(out, "keep"), "x")
		mkdirs(t, filepath.Join(g, "loom-flow"))
		require.NoError(t, os.Symlink(out, filepath.Join(g, "loom-flow", "p")))
		assert.NoError(t, RemoveCopy(g, "p"))
		assert.False(t, exists(filepath.Join(g, "loom-flow", "p")))
		assert.True(t, exists(filepath.Join(out, "keep")))
	})
	t.Run("the git dir is reached through a link", func(t *testing.T) {
		tmp := t.TempDir()
		g := filepath.Join(tmp, "g")
		writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
		link := filepath.Join(tmp, "gl")
		require.NoError(t, os.Symlink(g, link))
		assert.NoError(t, RemoveCopy(link, "p"))
		assert.False(t, exists(filepath.Join(g, "loom-flow", "p")))
	})
	t.Run("lnk/.. resolves as the kernel does", func(t *testing.T) {
		tmp := t.TempDir()
		g := filepath.Join(tmp, "a", "g")
		writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
		writeFile(t, filepath.Join(tmp, "loom-flow", "p", "decoy"), "x")
		mkdirs(t, filepath.Join(g, "inner"))
		require.NoError(t, os.Symlink(filepath.Join(g, "inner"), filepath.Join(tmp, "lnk")))
		assert.NoError(t, RemoveCopy(tmp+"/lnk/..", "p"))
		assert.False(t, exists(filepath.Join(g, "loom-flow", "p")))
		assert.True(t, exists(filepath.Join(tmp, "loom-flow", "p", "decoy")))
	})
	t.Run("loom-flow swapped for a link before the roots open", func(t *testing.T) {
		tmp := t.TempDir()
		g := filepath.Join(tmp, "g")
		out := filepath.Join(tmp, "out")
		writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
		writeFile(t, filepath.Join(out, "p", "keep"), "x")
		beforeCopyRemoval = func() {
			require.NoError(t, os.Rename(filepath.Join(g, "loom-flow"), filepath.Join(g, "loom-flow.old")))
			require.NoError(t, os.Symlink(out, filepath.Join(g, "loom-flow")))
		}
		t.Cleanup(func() { beforeCopyRemoval = nil })
		assert.Error(t, RemoveCopy(g, "p"))
		assert.True(t, exists(filepath.Join(out, "p", "keep")))
	})
	t.Run("loom-flow is a relative link inside the git dir", func(t *testing.T) {
		g := filepath.Join(t.TempDir(), "g")
		writeFile(t, filepath.Join(g, "objects", "p", "keep"), "x")
		require.NoError(t, os.Symlink("objects", filepath.Join(g, "loom-flow")))
		assert.Error(t, RemoveCopy(g, "p"))
		assert.True(t, exists(filepath.Join(g, "objects", "p", "keep")))
	})
	t.Run("loom-flow swapped for a relative in-root link before the roots open", func(t *testing.T) {
		g := filepath.Join(t.TempDir(), "g")
		writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
		writeFile(t, filepath.Join(g, "objects", "p", "keep"), "x")
		beforeCopyRemoval = func() {
			require.NoError(t, os.Rename(filepath.Join(g, "loom-flow"), filepath.Join(g, "loom-flow.old")))
			require.NoError(t, os.Symlink("objects", filepath.Join(g, "loom-flow")))
		}
		t.Cleanup(func() { beforeCopyRemoval = nil })
		assert.Error(t, RemoveCopy(g, "p"))
		assert.True(t, exists(filepath.Join(g, "objects", "p", "keep")))
	})
	t.Run("loom-flow swapped for a relative in-root link between the check and the open", func(t *testing.T) {
		g := filepath.Join(t.TempDir(), "g")
		writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
		writeFile(t, filepath.Join(g, "objects", "p", "keep"), "x")
		afterCopyChecked = func() {
			require.NoError(t, os.Rename(filepath.Join(g, "loom-flow"), filepath.Join(g, "loom-flow.old")))
			require.NoError(t, os.Symlink("objects", filepath.Join(g, "loom-flow")))
		}
		t.Cleanup(func() { afterCopyChecked = nil })
		assert.Error(t, RemoveCopy(g, "p"))
		assert.True(t, exists(filepath.Join(g, "objects", "p", "keep")))
	})
	t.Run("loom-flow swapped for a link after the copy is open", func(t *testing.T) {
		tmp := t.TempDir()
		g := filepath.Join(tmp, "g")
		out := filepath.Join(tmp, "out")
		writeFile(t, filepath.Join(g, "loom-flow", "p", "f"), "x")
		writeFile(t, filepath.Join(out, "p", "keep"), "x")
		afterCopyOpened = func() {
			require.NoError(t, os.Rename(filepath.Join(g, "loom-flow"), filepath.Join(g, "loom-flow.old")))
			require.NoError(t, os.Symlink(out, filepath.Join(g, "loom-flow")))
		}
		t.Cleanup(func() { afterCopyOpened = nil })
		assert.NoError(t, RemoveCopy(g, "p"))
		assert.False(t, exists(filepath.Join(g, "loom-flow.old", "p")))
		assert.True(t, exists(filepath.Join(out, "p", "keep")))
	})
}

func TestIsCopyDir(t *testing.T) {
	assert.True(t, IsCopyDir(CopyDir("/r/.git", "p1")))
	assert.False(t, IsCopyDir("/tmp/loom-flow-123/flow"))
}
