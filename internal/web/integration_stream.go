package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
)

// The integration stream: GET /api/v1/integration/stream, on the integration
// listener only, tells an integration token about the sessions it created.
// The first event is a snapshot and nothing is replayed: every event carries
// a session's whole state or an absolute offset, so a caller that reconnects
// compares the snapshot with what it holds.

const (
	integrationStreamPath = "/api/v1/integration/stream"

	// The integration stream's bounds, counted apart from the device stream's.
	maxFeedsPerToken = 4
	maxFeeds         = 16
)

// errTokenUnknown refuses a stream whose token the feed has not read yet: the
// host answered for it an instant before, so the caller retries.
var errTokenUnknown = errors.New("loom has not read this token's record yet; try again")

var _ sink = (*feed)(nil)

// feedCursorJSON says where a session's transcript ends: the conversation
// Claude writes and the file's size in bytes. A caller whose copy ends
// elsewhere reads GET …/turns again.
type feedCursorJSON struct {
	Conversation string `json:"conversation"`
	End          int64  `json:"end"`
}

// feedSessionJSON is one session of the token's: its state as GET
// …/sessions/{id} answers it, and its transcript's cursor, null for a session
// with no transcript yet.
type feedSessionJSON struct {
	Session sessionJSON     `json:"session"`
	Turns   *feedCursorJSON `json:"turns"`
}

// feedSnapshotJSON opens every integration stream: every session the token
// created, an empty list for none.
type feedSnapshotJSON struct {
	Build    string            `json:"build"`
	Sessions []feedSessionJSON `json:"sessions"`
}

// feedGoneJSON names a session of the token's that is no longer there.
type feedGoneJSON struct {
	Session core.InstanceID `json:"session"`
}

// feedTurnsJSON says a session's transcript grew, or that its conversation is
// another one.
type feedTurnsJSON struct {
	Session      core.InstanceID `json:"session"`
	Conversation string          `json:"conversation"`
	End          int64           `json:"end"`
}

// integrationStreamEvents is the integration stream's events table, which the
// generator reads beside streamEvents: every event the feed sends, with its
// payload's type. ping and bye carry {}.
func integrationStreamEvents() []streamEvent {
	return []streamEvent{
		{"snapshot", reflect.TypeFor[feedSnapshotJSON]()},
		{"session", reflect.TypeFor[feedSessionJSON]()},
		{"turns", reflect.TypeFor[feedTurnsJSON]()},
		{"gone", reflect.TypeFor[feedGoneJSON]()},
		{"ping", reflect.TypeFor[struct{}]()},
		{"bye", reflect.TypeFor[struct{}]()},
	}
}

// feedSub is one open integration stream. The feed's mutex guards nothing of
// it: every field is set before the stream is shared, or is a channel, but
// bye, which is set before done closes.
type feedSub struct {
	token   string
	created time.Time // the token's, as the stream began with it
	seq     uint64    // connection order: the lowest is the token's oldest
	ping    time.Duration
	out     chan sseFrame
	done    chan struct{}
	once    sync.Once
	bye     bool
}

func (s *feedSub) end() { s.once.Do(func() { close(s.done) }) }

// feedOwner is what the feed keeps of an owned session beside its state: the
// token that created it.
type feedOwner struct {
	token string
}

// feedSent is a session as the streams were last told of it.
type feedSent struct {
	token   string
	session sessionJSON
}

// feed is the integration stream's part and its sink. It keeps a projection
// of its own, each session's creator and the tokens from the events the drain
// hands it, and fans a token's sessions out to that token's streams. apply
// never blocks and does no I/O; each stream's handler goroutine writes to its
// own connection.
type feed struct {
	l  *Layer
	lg *slog.Logger

	mu      sync.Mutex
	closed  bool
	subs    map[*feedSub]struct{}
	counter uint64
	fleet   *projection
	// owners are the sessions an integration token created, by workspace.
	owners map[core.WorkspaceID]map[core.InstanceID]feedOwner
	// sent is what the streams were last told, so a flush sends only what
	// differs from it.
	sent map[core.InstanceID]feedSent
	// tokens are the published tokens with their minting times; known says a
	// published list has been read.
	tokens map[string]time.Time
	known  bool
	// ping and every are the knobs the tests turn, read under mu.
	ping  time.Duration
	every time.Duration

	wake     chan struct{}
	stop     chan struct{}
	exited   chan struct{}
	handlers sync.WaitGroup
}

// newFeed builds the feed and starts its flusher.
func newFeed(l *Layer) *feed {
	f := &feed{
		l:      l,
		lg:     log.For("web", "part", "integration_stream"),
		subs:   map[*feedSub]struct{}{},
		fleet:  newProjection(),
		owners: map[core.WorkspaceID]map[core.InstanceID]feedOwner{},
		sent:   map[core.InstanceID]feedSent{},
		tokens: map[string]time.Time{},
		ping:   pingEvery,
		every:  publishEvery,
		wake:   make(chan struct{}, 1),
		stop:   make(chan struct{}),
		exited: make(chan struct{}),
	}
	go f.run()
	return f
}

// apply takes the events one Sync returned: the workspaces, their sessions
// and the queue wake the flusher, and a published token list ends the streams
// of a token that is gone or was minted again.
func (f *feed) apply(evs []core.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	moved := false
	for _, ev := range evs {
		switch ev := ev.(type) {
		case core.WorkspacesChanged:
			f.fleet.setWorkspaces(ev.Views)
			for ws := range f.owners {
				if _, ok := f.fleet.sessions[ws]; !ok {
					delete(f.owners, ws)
				}
			}
			moved = true
		case core.ViewsChanged:
			if !f.fleet.setViews(ev.WS, ev.Views) {
				continue
			}
			owners := map[core.InstanceID]feedOwner{}
			for _, v := range ev.Views {
				if v.CreatedBy != "" && !v.IsWorkspaceTerminal {
					owners[v.ID] = feedOwner{token: v.CreatedBy}
				}
			}
			f.owners[ev.WS] = owners
			moved = true
		case core.QueueChanged:
			if f.fleet.setQueue(ev.View) {
				moved = true
			}
		case core.ModelChanged:
			f.applyTokensLocked(ev.View.Web.Integration.Tokens)
		}
	}
	if moved {
		select {
		case f.wake <- struct{}{}:
		default:
		}
	}
}

// applyTokensLocked takes the published tokens. A stream whose token is gone,
// or is there with another minting time (removed, then added again under the
// same name), is ended with no bye: its caller reconnects and is refused.
func (f *feed) applyTokensLocked(tokens []core.IntegrationToken) {
	known := make(map[string]time.Time, len(tokens))
	for _, t := range tokens {
		known[t.Name] = t.Created
	}
	f.tokens, f.known = known, true
	for sub := range f.subs {
		if created, ok := known[sub.token]; !ok || !created.Equal(sub.created) {
			f.dropLocked(sub)
		}
	}
}

// ownedLocked is every session an integration token created, as the
// projection holds it now, with its owner.
func (f *feed) ownedLocked() map[core.InstanceID]feedSent {
	out := map[core.InstanceID]feedSent{}
	for ws, owners := range f.owners {
		for _, s := range f.fleet.sessions[ws] {
			if o, ok := owners[s.ID]; ok {
				out[s.ID] = feedSent{token: o.token, session: s}
			}
		}
	}
	return out
}

// sessionLocked is a session as the stream carries it.
func (f *feed) sessionLocked(s sessionJSON) feedSessionJSON {
	return feedSessionJSON{Session: s}
}

// flush tells each token's streams of its sessions that differ from what they
// were last told: a new or changed one is a session event, and one that is
// gone, or is now another token's, a gone event.
func (f *feed) flush() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	f.flushLocked()
}

func (f *feed) flushLocked() {
	cur := f.ownedLocked()
	for id, was := range f.sent {
		if now, ok := cur[id]; !ok || now.token != was.token {
			delete(f.sent, id)
			f.sendLocked(was.token, "gone", feedGoneJSON{Session: id})
		}
	}
	for id, now := range cur {
		if was, ok := f.sent[id]; ok && reflect.DeepEqual(was.session, now.session) {
			continue
		}
		f.sent[id] = now
		f.sendLocked(now.token, "session", f.sessionLocked(now.session))
	}
}

// sendLocked queues an event for the open streams of one token, and ends a
// stream that is full.
func (f *feed) sendLocked(token, event string, data any) {
	var frame sseFrame
	encoded := false
	for sub := range f.subs {
		if sub.token != token {
			continue
		}
		if !encoded {
			fr, err := frameOf(event, data)
			if err != nil {
				f.lg.Error("web.integration_stream_encode_failed", "event", event, "err", err)
				return
			}
			frame, encoded = fr, true
		}
		select {
		case sub.out <- frame:
		default:
			f.lg.Warn("web.integration_stream_lagging", "token", sub.token)
			f.dropLocked(sub)
		}
	}
}

// dropLocked takes a stream out of the set and ends it.
func (f *feed) dropLocked(sub *feedSub) {
	delete(f.subs, sub)
	sub.end()
}

// run is the flusher: each wake waits one publishEvery, then flushes. A panic
// stops the whole layer (recoverPanic, deferred first, runs last, after
// exited is closed, so the stop it starts never waits on this goroutine).
func (f *feed) run() {
	defer f.l.recoverPanic("integration stream")
	defer close(f.exited)
	for {
		select {
		case <-f.wake:
		case <-f.stop:
			return
		}
		f.mu.Lock()
		every := f.every
		f.mu.Unlock()
		t := time.NewTimer(every)
		select {
		case <-t.C:
		case <-f.stop:
			t.Stop()
			return
		}
		f.flush()
	}
}

// subscribe adds a stream for token, ending the token's oldest first when it
// already has maxFeedsPerToken, and queues the snapshot as its first event.
// It refuses with errHubClosed once the feed is closed, with errTokenUnknown
// when the published tokens the feed has read do not name the token, and with
// errStreamsFull when maxFeeds streams are open. On success the caller must
// call release.
func (f *feed) subscribe(token string) (*feedSub, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, errHubClosed
	}
	created, ok := f.tokens[token]
	if !ok {
		return nil, errTokenUnknown
	}
	mine := 0
	var oldest *feedSub
	for s := range f.subs {
		if s.token != token {
			continue
		}
		mine++
		if oldest == nil || s.seq < oldest.seq {
			oldest = s
		}
	}
	if mine >= maxFeedsPerToken {
		f.dropLocked(oldest)
	}
	if len(f.subs) >= maxFeeds {
		return nil, errStreamsFull
	}
	// The streams already open hear what the projection holds first, so the
	// snapshot is exactly what every stream has been told: the next flush
	// sends this one only what changes after it.
	f.flushLocked()
	snap, err := frameOf("snapshot", f.snapshotLocked(token))
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	f.counter++
	sub := &feedSub{
		token:   token,
		created: created,
		seq:     f.counter,
		ping:    f.ping,
		out:     make(chan sseFrame, streamQueue),
		done:    make(chan struct{}),
	}
	sub.out <- snap
	f.subs[sub] = struct{}{}
	f.handlers.Add(1)
	return sub, nil
}

// snapshotLocked is every session token created, in the projection's order:
// the workspaces as the model serves them, each one's sessions as listed.
func (f *feed) snapshotLocked(token string) feedSnapshotJSON {
	snap := feedSnapshotJSON{Build: f.l.build, Sessions: []feedSessionJSON{}}
	for _, w := range f.fleet.serveOrder {
		owners := f.owners[w.ID]
		for _, s := range f.fleet.sessions[w.ID] {
			if o, ok := owners[s.ID]; ok && o.token == token {
				snap.Sessions = append(snap.Sessions, f.sessionLocked(s))
			}
		}
	}
	return snap
}

// release takes a stream out of the set when its handler returns.
func (f *feed) release(sub *feedSub) {
	f.mu.Lock()
	delete(f.subs, sub)
	f.mu.Unlock()
	sub.end()
	f.handlers.Done()
}

// close sends bye on every stream and ends them, refuses new ones, stops the
// flusher, and waits up to byeGrace for the handlers to write the bye. A nil
// feed, and one already closed, do nothing.
func (f *feed) close() {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	for sub := range f.subs {
		sub.bye = true
		f.dropLocked(sub)
	}
	close(f.stop)
	f.mu.Unlock()

	finished := make(chan struct{})
	go func() {
		defer f.l.recoverPanic("integration stream")
		defer close(finished)
		<-f.exited
		f.handlers.Wait()
	}()
	select {
	case <-finished:
	case <-time.After(byeGrace):
		f.lg.Warn("web.integration_stream_close_grace")
	}
}

// serve writes token's stream until the caller leaves, the feed ends it, or a
// write fails, and answers 503 when the limits refuse it.
func (f *feed) serve(w http.ResponseWriter, r *http.Request, token string) {
	// The mux routes HEAD to a GET pattern; a HEAD must not hold a stream slot.
	if r.Method == http.MethodHead {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	sub, err := f.subscribe(token)
	if err != nil {
		if !errors.Is(err, errStreamsFull) && !errors.Is(err, errHubClosed) && !errors.Is(err, errTokenUnknown) {
			f.lg.Error("web.integration_stream_start_failed", "token", token, "err", err)
			err = errors.New("could not start the stream")
		}
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	defer f.release(sub)
	f.lg.Info("web.integration_stream_open", "token", token)
	defer f.lg.Info("web.integration_stream_closed", "token", token)
	serveFrames(w, r, sub.out, sub.done, func() bool { return sub.bye }, sub.ping)
}

// serveIntegrationStream is the integration listener's stream route, behind
// integrationAuthed: device is an integration caller's key.
func (l *Layer) serveIntegrationStream(w http.ResponseWriter, r *http.Request, device string) {
	token, ok := callerToken(device)
	if !ok || l.feed == nil {
		writeError(w, http.StatusServiceUnavailable, errHubClosed.Error())
		return
	}
	l.feed.serve(w, r, token)
}
