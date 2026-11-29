package web

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/remote/wire"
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

func TestWorkerSet_NewConnAsksTheModelAsItsWorkerAndSerial(t *testing.T) {
	set := newTestWorkerSet(t)
	m := &connModel{
		welcome: []wire.Frame{workerWelcome()},
		answer:  func(wire.Frame) []wire.Frame { return []wire.Frame{workerAck(7, 1, 5)} },
	}
	m.install(set)
	held := map[[32]byte]string{deviceTokenHash(5): "w-1"}
	set.lookup = func(h [32]byte) (string, bool) {
		worker, ok := held[h]
		return worker, ok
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
