package web

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/coder/websocket"
)

// The worker connections' part of the web layer: the slot a worker's
// connection counts as from before the upgrade, the cap, the replacement of an
// older connection of the same worker, and the sink that routes the model's
// orders to the connection of the worker they are for. http.Server.Close does
// not track a hijacked connection, so the connections of a listener that
// closes or of a layer that stops are ended here and nowhere else.

// The refusals reserve gives, as the route answers them.
var (
	errWorkersStopping = &statusError{http.StatusServiceUnavailable, "loom is stopping"}
	errWorkersFull     = &statusError{http.StatusTooManyRequests, "too many connected workers"}
)

var _ sink = (*workerSet)(nil)

// workerSlot is one connection's place, from the reservation to the handler's
// return. An ending the part gives it before its connection exists is kept,
// and handed to the connection when it attaches.
type workerSlot struct {
	worker string
	// serial is the connection's: the layer's counter at the reservation, passed
	// to the model in WorkerConnected and WorkerDisconnected.
	serial uint64
	// released is set once the handler has given the slot back; the part's
	// mutex guards it.
	released bool

	mu     sync.Mutex
	conn   *workerConn
	ended  bool
	ending termEnd
}

// end gives the slot its ending, the first one winning, and passes it on to
// the connection when there is one. It never blocks.
func (s *workerSlot) end(e termEnd) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended, s.ending = true, e
	if s.conn != nil {
		s.conn.end(e)
	}
}

// attach gives the slot its connection, before the connection runs. An ending
// the slot already has ends the connection at once: end before run makes run
// send it.
func (s *workerSlot) attach(c *workerConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = c
	if s.ended {
		c.end(s.ending)
	}
}

// order passes a frame the model ordered to the slot's connection, and drops
// it when the connection has not attached: the model sends the worker's
// assignment again on every connect.
func (s *workerSlot) order(f wire.Frame) {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		c.order(f)
	}
}

// workerSet is the part: a sink following the model's orders, and the owner of
// every slot. Its mutex guards what follows it; end and order never block, so
// the sink, endAll and close hold nothing while they work.
type workerSet struct {
	l  *Layer
	lg *slog.Logger

	// connected, report and disconnected are the model's three worker requests
	// (the layer's client), ask makes one and waits for its Reply, and lookup
	// asks the host which worker a credential's hash names. Tests replace them
	// before any request.
	connected    func(worker string, conn uint64, hello wire.Hello, req core.ReqID)
	report       func(worker string, conn uint64, frame wire.Frame, req core.ReqID)
	disconnected func(worker string, conn uint64)
	ask          func(ctx context.Context, device string, send func(req core.ReqID)) (core.Reply, error)
	lookup       func(hash [32]byte) (string, bool, error)

	// The bounds each connection starts with, copied so a test may shrink them
	// before a connection opens; grace is how long close waits for the handlers.
	frameMax  int
	helloWait time.Duration
	pingEvery time.Duration
	pongWait  time.Duration
	grace     time.Duration

	// slots holds the current slot of each worker, serial the last serial
	// taken, and handlers one count per slot not yet released.
	mu       sync.Mutex
	closed   bool
	serial   uint64
	slots    map[string]*workerSlot
	handlers sync.WaitGroup
}

// newWorkerSet builds the part, with the layer's client, its request tracker
// and its host as the seams.
func newWorkerSet(l *Layer) *workerSet {
	w := &workerSet{
		l:         l,
		lg:        log.For("web", "part", "worker"),
		ask:       l.readReply,
		frameMax:  workerFrameMax,
		helloWait: workerHelloWait,
		pingEvery: workerPingEvery,
		pongWait:  workerPongWait,
		grace:     termCloseGrace,
		slots:     map[string]*workerSlot{},
	}
	w.lookup = func(hash [32]byte) (string, bool, error) { return l.host.WorkerByCredential(hash) }
	if l.client != nil {
		w.connected = l.client.WorkerConnected
		w.report = l.client.WorkerReport
		w.disconnected = l.client.WorkerDisconnected
	}
	return w
}

// reserve counts a connection of worker before the upgrade, and gives it the
// next serial. A worker that already holds a slot replaces it: the older slot
// ends as replaced, and the count does not change. It refuses (as a
// *statusError) while the part is closed or no listener runs (503) and, for a
// worker that holds no slot, past core.MaxWorkers (429). The caller must
// release the slot it gets.
func (w *workerSet) reserve(worker string) (*workerSlot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.l.rule.Load() == nil {
		return nil, errWorkersStopping
	}
	old := w.slots[worker]
	if old == nil && len(w.slots) >= core.MaxWorkers {
		return nil, errWorkersFull
	}
	w.serial++
	s := &workerSlot{worker: worker, serial: w.serial}
	w.slots[worker] = s
	w.handlers.Add(1)
	if old != nil {
		old.end(workerEndReplaced)
	}
	return s, nil
}

// release gives a slot back, once: the handler defers it. The worker's place
// is freed only when the slot is still the worker's current one, so a replaced
// connection's release leaves its successor in place.
func (w *workerSet) release(s *workerSlot) {
	w.mu.Lock()
	if w.slots[s.worker] == s {
		delete(w.slots, s.worker)
	}
	held := !s.released
	s.released = true
	w.mu.Unlock()
	if held {
		w.handlers.Done()
	}
}

// apply is the sink: each core.WorkerOrder goes to the connection of the worker
// it is for, and is dropped when that worker has none. Nothing here blocks.
func (w *workerSet) apply(evs []core.Event) {
	for _, ev := range evs {
		order, ok := ev.(core.WorkerOrder)
		if !ok {
			continue
		}
		w.mu.Lock()
		s := w.slots[order.Worker]
		w.mu.Unlock()
		if s != nil {
			s.order(order.Frame)
		}
	}
}

// endAll ends every slot with e and leaves the part open: the layer calls it
// when the listener rebinds, since the connections it holds are the old
// listener's. It is safe on a nil part.
func (w *workerSet) endAll(e termEnd) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.endLocked(e)
}

// endLocked ends every slot with e. w.mu is held.
func (w *workerSet) endLocked(e termEnd) {
	for _, s := range w.slots {
		s.end(e)
	}
}

// close refuses new slots, ends every slot as the daemon stopping, and waits up
// to the grace for the handlers to return, so each connection has written its
// closing frame before the listener closes. It is safe on a nil part and
// called twice.
func (w *workerSet) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	w.endLocked(workerEndStopping)
	w.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		defer w.l.recoverPanic("workers")
		defer close(finished)
		w.handlers.Wait()
	}()
	select {
	case <-finished:
	case <-time.After(w.grace):
		w.lg.Warn("web.workers_close_grace")
	}
}

// newConn builds the connection of slot for ws, whose credential hashes to
// hash. raw is the connection under ws, as recordHijack gives it. Its four
// closures make the model's requests as the slot's worker, with the slot's
// serial; revoked asks the host, and is true when the credential names no
// worker or another one.
func (w *workerSet) newConn(slot *workerSlot, hash [32]byte, ws *websocket.Conn, raw net.Conn) *workerConn {
	worker, serial := slot.worker, slot.serial
	c := newWorkerConn(ws, raw, worker, serial, w.l.recoverPanic, w.lg)
	c.frameMax, c.helloWait, c.pingEvery, c.pongWait = w.frameMax, w.helloWait, w.pingEvery, w.pongWait
	c.connect = func(ctx context.Context, h wire.Hello) ([]wire.Frame, error) {
		reply, err := w.ask(ctx, worker, func(req core.ReqID) { w.connected(worker, serial, h, req) })
		return reply.WorkerFrames, err
	}
	c.report = func(ctx context.Context, f wire.Frame) ([]wire.Frame, error) {
		reply, err := w.ask(ctx, worker, func(req core.ReqID) { w.report(worker, serial, f, req) })
		return reply.WorkerFrames, err
	}
	c.gone = func() { w.disconnected(worker, serial) }
	c.revoked = func() bool {
		who, ok, err := w.lookup(hash)
		if err != nil {
			// The store could not be read (remote.json left alone): that is
			// no revocation, and ending the connection would drop a job's
			// worker for a state that passes.
			return false
		}
		return !ok || who != worker
	}
	return c
}

// workerConnect answers GET /api/v1/worker/connect: the worker's WebSocket. It
// runs behind workerAuthed, so worker is an enrolled worker's ID, and checks
// no Origin: a worker is no browser, guard exempts its path, and the bearer
// credential authenticates it, so the library's own origin check is off.
// Everything that can be refused is refused before the upgrade, as JSON, and
// first of all a request that is not a WebSocket upgrade (426) or whose
// handshake Accept would refuse (400), then the slot (a stopping layer or no
// listener 503, past core.MaxWorkers 429). The slot is reserved before Accept
// and released when this handler returns; a second connection of the same
// worker replaces the first. After Accept the connection is the library's: its
// endings are close frames (workerEnd*), and the frames are never logged.
func (l *Layer) workerConnect(w http.ResponseWriter, r *http.Request, worker string) {
	a := actionLog{device: worker, worker: worker, name: "worker_connect"}
	if l.refuseHandshake(w, r, a) {
		return
	}
	hash, ok := workerBearerHash(r)
	if !ok {
		l.refuse(w, a, http.StatusUnauthorized, msgWorkerNotEnrolled)
		return
	}
	set := l.workerConns
	slot, err := set.reserve(worker)
	if err != nil {
		status, msg := errStatus(err)
		l.refuse(w, a, status, msg)
		return
	}
	defer set.release(slot)
	// Accept is handed the writer recordHijack gives, which keeps the
	// connection Accept hijacks: the connection closes it outright when its
	// close handshake outlasts closeWait.
	rw, hijacked := recordHijack(w)
	ws, err := websocket.Accept(rw, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		// The handshake was checked above and the origin check is off, so the
		// one failure left to Accept is a connection it cannot hijack, which it
		// has answered 500 itself.
		l.record(a, http.StatusInternalServerError, "the connection could not be hijacked: "+err.Error())
		return
	}
	conn := set.newConn(slot, hash, ws, hijacked())
	slot.attach(conn)
	l.record(a, http.StatusSwitchingProtocols, "ok")
	set.lg.Info("web.worker_open", "worker", worker, "conn", slot.serial)
	// The request's context is not used after Accept: the connection ends
	// itself, and run returns when it does.
	end := conn.run(context.Background())
	set.lg.Info("web.worker_close", "worker", worker, "conn", slot.serial, "reason", workerCloseReason(end))
}
