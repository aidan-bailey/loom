package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The frames the tests send and expect.
func workerHello(build string) wire.Frame {
	return wire.Frame{Type: wire.TypeHello, Hello: &wire.Hello{Build: build, Arch: "linux/amd64", CPUs: 4}}
}

func workerState(state string) wire.Frame {
	return wire.Frame{Type: wire.TypeState, State: &wire.State{State: state, Reason: "ready"}}
}

func workerWelcome() wire.Frame {
	return wire.Frame{Type: wire.TypeWelcome, Welcome: &wire.Welcome{Worker: "w-1", IdleTimeoutSecs: 900, MaxAgeSecs: 14400, JobCapSecs: 5400}}
}

func workerDrain(reason string) wire.Frame {
	return wire.Frame{Type: wire.TypeDrain, Drain: &wire.Reason{Reason: reason}}
}

func workerAck(job int64, attempt int, offset int64) wire.Frame {
	return wire.Frame{Type: wire.TypeAck, Ack: &wire.Ack{Job: job, Attempt: attempt, Offset: offset}}
}

func workerCancel(job int64, attempt int) wire.Frame {
	return wire.Frame{Type: wire.TypeCancel, Cancel: &wire.JobRef{Job: job, Attempt: attempt}}
}

// writeWorkerFrame sends f as the worker's text message.
func writeWorkerFrame(t *testing.T, c *websocket.Conn, f wire.Frame) {
	t.Helper()
	b, err := wire.Encode(f)
	require.NoError(t, err)
	writeWorkerMessage(t, c, websocket.MessageText, b)
}

// writeWorkerMessage sends bytes the wire might refuse.
func writeWorkerMessage(t *testing.T, c *websocket.Conn, typ websocket.MessageType, b []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, c.Write(ctx, typ, b))
}

// readWorkerFrame reads the daemon's next frame, in a test that reads the
// connection itself and so answers no ping.
func readWorkerFrame(t *testing.T, c *websocket.Conn) wire.Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, b, err := c.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, websocket.MessageText, typ)
	f, err := wire.Decode(b)
	require.NoError(t, err)
	return f
}

// pumpWorkerFrames reads the connection as a worker does, in the background,
// which also answers the daemon's pings: it hands over each frame and, when
// the connection ends, the error that ended it.
func pumpWorkerFrames(c *websocket.Conn) (<-chan wire.Frame, <-chan error) {
	frames := make(chan wire.Frame, 32)
	ended := make(chan error, 1)
	go func() {
		for {
			typ, b, err := c.Read(context.Background())
			if err != nil {
				ended <- err
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			f, err := wire.Decode(b)
			if err != nil {
				ended <- err
				return
			}
			frames <- f
		}
	}()
	return frames, ended
}

func nextFrame(t *testing.T, frames <-chan wire.Frame) wire.Frame {
	t.Helper()
	select {
	case f := <-frames:
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("no frame came")
		return wire.Frame{}
	}
}

// closeOf is the close frame that ended a pumped connection.
func closeOf(t *testing.T, ended <-chan error) websocket.CloseError {
	t.Helper()
	select {
	case err := <-ended:
		var ce websocket.CloseError
		require.True(t, errors.As(err, &ce), "the connection ended with %v, not a close frame", err)
		return ce
	case <-time.After(10 * time.Second):
		t.Fatal("the connection never ended")
		return websocket.CloseError{}
	}
}

// connectCall is one WorkerConnected the model was asked, and goneCall one
// WorkerDisconnected.
type connectCall struct {
	worker string
	conn   uint64
	hello  wire.Hello
}

type goneCall struct {
	worker string
	conn   uint64
}

// connModel is the model's side of the worker requests, scripted: what it was
// asked, the frames each answer carries, and an error to answer with. last and
// lastErr hold the answer of the request just made, which a workerSet's `ask`
// returns (install, in workers_test.go).
type connModel struct {
	mu      sync.Mutex
	calls   []connectCall
	reports []wire.Frame
	// reportConns holds the serial each report was made with, when it came
	// through a workerSet (install).
	reportConns []uint64
	gones       []goneCall
	welcome     []wire.Frame
	answer      func(f wire.Frame) []wire.Frame
	err         error
	last        []wire.Frame
	lastErr     error
	revoked     atomic.Bool
	asks        atomic.Int64
}

func (m *connModel) connected(worker string, conn uint64, h wire.Hello) ([]wire.Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, connectCall{worker, conn, h})
	if m.err != nil {
		return nil, m.err
	}
	return m.welcome, nil
}

func (m *connModel) reported(f wire.Frame) ([]wire.Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reports = append(m.reports, f)
	if m.err != nil {
		return nil, m.err
	}
	if m.answer == nil {
		return nil, nil
	}
	return m.answer(f), nil
}

func (m *connModel) left(worker string, conn uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gones = append(m.gones, goneCall{worker, conn})
}

// isRevoked is a connection's `revoked`: it counts how often it is asked,
// which is how often the ping goroutine ticked.
func (m *connModel) isRevoked() bool {
	m.asks.Add(1)
	return m.revoked.Load()
}

func (m *connModel) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *connModel) goneCalls() []goneCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]goneCall(nil), m.gones...)
}

func (m *connModel) connectCalls() []connectCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]connectCall(nil), m.calls...)
}

func (m *connModel) reportSerials() []uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]uint64(nil), m.reportConns...)
}

func (m *connModel) reportedFrames() []wire.Frame {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]wire.Frame(nil), m.reports...)
}

// workerConnRig is a workerConn serving the server side of a real WebSocket
// pair, as worker "w-1" with serial 7; the test is the worker, on client.
type workerConnRig struct {
	client *websocket.Conn
	conn   *workerConn
	cancel context.CancelFunc
	result chan termEnd
}

// startWorkerConn serves a workerConn wired to m on each upgrade of an
// httptest server, and dials it. tune changes the connection before it runs.
func startWorkerConn(t *testing.T, m *connModel, tune func(c *workerConn)) *workerConnRig {
	t.Helper()
	type started struct {
		conn   *workerConn
		cancel context.CancelFunc
	}
	startedCh := make(chan started, 1)
	result := make(chan termEnd, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw, hijacked := recordHijack(w)
		ws, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		c := newWorkerConn(ws, hijacked(), "w-1", 7, func(string) {}, log.For("web", "part", "worker-test"))
		c.connect = func(_ context.Context, h wire.Hello) ([]wire.Frame, error) { return m.connected("w-1", 7, h) }
		c.report = func(_ context.Context, f wire.Frame) ([]wire.Frame, error) { return m.reported(f) }
		c.gone = func() { m.left("w-1", 7) }
		c.revoked = m.isRevoked
		if tune != nil {
			tune(c)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		startedCh <- started{c, cancel}
		result <- c.run(ctx)
	}))
	t.Cleanup(srv.Close)
	dctx, dcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dcancel()
	client, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.CloseNow() })
	select {
	case st := <-startedCh:
		t.Cleanup(st.cancel)
		return &workerConnRig{client: client, conn: st.conn, cancel: st.cancel, result: result}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler never built its connection")
		return nil
	}
}

// finish reads the worker's side until the close and waits for run's answer.
func (r *workerConnRig) finish(t *testing.T) (termEnd, websocket.CloseError) {
	t.Helper()
	_, ce, err := readUntilClose(r.client)
	require.NoError(t, err, "the connection ended without a close frame")
	require.NotNil(t, ce)
	return waitTermEnd(t, r.result), *ce
}

func TestWorkerConn_AsksTheModelForTheHelloAndSendsItsFramesBackInOrder(t *testing.T) {
	m := &connModel{
		welcome: []wire.Frame{workerWelcome(), workerDrain("the daemon was upgraded")},
		answer:  func(wire.Frame) []wire.Frame { return []wire.Frame{workerAck(7, 1, 5)} },
	}
	rig := startWorkerConn(t, m, nil)
	frames, _ := pumpWorkerFrames(rig.client)

	writeWorkerFrame(t, rig.client, workerHello("b1"))
	assert.Equal(t, workerWelcome(), nextFrame(t, frames), "the model's frames go back in the order it gave them")
	assert.Equal(t, workerDrain("the daemon was upgraded"), nextFrame(t, frames))

	state := workerState(wire.StateIdle)
	writeWorkerFrame(t, rig.client, state)
	assert.Equal(t, workerAck(7, 1, 5), nextFrame(t, frames), "a report's frames go back to the worker")

	assert.Equal(t, []connectCall{{worker: "w-1", conn: 7, hello: *workerHello("b1").Hello}}, m.connectCalls(), "the hello is asked with the connection's worker and serial")
	assert.Equal(t, []wire.Frame{state}, m.reportedFrames(), "the decoded frame is the report, and the hello is not")
}

func TestWorkerConn_EndsWithNoHelloWhenTheFirstFrameIsLateOrNotAHello(t *testing.T) {
	cases := []struct {
		name string
		send func(t *testing.T, c *websocket.Conn)
	}{
		{"nothing is sent within the wait", nil},
		{"the first frame is a state", func(t *testing.T, c *websocket.Conn) { writeWorkerFrame(t, c, workerState(wire.StateIdle)) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &connModel{}
			rig := startWorkerConn(t, m, func(c *workerConn) { c.helloWait = 150 * time.Millisecond })
			if tc.send != nil {
				tc.send(t, rig.client)
			}

			end, ce := rig.finish(t)

			assert.Equal(t, workerEndNoHello, end)
			assert.Equal(t, websocket.StatusCode(4101), ce.Code)
			assert.Equal(t, "no hello", ce.Reason)
			assert.Empty(t, m.connectCalls())
			assert.Empty(t, m.reportedFrames(), "a frame before the hello is never reported")
			assert.Empty(t, m.goneCalls(), "the model never heard of this connection, so it is not told it is gone")
		})
	}
}

func TestWorkerConn_AFrameLoomDoesNotUnderstandEndsItWith4103(t *testing.T) {
	valid, err := wire.Encode(workerState(wire.StateIdle))
	require.NoError(t, err)
	text := func(s string) func(t *testing.T, c *websocket.Conn) {
		return func(t *testing.T, c *websocket.Conn) { writeWorkerMessage(t, c, websocket.MessageText, []byte(s)) }
	}
	cases := []struct {
		name  string
		hello bool
		tune  func(c *workerConn)
		send  func(t *testing.T, c *websocket.Conn)
	}{
		{"text that is not JSON", false, nil, text("{")},
		{"a binary frame", false, nil, func(t *testing.T, c *websocket.Conn) { writeWorkerMessage(t, c, websocket.MessageBinary, valid) }},
		{"a frame of an unknown type", false, nil, text(`{"type":"nope"}`)},
		{"a valid frame over the cap", false, func(c *workerConn) { c.frameMax = 64 }, text(string(valid) + strings.Repeat(" ", 200))},
		{"a second hello", true, nil, func(t *testing.T, c *websocket.Conn) { writeWorkerFrame(t, c, workerHello("b1")) }},
		{"a frame the wire refuses", true, nil, text(`{"type":"state"}`)},
		{"a frame only the daemon sends: an ack", true, nil, func(t *testing.T, c *websocket.Conn) { writeWorkerFrame(t, c, workerAck(7, 1, 5)) }},
		{"a frame only the daemon sends: a welcome", true, nil, func(t *testing.T, c *websocket.Conn) { writeWorkerFrame(t, c, workerWelcome()) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &connModel{welcome: []wire.Frame{workerWelcome()}}
			rig := startWorkerConn(t, m, tc.tune)
			if tc.hello {
				writeWorkerFrame(t, rig.client, workerHello("b1"))
				readWorkerFrame(t, rig.client)
			}
			tc.send(t, rig.client)

			end, ce := rig.finish(t)

			assert.Equal(t, workerEndBadFrame, end)
			assert.Equal(t, websocket.StatusCode(4103), ce.Code)
			assert.Equal(t, "a frame loom does not understand", ce.Reason)
			assert.Empty(t, m.reportedFrames(), "a frame the connection refuses never reaches the model")
			wantGone := 0
			if tc.hello {
				wantGone = 1
			}
			assert.Len(t, m.goneCalls(), wantGone, "the model is told the worker is gone only when it heard from it")
		})
	}
}

func TestWorkerConn_AReplacedConnectionHandlesNoMoreFrames(t *testing.T) {
	t.Run("a frame handed to handle after the ending", func(t *testing.T) {
		m := &connModel{welcome: []wire.Frame{workerWelcome()}}
		rig := startWorkerConn(t, m, nil)
		rig.conn.end(workerEndReplaced)

		assert.False(t, rig.conn.handle(context.Background(), workerHello("b1")), "a stopped connection does not go on")
		assert.False(t, rig.conn.handle(context.Background(), workerState(wire.StateIdle)))

		end, ce := rig.finish(t)
		assert.Equal(t, workerEndReplaced, end)
		assert.Equal(t, websocket.StatusCode(4102), ce.Code)
		assert.Empty(t, m.connectCalls(), "the model is not asked about a replaced connection")
		assert.Empty(t, m.reportedFrames())
		assert.Empty(t, m.goneCalls(), "the model never heard of this connection, so it is not told it is gone")
	})
	t.Run("a hello that arrives during the close", func(t *testing.T) {
		m := &connModel{welcome: []wire.Frame{workerWelcome()}}
		rig := startWorkerConn(t, m, nil)
		rig.conn.end(workerEndReplaced)
		// The worker has not read the close frame yet: its hello is in flight.
		writeWorkerFrame(t, rig.client, workerHello("b1"))

		end, _ := rig.finish(t)

		assert.Equal(t, workerEndReplaced, end)
		assert.Empty(t, m.connectCalls(), "the reader dropped the frame")
		assert.Empty(t, m.goneCalls())
	})
}

func TestWorkerConn_AnOrderQueuedBeforeTheHelloGoesOutAfterTheWelcome(t *testing.T) {
	m := &connModel{welcome: []wire.Frame{workerWelcome()}}
	rig := startWorkerConn(t, m, nil)
	rig.conn.order(workerCancel(7, 1))
	frames, _ := pumpWorkerFrames(rig.client)

	writeWorkerFrame(t, rig.client, workerHello("b1"))
	assert.Equal(t, workerWelcome(), nextFrame(t, frames), "the welcome is the first frame")
	assert.Equal(t, workerCancel(7, 1), nextFrame(t, frames), "the order queued before the hello follows it")

	rig.conn.order(workerCancel(8, 2))
	assert.Equal(t, workerCancel(8, 2), nextFrame(t, frames), "an order after the welcome goes straight out")
}

func TestWorkerConn_AFullOrderQueueEndsTheConnectionWithNoCloseFrame(t *testing.T) {
	rig := startWorkerConn(t, &connModel{}, func(c *workerConn) { c.orders = make(chan []byte, 2) })

	rig.conn.order(workerCancel(1, 1))
	rig.conn.order(workerCancel(2, 1))
	rig.conn.order(workerCancel(3, 1)) // the queue holds two: a worker this far behind is dropped

	assert.Equal(t, termEnd{}, waitTermEnd(t, rig.result), "the worker reconnects and is told its assignment again, so no close frame is owed")
}

func TestWorkerConn_ARevokedCredentialEndsItAtThePingTick(t *testing.T) {
	m := &connModel{welcome: []wire.Frame{workerWelcome()}}
	rig := startWorkerConn(t, m, func(c *workerConn) {
		c.pingEvery = 20 * time.Millisecond
		c.helloWait = 100 * time.Millisecond
	})
	frames, ended := pumpWorkerFrames(rig.client)
	writeWorkerFrame(t, rig.client, workerHello("b1"))
	nextFrame(t, frames)

	// While the host holds the credential the ticks ask and the connection
	// stays, long past the hello wait.
	require.Eventually(t, func() bool { return m.asks.Load() >= 10 }, 5*time.Second, 5*time.Millisecond)
	select {
	case err := <-ended:
		t.Fatalf("the connection ended while its credential was held: %v", err)
	default:
	}

	m.revoked.Store(true)

	ce := closeOf(t, ended)
	assert.Equal(t, websocket.StatusCode(4104), ce.Code)
	assert.Equal(t, "the worker's credential was revoked", ce.Reason)
	assert.Equal(t, workerEndRevoked, waitTermEnd(t, rig.result))
	assert.Equal(t, []goneCall{{worker: "w-1", conn: 7}}, m.goneCalls())
}

func TestWorkerConn_APeerThatAnswersNoPingIsDropped(t *testing.T) {
	m := &connModel{welcome: []wire.Frame{workerWelcome()}}
	rig := startWorkerConn(t, m, func(c *workerConn) {
		// The first tick comes after the hello has been handled, so the model
		// has heard of the connection before a missed pong ends it.
		c.pingEvery = 150 * time.Millisecond
		c.pongWait = 50 * time.Millisecond
	})

	// The client sends its hello and never reads again, so it answers no ping.
	writeWorkerFrame(t, rig.client, workerHello("b1"))

	assert.Equal(t, termEnd{}, waitTermEnd(t, rig.result), "a dead peer is dropped with no close frame")
	assert.Len(t, m.goneCalls(), 1)
}

func TestWorkerConn_ARequestThatFailsEndsItWithNoCloseFrame(t *testing.T) {
	cases := []struct {
		name       string
		afterHello bool
	}{
		{"the hello", false},
		{"a report", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &connModel{welcome: []wire.Frame{workerWelcome()}}
			rig := startWorkerConn(t, m, nil)
			if tc.afterHello {
				writeWorkerFrame(t, rig.client, workerHello("b1"))
				readWorkerFrame(t, rig.client)
				m.setErr(errors.New("the model refused"))
				writeWorkerFrame(t, rig.client, workerState(wire.StateIdle))
			} else {
				m.setErr(errors.New("the model refused"))
				writeWorkerFrame(t, rig.client, workerHello("b1"))
			}

			assert.Equal(t, termEnd{}, waitTermEnd(t, rig.result))
			assert.Len(t, m.goneCalls(), 1, "the model was asked about this connection, so it hears that it is gone")
		})
	}
}

func TestWorkerConn_TheWorkerLeavingIsReportedGoneOnlyWhenTheModelHeardFromIt(t *testing.T) {
	cases := []struct {
		name     string
		hello    bool
		wantGone int
	}{
		{"after a hello", true, 1},
		{"before a hello", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := &connModel{welcome: []wire.Frame{workerWelcome()}}
			rig := startWorkerConn(t, m, nil)
			if tc.hello {
				writeWorkerFrame(t, rig.client, workerHello("b1"))
				readWorkerFrame(t, rig.client)
			}

			_ = rig.client.Close(websocket.StatusNormalClosure, "bye")

			assert.Equal(t, termEnd{}, waitTermEnd(t, rig.result), "the worker left: no close frame of ours")
			gone := m.goneCalls()
			assert.Len(t, gone, tc.wantGone)
			if tc.wantGone == 1 {
				assert.Equal(t, goneCall{worker: "w-1", conn: 7}, gone[0], "the cast names the worker and this connection's serial")
			}
		})
	}
}

func TestWorkerConn_ACancelledRunContextEndsItAsTheDaemonStopping(t *testing.T) {
	m := &connModel{welcome: []wire.Frame{workerWelcome()}}
	rig := startWorkerConn(t, m, nil)
	writeWorkerFrame(t, rig.client, workerHello("b1"))
	readWorkerFrame(t, rig.client)

	rig.cancel()

	end, ce := rig.finish(t)
	assert.Equal(t, workerEndStopping, end)
	assert.Equal(t, websocket.StatusCode(4105), ce.Code)
	assert.Equal(t, "the daemon is stopping", ce.Reason)
	assert.Len(t, m.goneCalls(), 1)
}
