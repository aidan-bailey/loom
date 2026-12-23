package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// errReaderGone is the end of a follower one of whose streams is a pipe that
// nobody reads any more. An interrupt within pipeGrace comes before it, unless
// the job was already seen ended: there is no message to ask for then, and the
// end is this one all the same.
var errReaderGone = errors.New("nobody reads the output any more")

// pipeGrace is how long a write to a closed pipe waits for an interrupt. A
// signal sent to a whole pipeline can end the reader before this process has
// handled its own.
var pipeGrace = 200 * time.Millisecond

// withReaders runs follow with out and d's stderr watched for a reader that
// goes away. Go ends a process that writes to a closed pipe on fd 1 or 2 with
// SIGPIPE, which would leave an interrupted follower no time to ask for its
// message, so the signal is caught here and the write fails instead. Its
// channel is not the interrupts': a closed pipe is none. When the reader goes
// and no interrupt comes, d's context ends with errReaderGone. The command then
// says nothing and exits with 141, as a shell reports a death by SIGPIPE, and
// so it does whenever the output of a job seen ended can't be passed on for it.
func (d *client) withReaders(out io.Writer, follow func(out io.Writer) error) error {
	pipes := make(chan os.Signal, 1)
	signal.Notify(pipes, syscall.SIGPIPE)
	defer signal.Stop(pipes)
	parent, errOut := d.ctx, d.errOut
	ctx, gone := context.WithCancelCause(parent)
	defer func() {
		d.ctx, d.errOut = parent, errOut
		gone(nil)
	}()
	d.ctx, d.errOut = ctx, readStream{Writer: errOut, ctx: ctx, gone: gone}

	err := follow(readStream{Writer: out, ctx: ctx, gone: gone})
	if d.unread(err) {
		return &ExitError{Code: interruptCode(syscall.SIGPIPE)}
	}
	return err
}

// unread reports whether a follower ends because nobody reads it any more:
// err is its error so far. An interrupt that came first is not that while the
// job goes on, since the copy it ends has the interrupt's error
// (jobOutput.until); the output of a job seen ended heeds none.
func (d *client) unread(err error) bool {
	return errors.Is(err, errReaderGone) || errors.Is(context.Cause(d.ctx), errReaderGone)
}

// readStream is a follower's stdout or stderr. A write that finds its reader
// gone (EPIPE) waits up to pipeGrace for an interrupt to end ctx, and ends it
// with gone when none comes. It fails with errReaderGone either way.
type readStream struct {
	io.Writer
	ctx  context.Context
	gone context.CancelCauseFunc
}

func (s readStream) Write(p []byte) (int, error) {
	n, err := s.Writer.Write(p)
	if !errors.Is(err, syscall.EPIPE) {
		return n, err
	}
	select {
	case <-s.ctx.Done():
	case <-time.After(pipeGrace):
		s.gone(errReaderGone)
	}
	return n, fmt.Errorf("%w: %w", errReaderGone, err)
}
