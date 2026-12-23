package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aidan-bailey/loom/core"
	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/sched"
)

// sameOutage is how soon after reaching the daemon again a loss goes on with
// the outage before it. Otherwise a daemon that takes every connection and
// drops it would be followed for ever.
var sameOutage = 30 * time.Second

// lost notes that the connection was lost, and reports whether an outage
// begins with it: one lost again within sameOutage goes on with the last.
func (o *outage) lost() bool {
	now := time.Now()
	if !o.since.IsZero() && now.Sub(o.back) < sameOutage {
		return false
	}
	*o = outage{since: now, wait: rejoinFirst}
	return true
}

// reach gets d a new client after it lost the daemon, and closes the lost
// one. It only dials (Dial). Join could start an old build's daemon in the
// middle of an update, and is refused by a newer one, where the flow
// commands re-execute themselves: a re-executed `job run` would submit its
// job again. It ends with an *outOfReachError at the bound (rejoinFor), a
// *rpc.MismatchError, or the context's error. A context with a deadline
// (`wait --for`) is the bound in rejoinFor's place. Dial ends by itself, so the
// last try can outlast rejoinFor by its own.
func (d *client) reach(o *outage) error {
	cause, bound := d.Err(), rejoinFor
	if _, ok := d.ctx.Deadline(); ok {
		bound = 0
	}
	for {
		pause, err := o.next(bound, time.Time{}, cause)
		if err != nil {
			return err
		}
		if err := sleep(d.ctx, pause); err != nil {
			return err
		}
		rc, err := connectWithin(d.ctx, Dial)
		var mismatch *rpc.MismatchError
		switch {
		case err == nil:
			d.events() // the last notices of the lost connection
			d.Close()
			d.Client, o.back = rc, time.Now()
			return nil
		case d.ctx.Err() != nil:
			return d.ctx.Err()
		case errors.As(err, &mismatch):
			return err
		}
		cause = err
	}
}

// connectWithin is connect (Dial, or Join under `wait --for`), given up when
// ctx ends (its error): it can take 20 s to learn that a daemon doesn't answer,
// and Join waits for minutes for one that is booting. A client that comes after
// that is closed.
func connectWithin(ctx context.Context, connect func() (*rpc.Client, error)) (*rpc.Client, error) {
	type answer struct {
		rc  *rpc.Client
		err error
	}
	got := make(chan answer)
	go func() {
		rc, err := connect()
		select {
		case got <- answer{rc, err}:
		case <-ctx.Done():
			if err == nil {
				rc.Close()
			}
		}
	}()
	select {
	case a := <-got:
		return a.rc, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// lostDaemonError is the error of a follower that lost the daemon and stopped
// trying to reach it: the job goes on without it. err is the loss itself, or
// why reach gave up; again is the command that follows it again, "" for a plain
// `wait`.
type lostDaemonError struct {
	id    sched.JobID
	err   error
	again string
}

func (e *lostDaemonError) Error() string {
	var (
		away     *outOfReachError
		mismatch *rpc.MismatchError
	)
	again := cmp.Or(e.again, waitCommand(e.id))
	switch {
	case errors.As(e.err, &away):
		return fmt.Sprintf("%v; %s", away, followWith(e.id, again))
	case errors.As(e.err, &mismatch):
		return fmt.Sprintf("the loom daemon that runs now can't talk to this loom (%v); job %d may still be running: %s, run again, follows it",
			mismatch, e.id, again)
	}
	return fmt.Sprintf("lost the loom daemon: %v; %s", e.err, followWith(e.id, again))
}

func (e *lostDaemonError) Unwrap() error { return e.err }

// followAgain says of a job no longer followed that it goes on, and how to
// follow it again.
func followAgain(id sched.JobID) string { return followWith(id, waitCommand(id)) }

// followWith is followAgain with again as the command to follow it with.
func followWith(id sched.JobID, again string) string {
	return fmt.Sprintf("job %d may still be running (%s follows it again)", id, again)
}

// waitCommand is the plain `wait` of job id.
func waitCommand(id sched.JobID) string { return fmt.Sprintf("loom job wait %d", id) }

// runAcrossOutages is run, carried on over each daemon that comes back after
// a loss: the follower keeps what it has seen and its place in the log, and
// nothing in it submits. Unless it is silent it says on stderr when an outage
// begins and when it ends. Stopped before the job's end it returns a
// *lostDaemonError, or the error of the command's context.
func (f *jobFollower) runAcrossOutages() (core.JobView, error) {
	var o outage
	for {
		v, err := f.run()
		var lost *lostDaemonError
		if !errors.As(err, &lost) || Dial == nil {
			return v, err
		}
		say := o.lost() && !f.silent
		if say {
			f.d.say("lost the loom daemon (%v); trying for up to %v to follow job %d again", lost.err, rejoinFor, f.id)
		}
		if err := f.d.reach(&o); err != nil {
			if f.d.ctx.Err() != nil {
				return v, f.d.ctx.Err()
			}
			return v, &lostDaemonError{id: f.id, err: err}
		}
		f.rejoined = true
		if say {
			f.d.say("reached the loom daemon again after %s; following job %d", rounded(time.Since(o.since)), f.id)
		}
	}
}
