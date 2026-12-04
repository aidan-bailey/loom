package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/modserver"
	"github.com/aidan-bailey/loom/internal/web"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/tmux"
)

// ErrRunning is Serve's answer when a daemon already serves the global dir.
var ErrRunning = errors.New("a loom daemon is already running")

// ErrNotRunning is Stop's answer when no daemon serves the global dir.
var ErrNotRunning = errors.New("no loom daemon is running")

// Options configure Serve.
type Options struct {
	// GlobalDir is the global config dir the daemon serves.
	GlobalDir string
	// NewModel builds the model, not yet booted: Serve boots it once it
	// holds the lock, so no two models ever load one global dir. The notices
	// it returns (a registry that would not load, say) are kept for the
	// first client with the boot's.
	NewModel func() (*core.Model, []core.Notice, error)
	// Build names this binary in the lock record (rpc.Build).
	Build string
	// Tmux is the tmux server the model's sessions run on (its socket's
	// path; TmuxServer chooses it), which the daemon's hello names so its
	// clients use it too, and its record so the next daemon keeps it. The
	// caller pins it for this process first (tmux.UseServer).
	Tmux string
	// Stop is closed to stop the daemon gracefully (on SIGTERM, from
	// `loom serve stop` or a newer loom replacing it).
	Stop <-chan struct{}
	// LockWait is how long to wait for a lock held by no live loom process
	// (a client's ReadRecord probing it, say); one a live daemon holds is
	// ErrRunning at once (acquire). 0 means 5s.
	LockWait time.Duration
	// QuiesceTimeout bounds the wait for in-flight lifecycle jobs when
	// stopping (core.Loop.Quiesce). 0 means 30s.
	QuiesceTimeout time.Duration
	// WatchInterval is how often the daemon checks its socket file still
	// exists (a runtime dir removed at logout, a tmp cleaner) and listens
	// again if not. 0 means 2s: a client gives up on a silent daemon after
	// seconds, and a check is one Lstat.
	WatchInterval time.Duration
	// Serving, when set, is called once the daemon listens: a test seam.
	Serving func(loop *core.Loop, socket string)
}

// Serve runs globalDir's daemon until o.Stop is closed (it then says bye to
// every client, stops listening, waits for in-flight lifecycle jobs while
// their replies still reach the clients, saves every workspace, closes the
// connections and returns nil) or the model is gone (a panic: it returns
// that error, saying no bye and saving nothing, since the model's state is
// unknown, and its clients reconnect as after a crash). In order: it takes the lock (ErrRunning when
// another daemon holds it), boots the model, keeps the boot's notices for
// the first client, starts the loop and its tick, listens on its socket
// (SocketPath, mode 0600, recorded in the lock), and serves every
// connection with an rpc.Server. It listens only once booted, so a socket
// that answers is a daemon that is ready. It also serves the loom mod's API
// (internal/modserver) on ModSocketPath(socket) when that fits, having named
// it for launches (session.SetModSocket) before the boot; a mod socket it
// can't listen on costs only the mod. Last it starts the web layer
// (internal/web), a client of its own server that listens only when web.json
// enables the web, and closes it first when stopping, before the bye; a layer
// that can't start costs only the web.
func Serve(o Options) error {
	if o.LockWait == 0 {
		o.LockWait = 5 * time.Second
	}
	if o.QuiesceTimeout == 0 {
		o.QuiesceTimeout = 30 * time.Second
	}
	if o.WatchInterval == 0 {
		o.WatchInterval = 2 * time.Second
	}
	rec := self(o.Build)
	rec.Tmux = o.Tmux
	lock, holder, err := acquire(o.GlobalDir, rec, o.LockWait)
	if errors.Is(err, ErrHeld) {
		if holder.IsPreDaemon() {
			return fmt.Errorf("a loom from before the daemon is running (%s): quit it first", holder)
		}
		// A daemon, maybe still booting: two clients started one each.
		return fmt.Errorf("%w (%s)", ErrRunning, holder)
	}
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	// Where to listen is settled before the boot, which sweeps sessions and
	// relaunches agents: a host with nowhere to put the socket fails here,
	// having touched nothing.
	socket, err := SocketPath(o.GlobalDir)
	if err != nil {
		return err
	}
	// The loom mod's socket is settled before the boot too: the boot
	// relaunches agents, whose launches name it (session.SetModSocket).
	// Windows serves no mod.
	modSocket := ""
	if runtime.GOOS != "windows" {
		modSocket = ModSocketPath(socket)
	}
	session.SetModSocket(modSocket)
	defer session.SetModSocket("")
	// The memory syncer notifies through the loop once it exists; what it
	// warns of before that (the boot's first sync) is held and shown then.
	// Closed after the loop stops: its worker may be waiting on a notice,
	// which a stopped loop drops.
	relay := &noticeRelay{}
	syncer := startMemorySync(o.GlobalDir, relay.notify)
	if syncer != nil {
		defer syncer.Close()
		// Launches ask it for their memory dir; the boot relaunches agents.
		// Never a typed nil: a launch calls the non-nil interface.
		session.SetMemorySync(syncer)
		defer session.SetMemorySync(nil)
	}
	model, kept, err := o.NewModel()
	if err != nil {
		return fmt.Errorf("build the model: %w", err)
	}
	if syncer != nil { // never a typed nil: the model calls a non-nil interface
		model.UseMemorySync(syncer)
	}
	notices := model.Boot()
	loop := core.Start(model)
	srv := rpc.NewServer(loop)
	srv.SetTmux(o.Tmux)
	srv.Keep(kept...)
	for _, ev := range notices {
		if n, ok := ev.(core.Notice); ok {
			srv.Keep(n)
		}
	}
	// From here on the syncer's warnings go to the loop; those it raised
	// before are kept for the first client, with the boot's.
	for _, text := range relay.attach(loop) {
		srv.Keep(core.Notice{Info: text})
	}
	loop.Begin()

	l := &listener{globalDir: o.GlobalDir, path: socket, srv: srv, lock: lock, rec: rec}
	if err := l.listen(); err != nil {
		srv.Close()
		loop.Stop()
		return err
	}
	// The record is how every client finds the daemon: one it can't write
	// leaves a daemon nobody can reach or stop, so it is no daemon at all.
	if err := l.record(); err != nil {
		l.close()
		srv.Close()
		loop.Stop()
		l.remove()
		return err
	}
	log.For("serve").Info("serve.listening", "socket", socket, "pid", rec.PID, "build", o.Build, "tmux", o.Tmux)
	var mods *modserver.Server
	if modSocket != "" {
		if mods, err = modserver.Listen(modSocket, loop, modserver.DefaultHold); err != nil {
			// Not fatal: launches go without the mod from now on, and the ones
			// the boot made turn absent after their grace.
			log.For("serve").Warn("serve.mod_listen_failed", "err", err)
			session.SetModSocket("")
			mods = nil
		}
	}
	mw := &modWatch{srv: mods, path: modSocket}
	layer := startWeb(srv, loop, rec)
	if o.Serving != nil {
		o.Serving(loop, socket)
	}

	watch := time.NewTicker(o.WatchInterval)
	defer watch.Stop()
	for {
		select {
		case <-o.Stop:
			log.For("serve").Info("serve.stopping")
			// The web layer goes first: its streams hear their own bye and its
			// listener closes before any client is told the daemon is stopping,
			// so no request of a phone reaches the loop while it quiesces.
			closeWeb(layer)
			srv.Bye()    // every client hears it first, and nothing new is taken
			l.close()    // no new connections
			mods.Close() // every held poll hears 503; the mods reconnect to the next daemon
			// What the mods held is settled, now that no mod can take it;
			// the jobs in flight finish and publish their replies to the
			// connections still open; then every workspace is saved. A model
			// that failed but has not been published yet must not be waited
			// on or saved: its state is unknown (stopModel).
			if err := stopModel(loop, o.QuiesceTimeout); err != nil {
				log.For("serve").Error("serve.save_failed", "err", err)
			}
			srv.Close() // a last publish, each connection flushed, then closed
			loop.Stop()
			l.remove()
			log.For("serve").Info("serve.stopped")
			return nil
		case <-srv.Fatal():
			fatal := srv.FatalError()
			log.For("serve").Error("serve.model_gone", "err", fatal)
			l.close()
			mods.Close()
			closeWeb(layer)
			srv.Close()
			loop.Stop()
			l.remove()
			return fmt.Errorf("the model failed, and the daemon stops: %w", fatal)
		case <-watch.C:
			l.watch()
			mw.watch(l.socketPath())
		}
	}
}

// stopModel readies the model to stop: it settles what the loom mods held
// (Loop.ModsStop: the mod server has closed, and a first prompt or a
// script's message no mod took is pasted instead, by a job), waits for
// in-flight lifecycle jobs (Loop.Quiesce), then saves every workspace the
// model serves. A failure is returned, not retried: the daemon is going,
// and the records it could not write keep their last saved state. A model
// that already failed re-raises its panic on the first call; that is
// returned too, with nothing saved, since its state is unknown.
func stopModel(loop *core.Loop, timeout time.Duration) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the model had failed; nothing saved: %v", r)
		}
	}()
	loop.ModsStop()
	if !loop.Quiesce(timeout) {
		log.For("serve").Warn("serve.stopped_with_jobs_in_flight")
	}
	return loop.SaveForQuit()
}

// startWeb starts the web layer (internal/web) as a client of the daemon's
// own server, with the loop as its host. The layer listens only when web.json
// enables the web, so a daemon with the web off pays one idle connection. One
// that can't start is logged and costs only the web: it returns nil, which
// Close accepts.
func startWeb(srv *rpc.Server, loop *core.Loop, rec Record) *web.Layer {
	layer, err := web.Start(web.Options{Server: srv, Host: loop, Hostname: rec.Host, Build: rec.Build})
	if err != nil {
		log.For("serve").Warn("serve.web_start_failed", "err", err)
		return nil
	}
	return layer
}

// closeWeb closes the web layer on every path out of Serve. It is a variable
// so a test can hold the close and look at what the daemon has done by then.
var closeWeb = func(l *web.Layer) { l.Close() }

// listener is the daemon's socket, the goroutine accepting on it, and the
// lock record that names it.
type listener struct {
	globalDir string
	srv       *rpc.Server
	lock      *Lock
	rec       Record

	mu   sync.Mutex
	path string
	ln   net.Listener
	// file is the socket file as listened on, to tell it from one put in
	// its place (os.SameFile); nil until it listens.
	file os.FileInfo
	// lost is set while the socket can't be listened on again: its failure
	// is logged once, not at every watch.
	lost bool
}

// record writes the lock record naming the socket now listened on.
func (l *listener) record() error {
	l.mu.Lock()
	l.rec.Socket = l.path
	rec := l.rec
	l.mu.Unlock()
	return l.lock.Write(rec)
}

// listen binds the socket, replacing a stale file a dead daemon left (the
// lock, which this process holds, proves no live one uses it), makes it
// private (net.Listen follows the umask), and accepts on it.
func (l *listener) listen() error {
	l.mu.Lock()
	path := l.path
	l.mu.Unlock()
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", path, err)
	}
	// Closing would unlink the path whatever file is there by then (one put
	// in its place, once the watch has listened again): remove checks the
	// inode first, so it alone deletes.
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return fmt.Errorf("make %s private: %w", path, err)
	}
	l.mu.Lock()
	l.ln, l.file = ln, stat(path)
	l.mu.Unlock()
	go l.accept(ln)
	return nil
}

// accept serves every connection ln accepts, until ln closes. Any other
// error (too many open files, say) is waited out: returning would leave a
// daemon that listens but never accepts, which no watch would notice.
func (l *listener) accept(ln net.Listener) {
	backoff := 10 * time.Millisecond
	for {
		nc, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			log.For("serve").Warn("serve.accept_failed", "err", err)
			time.Sleep(backoff)
			backoff = min(2*backoff, time.Second)
			continue
		}
		backoff = 10 * time.Millisecond
		l.srv.Serve(nc)
	}
}

// watch listens again when the socket file is gone or replaced: a runtime
// dir removed at the last logout, or a tmp cleaner, would otherwise leave a
// daemon no client can reach, holding the lock that stops another starting.
//
// The socket goes wherever SocketPath finds a place now, which is another
// one while its dir is gone (a runtime dir removed at logout), and the
// record is rewritten to name it.
func (l *listener) watch() {
	l.mu.Lock()
	file, path, lost := l.file, l.path, l.lost
	l.mu.Unlock()
	if !lost && sameFile(file, path) {
		return
	}
	if !lost {
		log.For("serve").Warn("serve.socket_gone", "socket", path)
	}
	l.close()
	next, err := SocketPath(l.globalDir)
	if err == nil {
		l.mu.Lock()
		l.path = next
		l.mu.Unlock()
		err = l.listen()
	}
	if err == nil {
		err = l.record()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		if !l.lost {
			log.For("serve").Error("serve.relisten_failed", "err", err)
		}
		l.lost = true
		return
	}
	if l.lost || next != path {
		log.For("serve").Info("serve.listening_again", "socket", next)
	}
	l.lost = false
}

// socketPath is the path the daemon listens on now: watch may move it.
func (l *listener) socketPath() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path
}

// modWatch keeps the mod socket beside the daemon's own: listened again when
// its file is gone or replaced, and moved when the daemon's socket moves
// (modserver.Server.Watch). New launches name where it is now
// (session.SetModSocket); running ones keep the path they were launched
// with, and on a move their links turn absent (core.ModPollTimeout), as
// before. A failure is logged once, and names no socket until one listens
// again.
type modWatch struct {
	srv  *modserver.Server // nil: no mod served (Windows, a path too long, a failed first listen)
	path string            // where it listens, as last named to launches
	lost bool
}

// watch has the mod server listen beside socket, the daemon's socket now.
func (w *modWatch) watch(socket string) {
	if w.srv == nil {
		return
	}
	want := ModSocketPath(socket)
	err := errors.New("its path would be too long for a unix socket")
	if want != "" {
		err = w.srv.Watch(want)
	}
	if err != nil {
		if !w.lost {
			log.For("serve").Error("serve.mod_relisten_failed", "socket", want, "err", err)
			session.SetModSocket("")
		}
		w.lost = true
		return
	}
	if w.lost || want != w.path {
		log.For("serve").Info("serve.mod_listening_again", "socket", want)
		session.SetModSocket(want)
	}
	w.lost, w.path = false, want
}

// close stops accepting; connections already served stay open.
func (l *listener) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ln != nil {
		_ = l.ln.Close()
		l.ln = nil
	}
}

// remove deletes the socket file, if it is still this daemon's.
func (l *listener) remove() {
	l.mu.Lock()
	file, path := l.file, l.path
	l.mu.Unlock()
	if sameFile(file, path) {
		_ = os.Remove(path)
	}
}

// stat is path's file info, nil when it can't be read.
func stat(path string) os.FileInfo {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	return info
}

// sameFile reports whether path is still the file listened on, not gone
// or another put in its place.
func sameFile(file os.FileInfo, path string) bool {
	now := stat(path)
	return file != nil && now != nil && os.SameFile(file, now)
}

// signalStop asks the process pid to stop gracefully: Serve's caller turns
// SIGTERM into a closed Stop. pid must be a `loom serve` (servesLoom). A
// test seam.
var signalStop = func(pid int) error {
	if !servesLoom(pid) {
		return fmt.Errorf("process %d is not a loom daemon", pid)
	}
	return terminate(pid)
}

// servesLoom reports whether process pid may be a loom daemon: one whose
// arguments include "serve". A record read at the wrong moment, or left by
// a daemon that died and whose pid was reused, must never get another
// process of the user's signalled. Where the process table can't be read
// (no /proc), it can't tell, and says yes.
func servesLoom(pid int) bool {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist) || !procMounted()
	}
	return slices.Contains(strings.Split(string(cmdline), "\x00"), "serve")
}

// procMounted reports whether /proc lists processes here.
func procMounted() bool {
	_, err := os.Stat("/proc/self/cmdline")
	return err == nil
}

// Stop stops globalDir's daemon gracefully and waits, up to timeout, until
// its process has exited. It signals the pid its lock record names rather
// than asking over the socket, so it works whatever protocol the daemon
// speaks (a newer loom replacing an older daemon). ErrNotRunning when no
// daemon holds the lock; a loom from before the daemon holding it is left
// alone.
func Stop(globalDir string, timeout time.Duration) error {
	return stop(globalDir, 0, timeout)
}

// StopPID is Stop for the daemon that is process pid: the one a client
// dialed and found older than itself. When the lock is free by now, or
// another process holds it, it signals nothing and returns ErrNotRunning:
// that daemon has gone, and the one holding the lock now (another client
// may have just started it, replacing the same old daemon) is not the one
// compared.
func StopPID(globalDir string, pid int, timeout time.Duration) error {
	if pid <= 0 {
		return fmt.Errorf("the daemon's lock record names no process")
	}
	return stop(globalDir, pid, timeout)
}

// stop is Stop, for the daemon that is process only when only is not 0.
func stop(globalDir string, only int, timeout time.Duration) error {
	rec, held := ReadRecord(globalDir)
	// For StopPID, the daemon it names has gone too when its process has,
	// though its record stays while another process holds the lock a
	// moment (a client's probe, the next daemon before it writes its own).
	if !held || only != 0 && (rec.PID != only || !alive(only)) {
		return ErrNotRunning
	}
	if rec.IsPreDaemon() {
		return fmt.Errorf("the lock is held by a loom from before the daemon (%s): quit it first", rec)
	}
	if rec.PID <= 0 {
		return fmt.Errorf("the daemon's lock record names no process")
	}
	if host, _ := os.Hostname(); rec.Host != "" && rec.Host != host {
		return fmt.Errorf("the loom daemon runs on %s, not this host: stop it there", rec.Host)
	}
	if err := signalStop(rec.PID); err != nil {
		return fmt.Errorf("stop the loom daemon (%s): %w", rec, err)
	}
	deadline := time.Now().Add(timeout)
	for {
		// Stopped once its process is gone. The lock may be held again by
		// then: a client may have started a daemon of its own.
		if cur, held := ReadRecord(globalDir); !held || cur.PID > 0 && cur.PID != rec.PID || !alive(rec.PID) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("the loom daemon (%s) did not stop within %s: see serve.log", rec, timeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TmuxServer is the tmux server a daemon for globalDir is to use (its
// socket's path): the last daemon's (its record's Tmux) while that server
// still runs, else the one this process's environment selects
// (tmux.ResolveServer). A daemon started from another environment (an ssh
// login without TMUX_TMPDIR, a client inside another tmux server, a newer
// loom replacing an older daemon) must find the agents where they run: on
// another server it would find every session dead and relaunch each agent
// there, two to a worktree.
func TmuxServer(globalDir string) (string, error) {
	if prev, _ := ReadRecord(globalDir); prev.Tmux != "" && tmux.ServerRunning(prev.Tmux) {
		return prev.Tmux, nil
	}
	return tmux.ResolveServer()
}
