// Package cli holds the `loom workspace` and `loom account` subcommands,
// which are clients of the loom daemon (daemon stage 3C+4), and the daemon
// half of `loom reset` (Reset).
//
// Each command joins the daemon as the TUI does (Join, which main sets:
// the daemon is started when none runs, the newer build wins, and a loom
// inside loom never replaces it, using an older one of its protocol as it
// is), makes its request, prints the answer and
// exits. The daemon owns the workspace and account registries while it
// runs, so every change goes through it and it serves the result at once:
// a workspace added is served, one removed is unloaded, one renamed keeps
// its ID. What a command reads of its own environment (the shell's
// CLAUDE_CONFIG_DIR, a credential override, the working directory) stays
// its own, and `account login` runs Claude's interactive login in its own
// terminal. `workspace migrate` is the exception: it lives in cmd and
// writes state.json directly, under the lock.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/spf13/cobra"
)

// Join connects to the loom daemon, starting one when none runs, as the
// TUI's startup join does: the newer build wins (an older daemon is
// replaced, a newer one refuses this loom; inside loom an older one of this
// protocol is used as it is, saying so on stderr), and the client uses the
// daemon's tmux server from then on. main sets it; tests serve a model in
// process.
var Join func() (*rpc.Client, error)

// Dial connects to the loom daemon only when one runs (daemon.ErrNoDaemon
// otherwise), never starting or replacing one, and takes any build that
// speaks this protocol (*rpc.MismatchError otherwise): for the commands an
// agent's hook runs, which must cost a missing daemon nothing, and for a job
// follower that lost the daemon (reach). main sets it; tests serve a model
// in process.
var Dial func() (*rpc.Client, error)

// OlderDaemon describes the daemon a client reached when its build is older
// than this loom's, and is "" otherwise. Inside loom an older daemon is used
// as it is (Join), so a method only this build knows fails with
// CodeUnsupported, which withDaemon explains with it (unknownToDaemon). main
// sets it; nil leaves those errors as they are.
var OlderDaemon func(*rpc.Client) string

// accountWait bounds a command's wait for a round the daemon runs for it
// (an accounts refresh, a usage probe): its answer is printed as the
// daemon has it then.
var accountWait = 10 * time.Second

// client is a command's connection to the daemon.
type client struct {
	*rpc.Client
	// errOut hears the notices the daemon gives this connection.
	errOut io.Writer
	// ctx ends a wait (await) early: the command's context, which
	// `session new` cancels on an interrupt.
	ctx context.Context
}

// losesWork names a daemon whose hello doesn't say that its kill keeps work
// and its landing overwrites no ignored file (rpc.Hello.KeepsWork), one from
// before both did; it is "" for any other. Inside loom such a daemon is used as
// it is.
func (d *client) losesWork() string {
	if d.Peer().KeepsWork {
		return ""
	}
	if OlderDaemon != nil {
		if older := OlderDaemon(d.Client); older != "" {
			return older
		}
	}
	return "the loom daemon is older than this loom"
}

// joinError is withDaemon's error when it could not join the daemon, so
// nothing was sent; it reads as its cause.
type joinError struct{ err error }

func (e *joinError) Error() string { return e.err.Error() }

func (e *joinError) Unwrap() error { return e.err }

// withDaemon joins the daemon (Join), runs fn with the client and closes
// it, or the one fn holds at its end: a job follower gets a new one after a
// loss (reach). A join that fails is a *joinError, and fn does not run. The
// notices the daemon gives this connection are written to the command's
// stderr: a command is a client like any TUI, so it can be the first to
// connect, and the daemon then hands it the notices kept for the first
// client (its boot's).
func withDaemon(cmd *cobra.Command, fn func(c *client) error) error {
	return withClient(cmd, func() (*rpc.Client, error) { return Join() }, fn)
}

// withClient is withDaemon with join making the call of Join.
func withClient(cmd *cobra.Command, join func() (*rpc.Client, error), fn func(c *client) error) error {
	if Join == nil {
		return &joinError{err: errors.New("loom: no way to reach the loom daemon")}
	}
	rc, err := join()
	if err != nil {
		return &joinError{err: err}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	c := &client{Client: rc, errOut: cmd.ErrOrStderr(), ctx: ctx}
	defer func() { c.Close() }()
	err = fn(c)
	c.events()
	return unknownToDaemon(c.Client, err)
}

// unknownToDaemon is err, explained when it is the daemon's answer to a
// method it does not know (CodeUnsupported) and the daemon is an older
// build (OlderDaemon): only a restart from outside loom upgrades it. An
// error it explained already is left as it is: a wait (await) explains
// the failure of a request answered by a Reply, withDaemon any other.
func unknownToDaemon(rc *rpc.Client, err error) error {
	var w *core.WireError
	var done *olderDaemonError
	if OlderDaemon == nil || errors.As(err, &done) || !errors.As(err, &w) || w.Code != core.CodeUnsupported {
		return err
	}
	older := OlderDaemon(rc)
	if older == "" {
		return err
	}
	return &olderDaemonError{older: older, err: err}
}

// olderDaemonError is a method an older daemon does not know, explained.
type olderDaemonError struct {
	older string
	err   error
}

func (e *olderDaemonError) Error() string {
	return fmt.Sprintf("%s, which does not know this command (%v); it is upgraded when it is restarted from outside loom", e.older, e.err)
}

func (e *olderDaemonError) Unwrap() error { return e.err }

// events returns the events that arrived since the last call, the state
// events first (the client's Sync), having written each Notice to errOut.
// A Notice naming a request (Req) is one of this command's own, which the
// daemon routes to it alone: it is returned, not written, so the command
// reports it with its request's outcome and never twice.
func (c *client) events() []core.Event {
	var out []core.Event
	for _, ev := range c.Sync() {
		n, ok := ev.(core.Notice)
		switch {
		case !ok:
			out = append(out, ev)
		case n.Req != 0:
			out = append(out, ev)
		case n.Err != nil:
			fmt.Fprintf(c.errOut, "loom: %v\n", n.Err)
		case n.Info != "":
			fmt.Fprintf(c.errOut, "loom: %s\n", n.Info)
		}
	}
	return out
}

// await waits until done holds, for up to timeout (0: for as long as the
// daemon is reachable), or until the command's context ends (its error).
// done is asked once at once and again with each batch of events that
// arrives (events, which writes the notices). It reports whether done
// held, and the client's loss of the daemon.
func (c *client) await(timeout time.Duration, done func([]core.Event) bool) (bool, error) {
	var expired <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		expired = t.C
	}
	for {
		if done(c.events()) {
			return true, nil
		}
		if err := c.Err(); err != nil {
			return false, fmt.Errorf("lost the loom daemon: %w", err)
		}
		if err := c.Unsupported(); err != nil {
			// A Reply to a method the daemon does not know never comes.
			return false, unknownToDaemon(c.Client, err)
		}
		if err := c.ctx.Err(); err != nil {
			return false, err
		}
		select {
		case <-c.Wakes():
		case <-expired:
			return false, nil
		case <-c.ctx.Done():
			return false, c.ctx.Err()
		}
	}
}

// awaitReply waits for the Reply to req, the request this command sent.
func (c *client) awaitReply(req core.ReqID) (core.Reply, error) {
	var reply core.Reply
	_, err := c.await(0, func(events []core.Event) bool {
		for _, ev := range events {
			if r, ok := ev.(core.Reply); ok && r.Req == req {
				reply = r
				return true
			}
		}
		return false
	})
	return reply, err
}

// awaitStart waits for the start the Create req asked for. A refused
// Create is its Reply's Err; then either the start's Started (the daemon
// sends it once the initial prompt is sent) or the errors it reports for
// the request end the wait: a failed start notices its error, and its
// save's first (deliverStart), by which time the daemon has removed the
// instance. One loop waits for all three, since a batch can hold more
// than one (startWait).
func (c *client) awaitStart(req core.ReqID) (core.Started, error) {
	w := &startWait{req: req, errOut: c.errOut}
	_, err := c.await(0, w.see)
	switch {
	case err != nil:
		return core.Started{}, err
	case len(w.errs) > 0:
		return core.Started{}, errors.Join(w.errs...)
	}
	return w.started, nil
}

// startWait is what awaitStart has heard of the start req asked for. A
// notice naming req that carries no error is written to errOut, as is a
// first prompt the start did not send (Started.PromptNotSent).
type startWait struct {
	req     core.ReqID
	errOut  io.Writer
	started core.Started
	ok      bool
	errs    []error
}

// see takes one batch of events and reports whether the wait is over.
func (w *startWait) see(events []core.Event) bool {
	for _, ev := range events {
		switch e := ev.(type) {
		case core.Reply:
			if e.Req == w.req && e.Err != nil {
				w.errs = append(w.errs, e.Err)
			}
		case core.Started:
			if e.Req == w.req {
				w.started, w.ok = e, true
				if notice := e.PromptNotSentNotice(); notice != "" {
					fmt.Fprintf(w.errOut, "loom: %s\n", notice)
				}
			}
		case core.Notice:
			switch {
			case e.Req != w.req:
			case e.Err != nil:
				w.errs = append(w.errs, e.Err)
			case e.Info != "":
				fmt.Fprintf(w.errOut, "loom: %s\n", e.Info)
			}
		}
	}
	return w.ok || len(w.errs) > 0
}

// awaitSend waits for the Send req: its Reply (a refusal is its Err), then,
// with wait, the Answered naming it or a Notice saying none will come. One
// loop reads them all, since a batch can hold more than one. queued reports
// whether the Reply said the mod had queued the message, which a failure
// after it (an interrupt, the daemon lost) does not undo. message is the ID
// the Reply names it by, empty from a daemon that predates send modes.
func (c *client) awaitSend(req core.ReqID, wait bool) (ans core.Answered, message string, queued bool, err error) {
	var (
		got  bool
		errs []error
	)
	_, err = c.await(0, func(events []core.Event) bool {
		for _, ev := range events {
			switch e := ev.(type) {
			case core.Reply:
				switch {
				case e.Req != req:
				case e.Err != nil:
					errs = append(errs, e.Err)
				default:
					queued = true
					message = e.Message
				}
			case core.Answered:
				if e.Req == req {
					ans, got = e, true
				}
			case core.Notice:
				switch {
				case e.Req != req:
				case e.Err != nil:
					errs = append(errs, e.Err)
				case e.Info != "":
					fmt.Fprintf(c.errOut, "loom: %s\n", e.Info)
				}
			}
		}
		return len(errs) > 0 || (queued && (!wait || got))
	})
	switch {
	case err != nil:
		return core.Answered{}, message, queued, err
	case len(errs) > 0:
		return core.Answered{}, message, queued, errors.Join(errs...)
	}
	return ans, message, queued, nil
}

// awaitInterrupt waits for the Interrupt req's Reply, which the daemon sends
// once the mod reports whether it cut a turn (a refusal is its Err). A Notice
// naming req (working subagents an idle answer leaves running) goes to
// errOut as it comes; one carrying an error fails the wait. One loop reads
// both, since a batch can hold more than one.
func (c *client) awaitInterrupt(req core.ReqID) (core.Reply, error) {
	var (
		reply core.Reply
		got   bool
		errs  []error
	)
	_, err := c.await(0, func(events []core.Event) bool {
		for _, ev := range events {
			switch e := ev.(type) {
			case core.Reply:
				if e.Req == req {
					reply, got = e, true
				}
			case core.Notice:
				switch {
				case e.Req != req:
				case e.Err != nil:
					errs = append(errs, e.Err)
				case e.Info != "":
					fmt.Fprintf(c.errOut, "loom: %s\n", e.Info)
				}
			}
		}
		return got || len(errs) > 0
	})
	switch {
	case err != nil:
		return core.Reply{}, err
	case !got:
		return core.Reply{}, errors.Join(errs...)
	}
	return reply, nil
}

// request makes a command's one request and waits for its Reply, for a
// command that prints nothing of it (requestReply).
func (c *client) request(send func(core.ReqID)) error {
	_, err := c.requestReply(send)
	return err
}

// requestReply makes a command's one request (send, given sessionReq) and
// returns its Reply: its Err fails the command, and a notice riding a
// success (a kill's undroppable stash, a resume's recovery commands) goes
// to errOut.
func (c *client) requestReply(send func(core.ReqID)) (core.Reply, error) {
	send(sessionReq)
	reply, err := c.awaitReply(sessionReq)
	switch {
	case err != nil:
		return core.Reply{}, err
	case reply.Err != nil:
		return core.Reply{}, reply.Err
	}
	if reply.Notice != nil {
		fmt.Fprintf(c.errOut, "loom: %v\n", reply.Notice)
	}
	return reply, nil
}
