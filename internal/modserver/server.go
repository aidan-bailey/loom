// Package modserver serves the loom mod's HTTP API (session/claudemod) on the
// daemon's mod socket: POST /v<n>/hello, GET /v<n>/inbox (a long poll, which
// carries the mod's turn state) and POST /v<n>/events, for the dialogs the
// phone can answer POST /v<n>/asks, GET /v<n>/answer (a long poll) and POST
// /v<n>/asks/close, POST /v<n>/calls for the Bash calls the mod reports, and
// POST /v<n>/commands for Claude's slash commands as they change, n being
// claudemod.Version, each naming the launch the mod runs in. It holds no
// state: every request goes to the model through core.ModHost.
package modserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session/claudemod"
)

// DefaultHold is how long an empty inbox poll is held before it answers 204.
// Claude's host aborts a fetch at 30 s (plan package A measured a 29 s hold
// succeed and every longer one abort at 30 s), so the hold stays 5 s under
// that, leaving room for a slow loop and the mod's own round trip.
const DefaultHold = 24 * time.Second

// maxBody caps a request's body.
const maxBody = 1 << 20

// Server is the mod socket's HTTP server.
type Server struct {
	host     core.ModHost
	hold     time.Duration
	http     *http.Server
	stopping chan struct{}
	once     sync.Once

	// mu guards the socket it listens on now: Watch moves it.
	mu sync.Mutex
	// path is the socket's path, ln its listener, and file the socket file
	// as listened on, to tell it from one put in its place (os.SameFile).
	path   string
	ln     net.Listener
	file   os.FileInfo
	closed bool
}

// route is method's pattern for path under the API version the module
// speaks: the module builds its URLs from the same Version, so a bump moves
// both.
func route(method, path string) string {
	return fmt.Sprintf("%s /v%d%s", method, claudemod.Version, path)
}

// Listen serves the mod's API on a unix socket at path (mode 0600; a stale
// file there is replaced), with host behind it and empty polls held for hold.
// Once it listens it tells host (ModsServing): no mod could reach the daemon
// before, so every launch's grace runs from then at the earliest.
func Listen(path string, host core.ModHost, hold time.Duration) (*Server, error) {
	ln, file, err := listenPrivate(path)
	if err != nil {
		return nil, err
	}
	s := &Server{host: host, hold: hold, path: path, ln: ln, file: file, stopping: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc(route("POST", "/hello"), s.hello)
	mux.HandleFunc(route("GET", "/inbox"), s.inbox)
	mux.HandleFunc(route("POST", "/events"), s.events)
	mux.HandleFunc(route("POST", "/asks"), s.asks)
	mux.HandleFunc(route("GET", "/answer"), s.answerPoll)
	mux.HandleFunc(route("POST", "/asks/close"), s.askClosed)
	mux.HandleFunc(route("POST", "/calls"), s.calls)
	mux.HandleFunc(route("POST", "/commands"), s.commands)
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go s.serve(ln)
	host.ModsServing()
	return s, nil
}

// listenPrivate listens on a unix socket at path, replacing a stale file
// there (the daemon's lock proves no live daemon uses it), mode 0600, and
// returns the socket file as listened on. Closing the listener leaves the
// path alone: only the server removes it, and only while it is still its own
// (removeOwn).
func listenPrivate(path string) (net.Listener, os.FileInfo, error) {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, fmt.Errorf("modserver: listen on %s: %w", path, err)
	}
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, nil, fmt.Errorf("modserver: make %s private: %w", path, err)
	}
	return ln, stat(path), nil
}

// serve serves ln until it closes: a listener Watch replaced closes, which is
// no failure, and so does every listener at Close.
func (s *Server) serve(ln net.Listener) {
	err := s.http.Serve(ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		log.For("modserver").Error("modserver.serve_failed", "err", err)
	}
}

// Watch keeps the socket at path: it listens again when the socket file it
// listens on is gone or replaced (a tmp cleaner, a runtime dir removed at the
// last logout), or when path is not where it listens (the daemon's own socket
// moved, and the mod socket goes beside it). An intact socket at path is left
// alone. A new listener serves through the same http.Server, the old one
// closes (connections it accepted stay open), and the model hears the mod is
// served again (ModsServing), since no mod could reach it meanwhile. It
// returns the listen's error, keeping the old listener; it does nothing after
// Close.
func (s *Server) Watch(path string) error {
	s.mu.Lock()
	if s.closed || path == s.path && sameFile(s.file, s.path) {
		s.mu.Unlock()
		return nil
	}
	ln, file, err := listenPrivate(path)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	old, oldPath, oldFile := s.ln, s.path, s.file
	s.ln, s.path, s.file = ln, path, file
	_ = old.Close()
	if oldPath != path {
		removeOwn(oldFile, oldPath)
	}
	go s.serve(ln)
	s.mu.Unlock()
	s.host.ModsServing()
	return nil
}

// Close ends every held poll with 503, stops serving and removes the socket,
// if it is still its own. It is idempotent, and a no-op on nil.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		file, path := s.file, s.path
		s.mu.Unlock()
		close(s.stopping)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.http.Shutdown(ctx)
		removeOwn(file, path)
	})
}

// stat is path's file info, nil when it can't be read.
func stat(path string) os.FileInfo {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	return info
}

// sameFile reports whether path is still the socket file listened on, not
// gone or another put in its place.
func sameFile(file os.FileInfo, path string) bool {
	now := stat(path)
	return file != nil && now != nil && os.SameFile(file, now)
}

// removeOwn removes path when it is still the socket file listened on.
func removeOwn(file os.FileInfo, path string) {
	if sameFile(file, path) {
		_ = os.Remove(path)
	}
}

type helloBody struct {
	Launch string `json:"launch"`
	core.ModHello
}

type eventsBody struct {
	Launch string          `json:"launch"`
	Events []core.ModEvent `json:"events"`
}

type inboxBody struct {
	Messages []core.ModMessage `json:"messages"`
}

type askBody struct {
	Launch string `json:"launch"`
	Poller string `json:"poller"`
	core.ModAsk
}

type askClosedBody struct {
	Launch string `json:"launch"`
	Poller string `json:"poller"`
	Ask    string `json:"ask"`
	How    string `json:"how"`
}

type callBody struct {
	Launch string       `json:"launch"`
	Poller string       `json:"poller"`
	Call   core.ModCall `json:"call"`
	Ended  bool         `json:"ended"`
}

type commandsBody struct {
	Launch   string            `json:"launch"`
	Poller   string            `json:"poller"`
	Commands []core.ModCommand `json:"commands"`
}

func (s *Server) hello(w http.ResponseWriter, r *http.Request) {
	var b helloBody
	if decode(w, r, &b) {
		answer(w, s.host.ModHello(b.Launch, b.ModHello))
	}
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	var b eventsBody
	if decode(w, r, &b) {
		answer(w, s.host.ModEvents(b.Launch, b.Events))
	}
}

// inbox answers the messages waiting for the launch at once, or holds the
// poll until something may have changed (204), the hold ends (204) or the
// daemon stops (503). A poll from a mod that reports turns carries its main
// loop's turn state (busy=1 or 0, and its sequence number turn), which the
// model takes first (ModTurn), so a turn's end it reports releases what was
// held into this answer; a turn that is no number is 400.
func (s *Server) inbox(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Has("turn") {
		turn, err := strconv.ParseInt(q.Get("turn"), 10, 64)
		if err != nil {
			http.Error(w, "bad request: turn: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.host.ModTurn(q.Get("launch"), q.Get("poller"), q.Get("busy") == "1", turn); err != nil {
			answer(w, err)
			return
		}
	}
	msgs, wake, err := s.host.ModInbox(q.Get("launch"), q.Get("poller"))
	switch {
	case err != nil:
		answer(w, err)
	case wake == nil:
		http.Error(w, "the loom daemon is stopping", http.StatusServiceUnavailable)
	case len(msgs) > 0:
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(inboxBody{Messages: msgs})
	default:
		s.holdUntil(w, r, wake)
	}
}

func (s *Server) asks(w http.ResponseWriter, r *http.Request) {
	var b askBody
	if decode(w, r, &b) {
		answer(w, s.host.ModAsk(b.Launch, b.Poller, b.ModAsk))
	}
}

func (s *Server) askClosed(w http.ResponseWriter, r *http.Request) {
	var b askClosedBody
	if decode(w, r, &b) {
		answer(w, s.host.ModAskClosed(b.Launch, b.Poller, b.Ask, b.How))
	}
}

// calls takes a Bash call the mod reports starting or ended (subagent job
// results spec §6).
func (s *Server) calls(w http.ResponseWriter, r *http.Request) {
	var b callBody
	if decode(w, r, &b) {
		answer(w, s.host.ModCall(b.Launch, b.Poller, b.Call, b.Ended))
	}
}

// commands takes the slash commands the mod lists after its hello, whenever
// Claude's list changes.
func (s *Server) commands(w http.ResponseWriter, r *http.Request) {
	var b commandsBody
	if decode(w, r, &b) {
		answer(w, s.host.ModCommands(b.Launch, b.Poller, b.Commands))
	}
}

// answerPoll answers an ask's answer at once, or holds the poll until it may
// have come (204), the hold ends (204) or the daemon stops (503).
func (s *Server) answerPoll(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	payload, wake, err := s.host.ModAnswer(q.Get("launch"), q.Get("poller"), q.Get("ask"))
	switch {
	case err != nil:
		answer(w, err)
	case payload != nil:
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write(payload)
	case wake == nil:
		http.Error(w, "the loom daemon is stopping", http.StatusServiceUnavailable)
	default:
		s.holdUntil(w, r, wake)
	}
}

// holdUntil holds a poll until wake closes (204), the hold ends (204), the
// daemon stops (503) or the client leaves.
func (s *Server) holdUntil(w http.ResponseWriter, r *http.Request, wake <-chan struct{}) {
	hold := time.NewTimer(s.hold)
	defer hold.Stop()
	select {
	case <-wake:
		w.WriteHeader(http.StatusNoContent)
	case <-hold.C:
		w.WriteHeader(http.StatusNoContent)
	case <-s.stopping:
		http.Error(w, "the loom daemon is stopping", http.StatusServiceUnavailable)
	case <-r.Context().Done():
	}
}

// decode reads r's JSON body, at most maxBody bytes, into v, and answers 400
// when it can't.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// answer answers a call the model took: 204, 400 for an ask the model can't
// hold, 404 for a launch no session holds or an ask the model doesn't know
// (the mod posts it again), 409 for a poll a newer module instance
// superseded (it stops polling), 410 for an ask that closed (it stops
// waiting), 500 for anything else.
func answer(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, core.ErrModBadAsk):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, core.ErrModUnknownLaunch), errors.Is(err, core.ErrModUnknownAsk):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, core.ErrModAskClosed):
		http.Error(w, err.Error(), http.StatusGone)
	case errors.Is(err, core.ErrModSuperseded):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		log.For("modserver").Error("modserver.request_failed", "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
