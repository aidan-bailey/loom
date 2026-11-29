package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestWorkerSet is a part on a layer that has a listener's origin rule and
// no client, so the model is never asked for anything. Its grace is short.
func newTestWorkerSet(t *testing.T) *workerSet {
	t.Helper()
	l := &Layer{}
	rule := originSet{{scheme: "http", host: "loom.test"}}
	l.rule.Store(&rule)
	set := newWorkerSet(l)
	set.grace = 100 * time.Millisecond
	return set
}

// count is how many workers hold a slot now.
func (w *workerSet) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.slots)
}

// isClosed reports whether the part has been closed.
func (w *workerSet) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

// workerEndedWith is the ending the slot was given, and whether it was given one.
func workerEndedWith(s *workerSlot) (termEnd, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ending, s.ended
}

// install makes the part ask m for its three requests, as the model would
// answer them: the request records itself, and ask returns the frames it
// answered with.
func (m *connModel) install(s *workerSet) {
	s.connected = func(worker string, conn uint64, h wire.Hello, _ core.ReqID) {
		frames, err := m.connected(worker, conn, h)
		m.stash(frames, err)
	}
	s.report = func(_ string, conn uint64, f wire.Frame, _ core.ReqID) {
		m.mu.Lock()
		m.reportConns = append(m.reportConns, conn)
		m.mu.Unlock()
		frames, err := m.reported(f)
		m.stash(frames, err)
	}
	s.disconnected = m.left
	s.ask = func(_ context.Context, _ string, send func(req core.ReqID)) (core.Reply, error) {
		send(1)
		m.mu.Lock()
		defer m.mu.Unlock()
		return core.Reply{Req: 1, WorkerFrames: m.last}, m.lastErr
	}
}

func (m *connModel) stash(frames []wire.Frame, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last, m.lastErr = frames, err
}

func TestWorkerSet_ReserveCountsOneSlotPerWorkerUpToTheCap(t *testing.T) {
	set := newTestWorkerSet(t)
	var slots []*workerSlot
	for i := range core.MaxWorkers {
		s, err := set.reserve("w-" + string(rune('a'+i)))
		require.NoError(t, err)
		assert.Equal(t, uint64(i+1), s.serial, "each connection takes the next serial")
		slots = append(slots, s)
	}
	assert.Equal(t, core.MaxWorkers, set.count())

	_, err := set.reserve("w-new")
	assert.Equal(t, errWorkersFull, err, "a worker past the cap is refused")
	status, msg := errStatus(err)
	assert.Equal(t, 429, status)
	assert.Equal(t, "too many connected workers", msg)

	again, err := set.reserve("w-a")
	require.NoError(t, err, "a worker that holds a slot replaces it, even at the cap")
	assert.Equal(t, uint64(core.MaxWorkers+1), again.serial, "its new connection has a serial of its own")
	assert.Equal(t, core.MaxWorkers, set.count(), "a replacement is not one more connection")
	end, ended := workerEndedWith(slots[0])
	assert.True(t, ended)
	assert.Equal(t, workerEndReplaced, end, "the older connection ends as replaced")
	for _, s := range slots[1:] {
		_, ended := workerEndedWith(s)
		assert.False(t, ended, "another worker's connection stays")
	}

	set.release(again)
	assert.Equal(t, core.MaxWorkers-1, set.count(), "a released slot frees its place")
	_, err = set.reserve("w-new")
	assert.NoError(t, err)
}

func TestWorkerSet_ReleasingAReplacedSlotLeavesItsSuccessorInPlace(t *testing.T) {
	set := newTestWorkerSet(t)
	first, err := set.reserve("w-1")
	require.NoError(t, err)
	second, err := set.reserve("w-1")
	require.NoError(t, err)

	set.release(first)
	assert.Equal(t, 1, set.count(), "the replaced connection's release does not remove its successor")
	set.release(first) // a second release changes nothing
	set.release(second)
	assert.Equal(t, 0, set.count())

	done := make(chan struct{})
	go func() {
		set.handlers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a released slot was never given back to the handlers' count")
	}
}

func TestWorkerSet_ReserveRefusesWithoutAListenerAndOnceClosed(t *testing.T) {
	set := newTestWorkerSet(t)
	set.l.rule.Store(nil)
	_, err := set.reserve("w-1")
	assert.Equal(t, errWorkersStopping, err, "with no listener no connection is counted")
	status, msg := errStatus(err)
	assert.Equal(t, 503, status)
	assert.Equal(t, "loom is stopping", msg)

	rule := originSet{{scheme: "http", host: "loom.test"}}
	set.l.rule.Store(&rule)
	_, err = set.reserve("w-1")
	require.NoError(t, err, "with a listener it is")

	set.close()
	assert.True(t, set.isClosed())
	_, err = set.reserve("w-2")
	assert.Equal(t, errWorkersStopping, err, "a closed part counts nothing")
}

func TestWorkerSet_AnOrderGoesToItsWorkersConnectionAndNowhereElse(t *testing.T) {
	set := newTestWorkerSet(t)
	conns := map[string]*workerConn{}
	for _, name := range []string{"w-1", "w-2"} {
		slot, err := set.reserve(name)
		require.NoError(t, err)
		c := newWorkerConn(nil, nil, name, slot.serial, func(string) {}, set.lg)
		slot.attach(c)
		conns[name] = c
	}
	_, err := set.reserve("w-3") // a slot whose connection has not attached yet
	require.NoError(t, err)

	set.apply([]core.Event{
		core.ModelChanged{},
		core.WorkerOrder{Worker: "w-1", Frame: workerCancel(7, 1)},
		core.WorkerOrder{Worker: "w-3", Frame: workerCancel(8, 1)},
		core.WorkerOrder{Worker: "w-9", Frame: workerCancel(9, 1)},
	})

	want, err := wire.Encode(workerCancel(7, 1))
	require.NoError(t, err)
	require.Len(t, conns["w-1"].orders, 1)
	assert.Equal(t, want, <-conns["w-1"].orders, "the order goes to its worker's connection, encoded")
	assert.Empty(t, conns["w-2"].orders, "another worker's connection gets nothing")
}

func TestWorkerSet_AnEndingGivenBeforeTheConnectionAttachesIsHandedToIt(t *testing.T) {
	set := newTestWorkerSet(t)
	slot, err := set.reserve("w-1")
	require.NoError(t, err)

	set.endAll(workerEndStopping)
	slot.end(workerEndReplaced)

	end, ended := workerEndedWith(slot)
	assert.True(t, ended)
	assert.Equal(t, workerEndStopping, end, "the first ending wins")
	c := newWorkerConn(nil, nil, "w-1", slot.serial, func(string) {}, set.lg)
	slot.attach(c)
	assert.True(t, c.stopped(), "a connection that attaches after its ending ends at once")
	assert.Equal(t, workerEndStopping, c.ending)
}

func TestWorkerSet_CloseEndsEverySlotAndWaitsForTheirHandlers(t *testing.T) {
	set := newTestWorkerSet(t)
	set.grace = 5 * time.Second
	slot, err := set.reserve("w-1")
	require.NoError(t, err)
	closed := make(chan struct{})
	go func() {
		set.close()
		close(closed)
	}()

	select {
	case <-closed:
		t.Fatal("close returned while a handler still held its slot")
	case <-time.After(200 * time.Millisecond):
	}
	end, ended := workerEndedWith(slot)
	assert.True(t, ended)
	assert.Equal(t, workerEndStopping, end)

	set.release(slot)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not return once the handler had")
	}
}

func TestWorkerSet_CloseGivesUpOnAHandlerThatNeverReturnsAndIsSafeOnNil(t *testing.T) {
	set := newTestWorkerSet(t) // grace 100ms
	_, err := set.reserve("w-1")
	require.NoError(t, err)
	start := time.Now()

	set.close()
	set.close() // twice

	assert.Less(t, time.Since(start), 3*time.Second, "close waits only the grace")
	var none *workerSet
	none.close()
	none.endAll(workerEndStopping)
}

func TestWorkerSet_AStoreLeftAloneDoesNotRevokeAConnection(t *testing.T) {
	set := newTestWorkerSet(t)
	var err error
	set.lookup = func([32]byte) (string, bool, error) { return "", false, err }
	slot, rerr := set.reserve("w-1")
	require.NoError(t, rerr)
	c := set.newConn(slot, deviceTokenHash(5), nil, nil)

	assert.True(t, c.revoked(), "a store that names nobody revokes it")
	err = core.ErrRemoteLeftAlone
	assert.False(t, c.revoked(), "one that could not be read revokes nothing")
}

func TestWorkerSet_NewConnAsksTheModelAsItsWorkerAndSerial(t *testing.T) {
	set := newTestWorkerSet(t)
	m := &connModel{
		welcome: []wire.Frame{workerWelcome()},
		answer:  func(wire.Frame) []wire.Frame { return []wire.Frame{workerAck(7, 1, 5)} },
	}
	m.install(set)
	held := map[[32]byte]string{deviceTokenHash(5): "w-1"}
	set.lookup = func(h [32]byte) (string, bool, error) {
		worker, ok := held[h]
		return worker, ok, nil
	}
	set.frameMax, set.helloWait, set.pingEvery, set.pongWait = 100, 3*time.Second, 7*time.Millisecond, 9*time.Millisecond
	slot, err := set.reserve("w-1")
	require.NoError(t, err)
	c := set.newConn(slot, deviceTokenHash(5), nil, nil)
	ctx := context.Background()

	assert.Equal(t, 100, c.frameMax, "the part's bounds are the connection's")
	assert.Equal(t, 3*time.Second, c.helloWait)
	assert.Equal(t, 7*time.Millisecond, c.pingEvery)
	assert.Equal(t, 9*time.Millisecond, c.pongWait)

	hello := *workerHello("b1").Hello
	frames, err := c.connect(ctx, hello)
	require.NoError(t, err)
	assert.Equal(t, []wire.Frame{workerWelcome()}, frames, "the Reply's frames come back")
	assert.Equal(t, []connectCall{{worker: "w-1", conn: slot.serial, hello: hello}}, m.connectCalls(), "the request names the worker and the connection's serial")

	state := workerState(wire.StateIdle)
	frames, err = c.report(ctx, state)
	require.NoError(t, err)
	assert.Equal(t, []wire.Frame{workerAck(7, 1, 5)}, frames)
	assert.Equal(t, []wire.Frame{state}, m.reportedFrames())
	assert.Equal(t, []uint64{slot.serial}, m.reportSerials(), "a report carries the connection's serial, so the model can drop a replaced connection's late frame")

	c.gone()
	assert.Equal(t, []goneCall{{worker: "w-1", conn: slot.serial}}, m.goneCalls(), "the cast names the worker and the serial")

	m.setErr(errors.New("the model refused"))
	_, err = c.report(ctx, state)
	assert.Error(t, err, "the model's refusal comes back")

	assert.False(t, c.revoked(), "a credential the host holds for this worker is not revoked")
	held[deviceTokenHash(5)] = "w-2"
	assert.True(t, c.revoked(), "a credential that now names another worker is")
	delete(held, deviceTokenHash(5))
	assert.True(t, c.revoked(), "so is one that names no worker")
}

// revokeWorker makes the host forget the worker whose credential is
// deviceToken(seed); renameWorker makes that credential name another worker;
// credentialAsks is how many times the host was asked for a credential.
func (h *scriptedHost) revokeWorker(seed byte) {
	h.workerMu.Lock()
	defer h.workerMu.Unlock()
	delete(h.workers, deviceTokenHash(seed))
}

func (h *scriptedHost) renameWorker(seed byte, worker string) {
	h.workerMu.Lock()
	defer h.workerMu.Unlock()
	h.workers[deviceTokenHash(seed)] = worker
}

func (h *scriptedHost) credentialAsks() int {
	h.workerMu.Lock()
	defer h.workerMu.Unlock()
	return len(h.askedCredentials)
}

// workerAction is one action the layer recorded.
type workerAction struct {
	a      actionLog
	result string
}

// workerRouteRig is a layer serving only the connect route over httptest, as
// the route table mounts it, with a scripted host (worker "w-1" holds the
// credential deviceToken(5) and "w-2" deviceToken(6)) and the model's worker
// requests scripted.
type workerRouteRig struct {
	l     *Layer
	host  *scriptedHost
	set   *workerSet
	model *connModel
	srv   *httptest.Server

	mu      sync.Mutex
	actions []workerAction
}

func newWorkerRouteRig(t *testing.T) *workerRouteRig {
	t.Helper()
	host := &scriptedHost{}
	host.holdWorker("w-1", 5)
	host.holdWorker("w-2", 6)
	l := &Layer{host: host}
	rule := originSet{{scheme: "http", host: "loom.test"}}
	l.rule.Store(&rule)
	set := newWorkerSet(l)
	set.grace = time.Second
	l.workerConns = set
	model := &connModel{welcome: []wire.Frame{workerWelcome()}}
	model.install(set)
	rig := &workerRouteRig{l: l, host: host, set: set, model: model}
	l.onAction = func(a actionLog, result string) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.actions = append(rig.actions, workerAction{a, result})
	}
	mux := http.NewServeMux()
	l.mountRoutes(mux, []route{routeOf(t, l, http.MethodGet, "/api/v1/worker/connect")})
	rig.srv = httptest.NewServer(mux)
	t.Cleanup(rig.srv.Close)
	t.Cleanup(set.close)
	return rig
}

func (r *workerRouteRig) loggedActions() []workerAction {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]workerAction(nil), r.actions...)
}

// dial makes the worker's handshake with the credential deviceToken(seed).
func (r *workerRouteRig) dial(seed byte) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(r.srv.URL, "http")+"/api/v1/worker/connect", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + deviceToken(seed)}},
	})
}

func (r *workerRouteRig) mustDial(t *testing.T, seed byte) *websocket.Conn {
	t.Helper()
	c, _, err := r.dial(seed)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func TestWorkerConnect_RefusesBeforeTheUpgradeAndTakesNoSlot(t *testing.T) {
	rig := newWorkerRouteRig(t)
	// w-1 already holds a slot: a refusal that reserved first would end it with
	// 4102, which only the slot's own ending shows (the count stays at 1).
	held, err := rig.set.reserve("w-1")
	require.NoError(t, err)
	t.Cleanup(func() { rig.set.release(held) })
	upgrade := http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}, "Sec-WebSocket-Version": {"13"}}
	cases := []struct {
		name   string
		auth   string
		header http.Header
		status int
		msg    string
	}{
		{"not an upgrade", "Bearer " + deviceToken(5), nil, http.StatusUpgradeRequired, "this route is a WebSocket upgrade"},
		{"an upgrade with no key", "Bearer " + deviceToken(5), upgrade, http.StatusBadRequest, "this route needs WebSocket version 13 and one Sec-WebSocket-Key of 16 bytes"},
		{"a credential no worker holds", "Bearer " + deviceToken(9), upgrade, http.StatusUnauthorized, msgWorkerNotEnrolled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, rig.srv.URL+"/api/v1/worker/connect", nil)
			require.NoError(t, err)
			for k, v := range tc.header {
				req.Header[k] = v
			}
			req.Header.Set("Authorization", tc.auth)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Contains(t, string(body), tc.msg)
			assert.Equal(t, 1, rig.set.count(), "no slot was taken but the one held")
			_, ended := workerEndedWith(held)
			assert.False(t, ended, "the held slot was not ended: a refusal reserves nothing")
			assert.Empty(t, rig.model.connectCalls(), "the model was asked nothing")
		})
	}
}

func TestWorkerConnect_AnEnrolledWorkerUpgradesAndTheModelHearsItsHello(t *testing.T) {
	rig := newWorkerRouteRig(t)
	c := rig.mustDial(t, 5)

	writeWorkerFrame(t, c, workerHello("b1"))
	assert.Equal(t, workerWelcome(), readWorkerFrame(t, c), "the model's welcome reaches the worker")

	assert.Equal(t, []connectCall{{worker: "w-1", conn: 1, hello: *workerHello("b1").Hello}}, rig.model.connectCalls(), "the model is asked as the worker the credential names, with the first serial")
	assert.Equal(t, 1, rig.set.count())
	acts := rig.loggedActions()
	require.Len(t, acts, 1)
	assert.Equal(t, "worker_connect", acts[0].a.name)
	assert.Equal(t, "w-1", acts[0].a.worker, "the log names the worker")
	assert.Equal(t, "101 ok", acts[0].result)
}

func TestWorkerConnect_ASecondConnectionOfTheSameWorkerReplacesTheFirst(t *testing.T) {
	rig := newWorkerRouteRig(t)
	first := rig.mustDial(t, 5)
	writeWorkerFrame(t, first, workerHello("b1"))
	readWorkerFrame(t, first)

	second := rig.mustDial(t, 5)

	_, ce, err := readUntilClose(first)
	require.NoError(t, err)
	require.NotNil(t, ce)
	assert.Equal(t, websocket.StatusCode(4102), ce.Code)
	assert.Equal(t, "replaced by a newer connection", ce.Reason)
	require.Eventually(t, func() bool { return len(rig.model.goneCalls()) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, goneCall{worker: "w-1", conn: 1}, rig.model.goneCalls()[0], "the replaced connection's end is told to the model with its own serial")

	writeWorkerFrame(t, second, workerHello("b2"))
	assert.Equal(t, workerWelcome(), readWorkerFrame(t, second))
	calls := rig.model.connectCalls()
	require.Len(t, calls, 2)
	assert.Equal(t, uint64(2), calls[1].conn, "the new connection has the next serial")
	assert.Equal(t, 1, rig.set.count(), "the worker holds one slot")
}

func TestWorkerConnect_RefusesAWorkerPastTheCapButNotOneThatHoldsASlot(t *testing.T) {
	rig := newWorkerRouteRig(t)
	var slots []*workerSlot
	hold := func(name string) {
		s, err := rig.set.reserve(name)
		require.NoError(t, err)
		slots = append(slots, s)
	}
	hold("w-1")
	for i := 1; i < core.MaxWorkers; i++ {
		hold("x-" + string(rune('a'+i)))
	}
	t.Cleanup(func() {
		for _, s := range slots {
			rig.set.release(s)
		}
	})
	require.Equal(t, core.MaxWorkers, rig.set.count())

	_, resp, err := rig.dial(6) // w-2: one worker too many
	require.Error(t, err)
	require.NotNil(t, resp)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.Contains(t, string(body), "too many connected workers")
	assert.Empty(t, rig.model.connectCalls())

	c := rig.mustDial(t, 5) // w-1 holds a slot: it replaces it
	writeWorkerFrame(t, c, workerHello("b1"))
	assert.Equal(t, workerWelcome(), readWorkerFrame(t, c))
	assert.Equal(t, core.MaxWorkers, rig.set.count())
}

func TestWorkerConnect_EndAllAndCloseEndTheConnectionWith4105(t *testing.T) {
	rig := newWorkerRouteRig(t)
	c := rig.mustDial(t, 5)
	frames, ended := pumpWorkerFrames(c)
	writeWorkerFrame(t, c, workerHello("b1"))
	nextFrame(t, frames)

	rig.set.endAll(workerEndStopping)

	ce := closeOf(t, ended)
	assert.Equal(t, websocket.StatusCode(4105), ce.Code)
	assert.Equal(t, "the daemon is stopping", ce.Reason)
	require.Eventually(t, func() bool { return len(rig.model.goneCalls()) == 1 }, 5*time.Second, 10*time.Millisecond)

	rig.set.close()
	_, resp, err := rig.dial(5)
	require.Error(t, err)
	require.NotNil(t, resp)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "a closed part takes no more connections")
	assert.Contains(t, string(body), "loom is stopping")
}

func TestWorkerConnect_ARevokedCredentialEndsTheConnectionWith4104(t *testing.T) {
	cases := []struct {
		name   string
		change func(h *scriptedHost)
	}{
		{"the credential names no worker", func(h *scriptedHost) { h.revokeWorker(5) }},
		{"the credential names another worker", func(h *scriptedHost) { h.renameWorker(5, "w-2") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWorkerRouteRig(t)
			rig.set.pingEvery = 20 * time.Millisecond
			c := rig.mustDial(t, 5)
			frames, ended := pumpWorkerFrames(c)
			writeWorkerFrame(t, c, workerHello("b1"))
			nextFrame(t, frames)

			// While the host holds the credential its ticks ask it, and the
			// connection stays.
			asked := rig.host.credentialAsks()
			require.Eventually(t, func() bool { return rig.host.credentialAsks() >= asked+3 }, 5*time.Second, 5*time.Millisecond)
			select {
			case err := <-ended:
				t.Fatalf("the connection ended while its credential was held: %v", err)
			default:
			}

			tc.change(rig.host)

			ce := closeOf(t, ended)
			assert.Equal(t, websocket.StatusCode(4104), ce.Code)
			assert.Equal(t, "the worker's credential was revoked", ce.Reason)
			require.Eventually(t, func() bool { return len(rig.model.goneCalls()) == 1 }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

func TestLayer_UnbindEndsTheWorkerConnectionsAndRefusesNewOnes(t *testing.T) {
	l := &Layer{}
	rule := originSet{{scheme: "http", host: "loom.test"}}
	l.rule.Store(&rule)
	l.workerConns = newWorkerSet(l)
	slot, err := l.workerConns.reserve("w-1")
	require.NoError(t, err)

	l.bindMu.Lock()
	l.unbindLocked()
	l.bindMu.Unlock()

	end, ended := workerEndedWith(slot)
	assert.True(t, ended, "a rebind ends the connections of the listener it closes")
	assert.Equal(t, workerEndStopping, end)
	_, err = l.workerConns.reserve("w-2")
	assert.Equal(t, errWorkersStopping, err, "and with the rule cleared no connection is counted")
}

func TestLayer_StartBuildsTheWorkerSetAndStopClosesIt(t *testing.T) {
	s := newWebStack(t)
	s.start(t)
	set := s.layer.workerConns
	require.NotNil(t, set, "startParts builds the worker connections' part")
	assert.Contains(t, s.layer.sinks, sink(set), "and adds its sink, so the model's orders reach it")
	assert.False(t, set.isClosed())

	s.layer.Close()

	assert.True(t, set.isClosed(), "stopParts closes it")
}
