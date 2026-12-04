package memsync_test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aidan-bailey/loom/memsync"
)

func TestPush_SkipsWhatWeaverLastSent(t *testing.T) {
	f := newFixture(t)
	f.stub.SetFile(repoID, "a.md", "A")
	f.stub.SetFile(repoID, "sub/b.md", "B")
	require.NotEmpty(t, f.launch().Dir)
	time.Sleep(150 * time.Millisecond) // many polls, well past the settle time
	assert.Empty(t, f.requests("PUT file"), "the files the load wrote are echoes")
	assert.Empty(t, f.requests("DELETE file"))

	// A write that changes nothing is not pushed either.
	f.write("a.md", "A")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, f.requests("PUT file"))
}

func TestPush_RefusedIsWarnedOnceAndNotRetriedUntilChanged(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.stub.RefusePath(repoID, "a.md", "memory_content_invalid")
	warning := "memory sync: Weaver refused a.md (memory_content_invalid); it will be pushed again when it changes"

	f.write("a.md", "x")
	f.eventually(func() bool { return f.notices.count(warning) == 1 }, "warned")
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, f.puts("a.md"), 1, "not retried")
	assert.Equal(t, 1, f.notices.count(warning))

	f.write("a.md", "xy")
	f.eventually(func() bool { return len(f.puts("a.md")) == 2 }, "retried once changed")
	f.eventually(func() bool { return f.notices.count(warning) == 2 }, "the new content is warned once too")
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, f.puts("a.md"), 2)
}

func TestPush_InvalidUTF8IsRefusedLocallyAndWarnedOnce(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	warning := "memory sync: a.md is not valid UTF-8 and is not pushed; it will be pushed again when it changes"

	f.write("a.md", "bad \xff bytes")
	f.eventually(func() bool { return f.notices.count(warning) == 1 }, "warned")
	time.Sleep(100 * time.Millisecond)
	assert.Empty(t, f.puts("a.md"), "nothing mangled reaches Weaver")
	assert.Empty(t, f.stub.Files(repoID)["a.md"])
	assert.Equal(t, 1, f.notices.count(warning), "once per content")

	f.write("a.md", "fixed")
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "fixed" }, "pushed again once valid")
}

func TestPush_RefusedWithoutAKeyNamesTheStatus(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.tripper.setFail(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader("no")), Header: http.Header{}, Request: r}, nil
		}
		return nil, nil
	})
	f.write("a.md", "x")
	f.eventually(func() bool {
		return f.notices.count("memory sync: Weaver refused a.md (403); it will be pushed again when it changes") == 1
	}, "warned with the status")
}

func TestPush_UnauthorizedPausesUntilANewConnection(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	f.stub.SetUnauthorized(true)
	warning := "Weaver refused Loom's key; memory sync is paused until Weaver sends a new one"

	f.write("a.md", "A")
	f.eventually(func() bool { return f.notices.count(warning) == 1 }, "warned")
	n := len(f.stub.Requests())
	f.write("b.md", "B")
	require.NoError(t, f.s.Report(f.dir(), "b.md", memsync.Attribution{}))
	f.clock.advance(time.Hour)
	f.launch()
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, f.stub.Requests(), n, "paused: nothing is sent")
	assert.Equal(t, 1, f.notices.count(warning))

	f.stub.SetUnauthorized(false)
	f.s.SetConnection(f.conn())
	f.eventually(func() bool {
		files := f.stub.Files(repoID)
		return files["a.md"] == "A" && files["b.md"] == "B"
	}, "nothing was dropped: the poll finds both")
	assert.Equal(t, 1, f.notices.count(warning))
}

func TestPush_RepoGoneDropsTheMapping(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	dir := f.dir()
	f.stub.RemoveRepo(repoID)

	f.write("a.md", "A")
	warning := "memory sync: Weaver no longer has repository " + repoURL + "; its sessions launch unsynced"
	f.eventually(func() bool { return f.notices.count(warning) == 1 }, "warned")
	assert.Empty(t, f.pathIndex())
	assert.Equal(t, memsync.LaunchResult{}, f.s.Launch(f.req(0)))
	assert.ErrorIs(t, f.s.Report(dir, "a.md", memsync.Attribution{}), memsync.ErrNotManaged)
	assert.Equal(t, "A", f.read("a.md"), "the local copy stays")

	n := len(f.requests("PUT file"))
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, f.requests("PUT file"), n, "no longer polled")

	// It maps again once Weaver lists it again.
	f.stub.AddRepo(memsync.Repository{ID: repoID, URL: repoURL})
	f.clock.advance(time.Minute + time.Second)
	assert.Equal(t, dir, f.launch().Dir)
}

func TestPush_ABare404WhileStillListedKeepsTheMapping(t *testing.T) {
	f := newFixture(t)
	require.NotEmpty(t, f.launch().Dir)
	var proxied atomic.Int32
	f.tripper.setFail(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			proxied.Add(1)
			// A reverse proxy's 404: no JSON, no error_key.
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("<html>404</html>")), Header: http.Header{}, Request: r}, nil
		}
		return nil, nil
	})

	f.write("a.md", "A")
	f.eventually(func() bool { return proxied.Load() >= 1 && len(f.requests("GET repositories")) >= 2 }, "the list was asked")
	f.tripper.setFail(nil)
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "A" }, "retried as a transient failure")
	assert.Equal(t, repoID, f.pathIndex()[physical(t, f.repo)])
	assert.Empty(t, f.notices.all())
}

func TestPush_TransientBacksOff(t *testing.T) {
	const poll = 20 * time.Millisecond
	f := newFixture(t, withPoll(poll))
	require.NotEmpty(t, f.launch().Dir)
	f.stub.SetDown(true)

	f.write("a.md", "A")
	f.eventually(func() bool { return len(f.tripper.times(http.MethodPut, "a.md")) >= 5 }, "retried")
	times := f.tripper.times(http.MethodPut, "a.md")
	want := poll // the backoff starts at one poll interval and doubles
	for i := 1; i < 5; i++ {
		gap := times[i].Sub(times[i-1])
		assert.GreaterOrEqual(t, gap, want-time.Millisecond, "attempt %d: gap %v", i, gap)
		want *= 2
	}

	f.stub.SetDown(false)
	f.eventually(func() bool { return f.stub.Files(repoID)["a.md"] == "A" }, "pushed once Weaver answers")
	assert.Empty(t, f.notices.all(), "a transient failure is retried quietly")
}
