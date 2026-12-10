package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// feedWS is the one workspace the feed's unit fixtures serve.
const feedWS core.WorkspaceID = 7

// feedEnv is a feed on a layer with no client and no listener: the test's
// goroutine is the drain, handing apply the model's events by hand. The
// flusher runs every 10 ms.
type feedEnv struct {
	t     *testing.T
	f     *feed
	views map[core.InstanceID]core.InstanceView
	order []core.InstanceID
}

func newFeedEnv(t *testing.T, tokens ...string) *feedEnv {
	t.Helper()
	l := &Layer{done: make(chan struct{}), build: "build-1"}
	f := newFeed(l)
	l.feed = f
	f.mu.Lock()
	f.every = 10 * time.Millisecond
	f.mu.Unlock()
	t.Cleanup(f.close)
	e := &feedEnv{t: t, f: f, views: map[core.InstanceID]core.InstanceView{}}
	f.apply([]core.Event{core.WorkspacesChanged{Views: []core.WorkspaceView{{ID: feedWS, Name: "toy", Label: "toy"}}}})
	e.tokens(time.Unix(100, 0), tokens...)
	return e
}

// tokens publishes the integration tokens, each created at created.
func (e *feedEnv) tokens(created time.Time, names ...string) {
	var v core.ModelView
	for _, n := range names {
		v.Web.Integration.Tokens = append(v.Web.Integration.Tokens, core.IntegrationToken{Name: n, Created: created})
	}
	e.f.apply([]core.Event{core.ModelChanged{View: v}})
}

// put adds or replaces a session's view and publishes the workspace's views.
func (e *feedEnv) put(v core.InstanceView) {
	if _, ok := e.views[v.ID]; !ok {
		e.order = append(e.order, v.ID)
	}
	e.views[v.ID] = v
	e.publish()
}

// drop removes a session and publishes the workspace's views.
func (e *feedEnv) drop(id core.InstanceID) {
	delete(e.views, id)
	e.publish()
}

func (e *feedEnv) publish() {
	var views []core.InstanceView
	for _, id := range e.order {
		if v, ok := e.views[id]; ok {
			views = append(views, v)
		}
	}
	e.f.apply([]core.Event{core.ViewsChanged{WS: feedWS, Views: views}})
}

// owned is a running Claude session's view, created by the token by.
func owned(id core.InstanceID, title, by string) core.InstanceView {
	return core.InstanceView{ID: id, Title: title, Program: "claude", Status: session.Running, CreatedBy: by, Started: true}
}

// open subscribes token and reads its snapshot.
func (e *feedEnv) open(token string) (*feedSub, feedSnapshotJSON) {
	e.t.Helper()
	sub, err := e.f.subscribe(token)
	require.NoError(e.t, err)
	e.t.Cleanup(func() { e.f.release(sub) })
	f := feedNext(e.t, sub)
	require.Equal(e.t, "snapshot", f.event)
	var snap feedSnapshotJSON
	require.NoError(e.t, json.Unmarshal(f.data, &snap))
	return sub, snap
}

// feedNext is the next frame queued for sub.
func feedNext(t *testing.T, sub *feedSub) sseFrame {
	t.Helper()
	select {
	case f := <-sub.out:
		return f
	case <-sub.done:
		t.Fatal("the stream was ended")
	case <-time.After(streamWait):
		t.Fatal("no event within the wait")
	}
	return sseFrame{}
}

// feedExpect reads sub's next frame, requires its name and decodes it.
func feedExpect[T any](t *testing.T, sub *feedSub, event string) T {
	t.Helper()
	f := feedNext(t, sub)
	require.Equal(t, event, f.event, "data: %s", f.data)
	var v T
	require.NoError(t, json.Unmarshal(f.data, &v))
	return v
}

// feedNone requires that nothing is queued for sub, and it stays open, for d.
func feedNone(t *testing.T, sub *feedSub, d time.Duration) {
	t.Helper()
	select {
	case f := <-sub.out:
		t.Fatalf("unexpected %s event: %s", f.event, f.data)
	case <-sub.done:
		t.Fatal("the stream was ended")
	case <-time.After(d):
	}
}

func feedEnded(sub *feedSub) bool {
	select {
	case <-sub.done:
		return true
	case <-time.After(streamWait):
		return false
	}
}

func snapshotTitles(snap feedSnapshotJSON) []string {
	titles := []string{}
	for _, s := range snap.Sessions {
		titles = append(titles, s.Session.Title)
	}
	return titles
}

func TestFeed_StartsWithASnapshotOfTheTokensOwnSessions(t *testing.T) {
	e := newFeedEnv(t, "weaver", "other", "idle")
	e.put(owned(1, "mine", "weaver"))
	e.put(owned(2, "theirs", "other"))
	e.put(owned(3, "phones", ""))
	e.put(owned(4, "mine too", "weaver"))

	_, snap := e.open("weaver")
	assert.Equal(t, "build-1", snap.Build)
	assert.Equal(t, []string{"mine", "mine too"}, snapshotTitles(snap))
	assert.Equal(t, sessionStatus("Running"), snap.Sessions[0].Session.Status)
	assert.Equal(t, feedWS, snap.Sessions[0].Session.Workspace)

	_, snap = e.open("other")
	assert.Equal(t, []string{"theirs"}, snapshotTitles(snap))

	sub, err := e.f.subscribe("idle")
	require.NoError(t, err)
	t.Cleanup(func() { e.f.release(sub) })
	assert.JSONEq(t, `{"build":"build-1","sessions":[]}`, string(feedNext(t, sub).data), "an empty list, never null")
}

func TestFeed_AStateChangeIsASessionEventForItsOwnerOnly(t *testing.T) {
	e := newFeedEnv(t, "weaver", "other")
	e.put(owned(1, "mine", "weaver"))
	e.put(owned(2, "theirs", "other"))
	mine, _ := e.open("weaver")
	theirs, _ := e.open("other")

	v := owned(1, "mine", "weaver")
	v.Status = session.Prompting
	v.Asks = []core.AskView{{ID: "ask-1", Kind: "question", Opened: time.Unix(5, 0), Questions: []core.AskQuestion{{Question: "A or B?"}}}}
	e.put(v)

	got := feedExpect[feedSessionJSON](t, mine, "session")
	assert.Equal(t, core.InstanceID(1), got.Session.ID)
	assert.Equal(t, sessionStatus("Prompting"), got.Session.Status)
	require.Len(t, got.Session.Asks, 1)
	assert.Equal(t, "ask-1", got.Session.Asks[0].ID)
	feedNone(t, theirs, 100*time.Millisecond)

	v.Asks = nil
	e.put(v)
	got = feedExpect[feedSessionJSON](t, mine, "session")
	assert.Empty(t, got.Session.Asks, "a closed ask is a session event too")
	feedNone(t, theirs, 100*time.Millisecond)
}

func TestFeed_AnOpenedAskIsASessionEventWithinASecond(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.f.mu.Lock()
	e.f.every = publishEvery // the flusher's real interval
	e.f.mu.Unlock()
	v := owned(1, "mine", "weaver")
	e.put(v)
	sub, _ := e.open("weaver")

	at := time.Now()
	v.Asks = []core.AskView{{ID: "ask-1", Kind: "question", Opened: at}}
	e.put(v)
	got := feedExpect[feedSessionJSON](t, sub, "session")
	assert.Less(t, time.Since(at), time.Second)
	require.Len(t, got.Session.Asks, 1)
}

func TestFeed_ANewSessionIsASessionEventAndARemovedOneIsGone(t *testing.T) {
	e := newFeedEnv(t, "weaver", "other")
	e.put(owned(2, "theirs", "other"))
	mine, snap := e.open("weaver")
	theirs, _ := e.open("other")
	require.Empty(t, snap.Sessions)

	e.put(owned(1, "mine", "weaver"))
	assert.Equal(t, "mine", feedExpect[feedSessionJSON](t, mine, "session").Session.Title)

	e.drop(1)
	assert.Equal(t, core.InstanceID(1), feedExpect[feedGoneJSON](t, mine, "gone").Session)

	// A session whose creator changes is gone for the one and new for the other.
	e.put(owned(2, "theirs", "weaver"))
	assert.Equal(t, core.InstanceID(2), feedExpect[feedGoneJSON](t, theirs, "gone").Session)
	assert.Equal(t, core.InstanceID(2), feedExpect[feedSessionJSON](t, mine, "session").Session.ID)

	// A workspace that is no longer served takes its sessions with it.
	e.f.apply([]core.Event{core.WorkspacesChanged{}})
	assert.Equal(t, core.InstanceID(2), feedExpect[feedGoneJSON](t, mine, "gone").Session)
	feedNone(t, theirs, 100*time.Millisecond)
}

func TestFeed_AnUnchangedViewSendsNothing(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.put(owned(1, "mine", "weaver"))
	e.put(owned(3, "phones", ""))
	sub, _ := e.open("weaver")

	e.publish()
	p := owned(3, "phones", "")
	p.Status = session.Ready
	e.put(p)
	feedNone(t, sub, 150*time.Millisecond)
}

func TestFeed_AFifthStreamEndsTheTokensOldestAndSixteenAreTheMost(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e"}
	e := newFeedEnv(t, names...)
	first, _ := e.open("a")
	var rest []*feedSub
	for range maxFeedsPerToken - 1 {
		s, _ := e.open("a")
		rest = append(rest, s)
	}
	fifth, _ := e.open("a")
	assert.True(t, feedEnded(first), "the oldest of the token's streams ends")
	for _, s := range append(rest, fifth) {
		feedNone(t, s, 10*time.Millisecond)
	}

	for _, n := range names[1:4] {
		for range maxFeedsPerToken {
			e.open(n)
		}
	}
	_, err := e.f.subscribe("e")
	assert.ErrorIs(t, err, errStreamsFull)
}

func TestFeed_ARemovedTokenEndsItsStreamsWithNoBye(t *testing.T) {
	e := newFeedEnv(t, "weaver", "other")
	gone, _ := e.open("weaver")
	kept, _ := e.open("other")

	e.tokens(time.Unix(100, 0), "other")
	assert.True(t, feedEnded(gone))
	assert.False(t, gone.bye, "a removed token's stream just stops")
	feedNone(t, kept, 50*time.Millisecond)

	_, err := e.f.subscribe("weaver")
	assert.ErrorIs(t, err, errTokenUnknown)

	// The same name minted again is another token: the old streams end.
	e.tokens(time.Unix(200, 0), "other")
	assert.True(t, feedEnded(kept))
	_, err = e.f.subscribe("other")
	assert.NoError(t, err)
}

func TestFeed_AStreamThatCannotKeepUpIsEnded(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.put(owned(1, "mine", "weaver"))
	slow, err := e.f.subscribe("weaver") // its snapshot is never read
	require.NoError(t, err)
	t.Cleanup(func() { e.f.release(slow) })
	reader, _ := e.open("weaver")

	v := owned(1, "mine", "weaver")
	for i := range streamQueue + 1 {
		v.Title = strings.Repeat("x", i+1)
		e.put(v)
		feedExpect[feedSessionJSON](t, reader, "session")
	}
	assert.True(t, feedEnded(slow))
}

func TestFeed_TheLayersCloseSendsBye(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	sub, _ := e.open("weaver")

	e.f.close()
	assert.True(t, feedEnded(sub))
	assert.True(t, sub.bye)
	_, err := e.f.subscribe("weaver")
	assert.ErrorIs(t, err, errHubClosed)
}

func TestFeed_ServeWritesTheFramesAndByeAtTheClose(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.put(owned(1, "mine", "weaver"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.f.serve(w, r, "weaver")
	}))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "an integration caller has no cookie to renew")
	s := readFrames(t, resp)
	s.expect("snapshot")

	e.f.close()
	frames := s.ended()
	require.NotEmpty(t, frames)
	assert.Equal(t, "bye", frames[len(frames)-1].Event)

	head, err := http.Head(srv.URL)
	require.NoError(t, err)
	_ = head.Body.Close()
	assert.Equal(t, http.StatusMethodNotAllowed, head.StatusCode)
}

func TestIntegrationStream_NeedsABearerAndTakesGetOnly(t *testing.T) {
	env, addr, tokens := integrationEnv(t, []*session.Instance{ownedInstance(t, "mine", "weaver")}, "weaver")

	resp := integrationDo(t, addr, "", http.MethodGet, integrationStreamPath, "")
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	resp = integrationDo(t, addr, tokens["weaver"], http.MethodGet, integrationStreamPath, "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: "x"})
	})
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	resp = integrationDo(t, addr, tokens["weaver"], http.MethodHead, integrationStreamPath, "")
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	resp = integrationDo(t, addr, tokens["weaver"], http.MethodPost, integrationStreamPath, "{}")
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	// The phone's listener does not serve it, to a paired device either.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, integrationStreamPath, nil)
	req.AddCookie(env.cookie)
	env.layer.mux().ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestIntegrationStream_AStatusChangeArrivesWithinASecond(t *testing.T) {
	mine, theirs := ownedInstance(t, "mine", "weaver"), ownedInstance(t, "theirs", "other")
	env, addr, tokens := integrationEnv(t, []*session.Instance{mine, theirs, ownedInstance(t, "phones", "")}, "weaver", "other")

	open := func(name string) *streamReader {
		resp := integrationDo(t, addr, tokens[name], http.MethodGet, integrationStreamPath, "")
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return readFrames(t, resp)
	}
	var s *streamReader
	var snap feedSnapshotJSON
	// The feed may not have read the tokens the instant the listener serves.
	require.Eventually(t, func() bool {
		resp := integrationDo(t, addr, tokens["weaver"], http.MethodGet, integrationStreamPath, "")
		if resp.StatusCode != http.StatusOK {
			return false
		}
		s = readFrames(t, resp)
		snap = unframe[feedSnapshotJSON](t, s.expect("snapshot"))
		return len(snap.Sessions) == 1
	}, streamWait, 20*time.Millisecond)
	assert.Equal(t, []string{"mine"}, snapshotTitles(snap))
	other := open("other")
	assert.Equal(t, []string{"theirs"}, snapshotTitles(unframe[feedSnapshotJSON](t, other.expect("snapshot"))))

	at := time.Now()
	require.NoError(t, mine.TransitionTo(session.Prompting))
	require.NoError(t, env.connect(t).FlushForTest())
	f := s.expect("session")
	assert.Equal(t, sessionStatus("Prompting"), unframe[feedSessionJSON](t, f).Session.Status)
	assert.Less(t, f.At.Sub(at), time.Second, "a status change reaches the stream within a second")
	other.none(300 * time.Millisecond)
}

func TestIntegrationStreamEvents_NameThePayloadOfEveryEvent(t *testing.T) {
	var names []string
	types := map[string]reflect.Type{}
	for _, e := range integrationStreamEvents() {
		names = append(names, e.name)
		types[e.name] = e.data
	}
	assert.Equal(t, []string{"snapshot", "session", "turns", "gone", "ping", "bye"}, names)
	assert.Equal(t, reflect.TypeFor[feedSnapshotJSON](), types["snapshot"])
	assert.Equal(t, reflect.TypeFor[feedSessionJSON](), types["session"])
	assert.Equal(t, reflect.TypeFor[feedTurnsJSON](), types["turns"])
	assert.Equal(t, reflect.TypeFor[feedGoneJSON](), types["gone"])
	assert.Equal(t, reflect.TypeFor[struct{}](), types["ping"])
	assert.Equal(t, reflect.TypeFor[struct{}](), types["bye"])
}

const feedConv = "6f1e0c2a-2a4b-4c55-9d1e-0b6c2f3a4d5e"

// transcriptOf writes a transcript of size bytes and returns its path.
func transcriptOf(t *testing.T, conversation string, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), conversation+".jsonl")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o600))
	return path
}

// grow appends size bytes to the file at path.
func grow(t *testing.T, path string, size int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(strings.Repeat("y", size))
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// talking is owned with a conversation whose transcript is at path.
func talking(id core.InstanceID, title, by, conversation, path string) core.InstanceView {
	v := owned(id, title, by)
	v.Conversation, v.TranscriptPath = conversation, path
	return v
}

// watchFast makes the feed's watcher look every 10 ms.
func (e *feedEnv) watchFast() {
	e.f.mu.Lock()
	e.f.watchEvery = 10 * time.Millisecond
	e.f.mu.Unlock()
}

func TestFeed_TheSnapshotCarriesEachSessionsCursor(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	path := transcriptOf(t, feedConv, 120)
	e.put(talking(1, "talking", "weaver", feedConv, path))
	e.put(owned(2, "silent", "weaver"))
	e.put(talking(3, "unwritten", "weaver", feedConv, filepath.Join(t.TempDir(), "none.jsonl")))

	_, snap := e.open("weaver")
	require.Len(t, snap.Sessions, 3)
	assert.Equal(t, &feedCursorJSON{Conversation: feedConv, End: 120}, snap.Sessions[0].Turns)
	assert.Nil(t, snap.Sessions[1].Turns, "a session with no transcript has no cursor")
	assert.Nil(t, snap.Sessions[2].Turns, "nor one whose transcript is not written yet")
	assert.NotContains(t, string(mustJSON(t, snap)), path, "the path never leaves the daemon")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

func TestFeed_AnAppendedRecordIsATurnsEventWithinASecond(t *testing.T) {
	e := newFeedEnv(t, "weaver", "other") // the watcher's real interval
	path := transcriptOf(t, feedConv, 120)
	e.put(talking(1, "talking", "weaver", feedConv, path))
	sub, _ := e.open("weaver")
	other, _ := e.open("other")

	at := time.Now()
	grow(t, path, 30)
	got := feedExpect[feedTurnsJSON](t, sub, "turns")
	assert.Less(t, time.Since(at), time.Second, "a new record reaches the stream within a second")
	assert.Equal(t, feedTurnsJSON{Session: 1, Conversation: feedConv, End: 150}, got)
	feedNone(t, other, 300*time.Millisecond)
	feedNone(t, sub, 300*time.Millisecond)
}

func TestFeed_ANewConversationIsATurnsEvent(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.watchFast()
	e.put(talking(1, "talking", "weaver", feedConv, transcriptOf(t, feedConv, 120)))
	sub, _ := e.open("weaver")

	const next = "11111111-2222-4333-8444-555555555555"
	e.put(talking(1, "talking", "weaver", next, transcriptOf(t, next, 40)))
	assert.Equal(t, feedTurnsJSON{Session: 1, Conversation: next, End: 40}, feedExpect[feedTurnsJSON](t, sub, "turns"))
}

func TestFeed_AMissingTranscriptSendsNothingAndDoesNotEndTheStream(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.watchFast()
	path := transcriptOf(t, feedConv, 120)
	e.put(talking(1, "talking", "weaver", feedConv, path))
	sub, _ := e.open("weaver")

	require.NoError(t, os.Remove(path))
	feedNone(t, sub, 150*time.Millisecond)

	require.NoError(t, os.WriteFile(path, []byte("back"), 0o600))
	assert.Equal(t, int64(4), feedExpect[feedTurnsJSON](t, sub, "turns").End, "a transcript that is back, shorter, is told as it is")
}

func TestFeed_NothingIsStattedWhileNoStreamIsOpen(t *testing.T) {
	e := newFeedEnv(t, "weaver", "other")
	mine, theirs := transcriptOf(t, feedConv, 10), transcriptOf(t, feedConv, 20)
	var mu sync.Mutex
	seen := map[string]int{}
	e.f.mu.Lock()
	e.f.watchEvery = 5 * time.Millisecond
	e.f.stat = func(path string) (int64, error) {
		mu.Lock()
		defer mu.Unlock()
		seen[path]++
		return 10, nil
	}
	e.f.mu.Unlock()
	e.put(talking(1, "mine", "weaver", feedConv, mine))
	e.put(talking(2, "theirs", "other", feedConv, theirs))

	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	assert.Empty(t, seen, "no stream is open")
	mu.Unlock()

	e.open("weaver")
	waitUntil(t, "the watcher never looked at the open stream's session", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return seen[mine] > 2
	})
	mu.Lock()
	assert.Zero(t, seen[theirs], "another token's session is not watched")
	mu.Unlock()
}

func TestFeed_AReconnectsSnapshotShowsWhatChangedMeanwhile(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.watchFast()
	path := transcriptOf(t, feedConv, 120)
	v := talking(1, "talking", "weaver", feedConv, path)
	e.put(v)
	sub, err := e.f.subscribe("weaver")
	require.NoError(t, err)
	first := feedExpect[feedSnapshotJSON](t, sub, "snapshot")
	require.Equal(t, int64(120), first.Sessions[0].Turns.End)
	e.f.release(sub)

	v.Status = session.Ready
	e.put(v)
	grow(t, path, 80)
	// With no stream open, the watcher's next look forgets the old cursor.
	waitUntil(t, "the watcher never forgot the closed stream's cursor", func() bool {
		e.f.mu.Lock()
		defer e.f.mu.Unlock()
		_, held := e.f.ends[1]
		return !held
	})

	_, snap := e.open("weaver")
	require.Len(t, snap.Sessions, 1)
	assert.Equal(t, sessionStatus("Ready"), snap.Sessions[0].Session.Status)
	assert.Equal(t, &feedCursorJSON{Conversation: feedConv, End: 200}, snap.Sessions[0].Turns)
}

func TestFeed_AStreamOpenedDuringATickMissesNoGrowth(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	path := transcriptOf(t, feedConv, 100)
	e.put(talking(1, "talking", "weaver", feedConv, path))
	first, _ := e.open("weaver")

	// The watcher's next look reads the size, then is held before it reports.
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.f.mu.Lock()
	e.f.watchEvery = 5 * time.Millisecond
	e.f.stat = func(p string) (int64, error) {
		fi, err := os.Stat(p)
		once.Do(func() {
			close(held)
			<-release
		})
		if err != nil {
			return 0, err
		}
		return fi.Size(), nil
	}
	e.f.mu.Unlock()
	<-held
	grow(t, path, 100)
	second, snap := e.open("weaver")
	close(release)

	end := snap.Sessions[0].Turns.End
	for end != 200 {
		end = feedExpect[feedTurnsJSON](t, second, "turns").End
	}
	for end = 0; end != 200; {
		end = feedExpect[feedTurnsJSON](t, first, "turns").End
	}
}

// watchNever parks the feed's watcher for the test's life.
func (e *feedEnv) watchNever() {
	e.f.mu.Lock()
	e.f.watchEvery = time.Hour
	e.f.mu.Unlock()
}

func TestFeed_ACursorASecondStreamSeedsIsToldToTheFirst(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.watchNever()
	first, _ := e.open("weaver")
	// The session names a transcript that is already written (a resume), and
	// a second stream opens before the watcher has looked at it.
	e.put(talking(1, "resumed", "weaver", feedConv, transcriptOf(t, feedConv, 120)))
	require.Nil(t, feedExpect[feedSessionJSON](t, first, "session").Turns)

	second, snap := e.open("weaver")
	require.Equal(t, &feedCursorJSON{Conversation: feedConv, End: 120}, snap.Sessions[0].Turns)
	assert.Equal(t, feedTurnsJSON{Session: 1, Conversation: feedConv, End: 120}, feedExpect[feedTurnsJSON](t, first, "turns"),
		"the stream already open hears the cursor the new one starts from")
	feedNone(t, second, 50*time.Millisecond)
}

func TestFeed_ASecondStreamStartsFromTheCursorTheFirstWasTold(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.watchNever()
	path := transcriptOf(t, feedConv, 100)
	e.put(talking(1, "talking", "weaver", feedConv, path))
	first, _ := e.open("weaver")

	grow(t, path, 100)
	second, snap := e.open("weaver")
	assert.Equal(t, int64(100), snap.Sessions[0].Turns.End, "not a fresh stat the first stream would never hear of")
	feedNone(t, first, 50*time.Millisecond)

	e.f.look()
	assert.Equal(t, int64(200), feedExpect[feedTurnsJSON](t, first, "turns").End)
	assert.Equal(t, int64(200), feedExpect[feedTurnsJSON](t, second, "turns").End)
}

func TestIntegrationStreamEvents_EveryFrameTheFeedSendsIsInTheTable(t *testing.T) {
	e := newFeedEnv(t, "weaver")
	e.watchFast()
	e.f.mu.Lock()
	e.f.ping = 30 * time.Millisecond
	e.f.mu.Unlock()
	path := transcriptOf(t, feedConv, 10)
	e.put(talking(1, "talking", "weaver", feedConv, path))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { e.f.serve(w, r, "weaver") }))
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	s := readFrames(t, resp)

	table := map[string]reflect.Type{}
	for _, ev := range integrationStreamEvents() {
		table[ev.name] = ev.data
	}
	seen := map[string]bool{}
	check := func(f streamFrame) {
		t.Helper()
		typ, ok := table[f.Event]
		if !assert.True(t, ok, "the feed sent %q, which integrationStreamEvents() does not name", f.Event) {
			return
		}
		dec := json.NewDecoder(strings.NewReader(string(f.Data)))
		dec.DisallowUnknownFields()
		assert.NoError(t, dec.Decode(reflect.New(typ).Interface()), "%s: its data does not fit %s: %s", f.Event, typ, f.Data)
		seen[f.Event] = true
	}
	check(s.next())
	v := talking(1, "talking", "weaver", feedConv, path)
	v.Status = session.Ready
	e.put(v)
	grow(t, path, 5)
	e.put(owned(2, "brief", "weaver"))
	time.Sleep(60 * time.Millisecond) // a flush tells of it before it goes
	e.drop(2)
	for _, ev := range integrationStreamEvents() {
		for ev.name != "bye" && !seen[ev.name] {
			check(s.next())
		}
	}
	e.f.close()
	for _, f := range s.ended() {
		check(f)
	}
	for _, ev := range integrationStreamEvents() {
		assert.True(t, seen[ev.name], "the table names %q, which the feed never sent", ev.name)
	}
}
