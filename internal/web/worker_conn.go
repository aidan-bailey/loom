package web

import (
	"context"
	"log/slog"
	"net"
	"sync/atomic"
	"time"

	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/coder/websocket"
)

// The bounds of one worker connection.
const (
	// workerFrameMax caps a frame from the worker: the wire's own bound.
	workerFrameMax = wire.MaxFrame
	// workerHelloWait is how long the worker has to send its hello.
	workerHelloWait = 10 * time.Second
	// workerPingEvery is how often the connection is pinged, and workerPongWait
	// how long a ping may go unanswered before the connection is dropped.
	workerPingEvery = 20 * time.Second
	workerPongWait  = 10 * time.Second
	// workerOrderBuffer bounds, in frames, the orders queued for a worker that
	// is slow to read.
	workerOrderBuffer = 64
)

// The endings the worker sees, by code. A worker reconnects after any of them
// but 4104, which it takes as the end of its enrollment.
var (
	workerEndNoHello  = termEnd{code: 4101, reason: "no hello"}
	workerEndReplaced = termEnd{code: 4102, reason: "replaced by a newer connection"}
	workerEndBadFrame = termEnd{code: 4103, reason: "a frame loom does not understand"}
	workerEndRevoked  = termEnd{code: 4104, reason: "the worker's credential was revoked"}
	workerEndStopping = termEnd{code: 4105, reason: "the daemon is stopping"}
)

// workerCloseReason is the reason a close is logged with: the ending's own, or
// that the worker left when loom sent no close frame (the zero termEnd).
func workerCloseReason(e termEnd) string {
	if e == (termEnd{}) {
		return "the worker left"
	}
	return e.reason
}

// workerConn is one upgraded connection of a worker. run serves it until one
// ending, which end or a failure of its own decides, then closes the
// WebSocket and waits for its goroutines.
type workerConn struct {
	*connLife

	ws *websocket.Conn
	// raw is the connection under ws (recordHijack's), closed outright when the
	// close handshake outlasts closeWait. nil is allowed, for a test that needs
	// none.
	raw    net.Conn
	worker string
	serial uint64
	lg     *slog.Logger

	// connect and report are requests to the model, each answered with the
	// frames to send the worker, in order; gone tells the model the connection
	// has ended; revoked says whether the host no longer holds the worker's
	// credential. workerSet.newConn makes them.
	connect func(ctx context.Context, h wire.Hello) ([]wire.Frame, error)
	report  func(ctx context.Context, f wire.Frame) ([]wire.Frame, error)
	gone    func()
	revoked func() bool

	// The bounds, copied so a test may shrink them before run.
	frameMax  int
	helloWait time.Duration
	pingEvery time.Duration
	pongWait  time.Duration
	drainWait time.Duration
	closeWait time.Duration

	// orders holds the frames the model ordered for the worker (an offer, a
	// cancel, a drain), already encoded. The sender writes them once the
	// worker's hello has been answered, so none goes out before the welcome.
	orders chan []byte

	// busy counts the reader goroutine's trips into and out of handle: odd
	// while it waits on the model, and so reads no pong.
	busy atomic.Int64
	// helloSeen is set once a hello has been decoded; the hello timer reads it.
	helloSeen atomic.Bool
	// connected is set when the model was asked about the worker (WorkerConnected
	// may have taken effect even if its answer was lost). The reader goroutine
	// writes it, and run reads it once the goroutines have returned.
	connected bool
}

// newWorkerConn builds the connection for ws as worker, whose serial the part
// took for it. raw is the connection under ws, as recordHijack gives it; nil
// is allowed, for a test. The caller sets connect, report, gone and revoked
// before run. recoverPanic is the layer's.
func newWorkerConn(ws *websocket.Conn, raw net.Conn, worker string, serial uint64, recoverPanic func(where string), lg *slog.Logger) *workerConn {
	return &workerConn{
		connLife:  newConnLife(recoverPanic),
		ws:        ws,
		raw:       raw,
		worker:    worker,
		serial:    serial,
		lg:        lg,
		frameMax:  workerFrameMax,
		helloWait: workerHelloWait,
		pingEvery: workerPingEvery,
		pongWait:  workerPongWait,
		drainWait: termDrainWait,
		closeWait: termCloseWait,
		orders:    make(chan []byte, workerOrderBuffer),
	}
}

// run serves the connection until it ends and returns the ending it sent: the
// zero termEnd when no close frame went out. Before it returns, the WebSocket
// is closed, its goroutines have returned, and the model has been told the
// connection is gone when it was ever asked about it.
//
// A cancelled ctx is exactly end(workerEndStopping), and goes no further than
// the select below: the library's calls take c.ioCtx, cancelled only once the
// close frame has been written. Whatever the worker sends or withholds, run
// returns within closeWait of starting the close (closeBounded).
func (c *workerConn) run(ctx context.Context) termEnd {
	defer c.ioCancel()
	cctx := c.ioCtx
	c.ws.SetReadLimit(-1)
	hello := time.AfterFunc(c.helloWait, func() {
		defer c.recoverPanic("worker hello timer")
		if !c.helloSeen.Load() {
			c.end(workerEndNoHello)
		}
	})
	defer hello.Stop()
	c.spawn("worker reader", func() { c.readLoop(cctx) })
	c.spawn("worker ping", func() {
		pingPeer(cctx, c.ws, c.pingEvery, c.pongWait, c.done, &c.busy, c.checkRevoked, c.leave)
	})
	select {
	case <-c.done:
	case <-ctx.Done():
		c.end(workerEndStopping)
		<-c.done
	}
	e := c.ending
	closeBounded(c.ws, c.raw, e, c.closeWait, c.spawn)
	c.ioCancel()
	c.wg.Wait()
	if c.connected {
		c.gone()
	}
	return e
}

// checkRevoked ends the connection when the host no longer holds the worker's
// credential. The ping goroutine calls it on every tick.
func (c *workerConn) checkRevoked() {
	if c.revoked != nil && c.revoked() {
		c.end(workerEndRevoked)
	}
}

// readLoop reads the worker's frames until the connection ends, one at a time:
// each is decoded and validated, then handled. A message that is not a text
// frame, is over the cap or is not a valid frame ends the connection with
// workerEndBadFrame. Once the ending is decided it returns, dropping the frame
// it just read. ctx is the connection's own context.
func (c *workerConn) readLoop(ctx context.Context) {
	for {
		typ, b, over, err := readCapped(ctx, c.ws, c.frameMax, c.drainWait)
		if c.stopped() {
			// The ending is decided and the close handshake is running: a frame
			// that still arrives is the worker's last word to a connection the
			// model may already have replaced.
			return
		}
		if err != nil {
			c.leave()
			return
		}
		if over || typ != websocket.MessageText {
			c.end(workerEndBadFrame)
			return
		}
		f, err := wire.Decode(b)
		if err != nil {
			c.lg.Warn("web.worker_bad_frame", "worker", c.worker, "conn", c.serial, "err", err)
			c.end(workerEndBadFrame)
			return
		}
		c.busy.Add(1)
		ok := c.handle(ctx, f)
		c.busy.Add(1)
		if !ok {
			return
		}
	}
}

// handle serves one decoded frame and reports whether the connection goes on.
// The first frame must be the hello: the model is asked about the worker, the
// frames of its answer are written, and only then does the sender start, so an
// order queued meanwhile follows the welcome. Every later frame of a report
// type is a report to the model, whose frames go back to the worker; a second
// hello and a type only the daemon sends are bad frames, refused before the
// model is asked. A connection whose ending is decided handles nothing: the
// model is neither asked nor told of a frame that arrives during the close.
func (c *workerConn) handle(ctx context.Context, f wire.Frame) bool {
	if c.stopped() {
		return false
	}
	if !c.connected {
		if f.Type != wire.TypeHello {
			c.end(workerEndNoHello)
			return false
		}
		c.helloSeen.Store(true)
		c.connected = true
		frames, err := c.connect(ctx, *f.Hello)
		if err != nil {
			c.requestFailed("connect", err)
			return false
		}
		if !c.sendFrames(ctx, frames) {
			return false
		}
		c.spawn("worker sender", func() { c.sendLoop(ctx) })
		return true
	}
	switch f.Type {
	case wire.TypeState, wire.TypeAccepted, wire.TypeStarted, wire.TypeRefused, wire.TypeChunk, wire.TypeExit, wire.TypeLeaving:
	default:
		c.end(workerEndBadFrame)
		return false
	}
	frames, err := c.report(ctx, f)
	if err != nil {
		c.requestFailed("report", err)
		return false
	}
	return c.sendFrames(ctx, frames)
}

// requestFailed ends the connection with no close frame when the model did not
// answer a request or refused it. The worker reconnects, and its hello is
// answered afresh.
func (c *workerConn) requestFailed(what string, err error) {
	c.lg.Warn("web.worker_request_failed", "worker", c.worker, "conn", c.serial, "request", what, "err", err)
	c.leave()
}

// sendFrames writes frames to the worker, in order, and reports whether all
// went out.
func (c *workerConn) sendFrames(ctx context.Context, frames []wire.Frame) bool {
	for _, f := range frames {
		b, err := wire.Encode(f)
		if err != nil {
			c.lg.Error("web.worker_frame_encode_failed", "worker", c.worker, "conn", c.serial, "type", f.Type, "err", err)
			c.leave()
			return false
		}
		if err := writeTimed(ctx, c.ws, websocket.MessageText, b); err != nil {
			c.leave()
			return false
		}
	}
	return true
}

// order queues a frame the model ordered for the worker. It never blocks: it
// is called from the drain's sink. A worker so far behind that its queue is
// full is dropped with no close frame, and the model sends its assignment
// again when it reconnects.
func (c *workerConn) order(f wire.Frame) {
	if c.stopped() {
		return
	}
	b, err := wire.Encode(f)
	if err != nil {
		c.lg.Error("web.worker_order_encode_failed", "worker", c.worker, "conn", c.serial, "type", f.Type, "err", err)
		return
	}
	select {
	case c.orders <- b:
	default:
		c.lg.Warn("web.worker_order_queue_full", "worker", c.worker, "conn", c.serial)
		c.leave()
	}
}

// sendLoop writes the queued orders until the connection ends. ctx is the
// connection's own context.
func (c *workerConn) sendLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case b := <-c.orders:
			if err := writeTimed(ctx, c.ws, websocket.MessageText, b); err != nil {
				c.leave()
				return
			}
		}
	}
}
