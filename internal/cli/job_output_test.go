package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// outputFixture is a job's directory, its log's path, and the jobOutput under
// test with the buffer it prints to.
func outputFixture(t *testing.T) (dir, path string, o *jobOutput, out *bytes.Buffer) {
	t.Helper()
	dir, out = t.TempDir(), &bytes.Buffer{}
	o = &jobOutput{out: out}
	t.Cleanup(o.close)
	return dir, filepath.Join(dir, sched.LogFile), o, out
}

// logged appends text to the log at path, as a job's runner does (O_APPEND,
// the file made when it isn't there).
func logged(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func TestJobOutput_CopiesWhatTheLogGainedOnce(t *testing.T) {
	_, path, o, out := outputFixture(t)

	require.NoError(t, o.copy(path), "a job that has not started has no log yet")
	require.NoError(t, o.copy(""), "nor has one whose view names none")
	assert.Empty(t, out.String())

	logged(t, path, "ab")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "ab", out.String())

	logged(t, path, "cd")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "abcd", out.String(), "the second copy starts where the first stopped")

	require.NoError(t, o.copy(path))
	assert.Equal(t, "abcd", out.String(), "nothing new, nothing copied")
}

// An interrupt ends a copy short of the log's end; without one to heed the
// copy goes on to it.
func TestJobOutput_StopsWhenInterrupted(t *testing.T) {
	_, path, o, out := outputFixture(t)
	var interrupt context.CancelFunc
	o.until, interrupt = context.WithCancel(context.Background())
	logged(t, path, "one\n")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "one\n", out.String())

	logged(t, path, "two\n")
	interrupt()
	assert.ErrorIs(t, o.copy(path), context.Canceled)
	assert.Equal(t, "one\n", out.String())

	o.until = nil
	require.NoError(t, o.copy(path))
	assert.Equal(t, "one\ntwo\n", out.String())
}

// `logs --tail N -f` starts at the last N lines of the log it then goes on
// with.
func TestJobOutput_SkipsToTheTail(t *testing.T) {
	last := 1
	_, path, o, out := outputFixture(t)
	o.tail = &last
	logged(t, path, "one\ntwo\nthree\n")

	require.NoError(t, o.copy(path))
	assert.Equal(t, "three\n", out.String())
	logged(t, path, "four\n")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "three\nfour\n", out.String())

	_, path, o, out = outputFixture(t)
	o.tail = &last
	require.NoError(t, o.copy(path), "no log yet")
	logged(t, path, "one\ntwo\n")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "one\ntwo\n", out.String(), "what came after the look is not skipped")
}

// A requeued job's log is renamed and the next attempt's takes its path: the
// rest of the old one is printed, then the new one from its start, longer
// than the place reached in the old one or not.
func TestJobOutput_TheNextAttemptComesAfterTheRestOfTheLast(t *testing.T) {
	dir, path, o, out := outputFixture(t)
	logged(t, path, "first 1\n")
	require.NoError(t, o.copy(path))
	logged(t, path, "first 2\n")
	require.NoError(t, sched.ArchiveAttempt(dir, 0))

	require.NoError(t, o.nextAttempt())
	assert.Equal(t, "first 1\nfirst 2\n", out.String(), "the renamed log's rest")

	require.NoError(t, o.copy(path))
	require.NoError(t, o.copy(path), "the new attempt has no log yet")
	assert.Equal(t, "first 1\nfirst 2\n", out.String())

	logged(t, path, "second 1\n")
	require.NoError(t, o.copy(path))
	logged(t, path, "second 2\n")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "first 1\nfirst 2\nsecond 1\nsecond 2\n", out.String())
}

// A job requeued between the view the follower read and its open of the log
// has the new attempt's log open already when the follower learns of the
// attempt: it goes on from its place there.
func TestJobOutput_ALogOpenedAfterTheRequeueIsNotPrintedTwice(t *testing.T) {
	dir, path, o, out := outputFixture(t)
	logged(t, path, "first\n")
	require.NoError(t, sched.ArchiveAttempt(dir, 0))
	logged(t, path, "second 1\n")
	require.NoError(t, o.copy(path))

	require.NoError(t, o.nextAttempt())
	logged(t, path, "second 2\n")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "second 1\nsecond 2\n", out.String())

	require.NoError(t, sched.ArchiveAttempt(dir, 1))
	logged(t, path, "third\n")
	require.NoError(t, o.copy(path))
	assert.Equal(t, "second 1\nsecond 2\n", out.String(), "its attempt is still the open log's")
	require.NoError(t, o.nextAttempt())
	require.NoError(t, o.copy(path))
	assert.Equal(t, "second 1\nsecond 2\nthird\n", out.String(), "the attempt after it has its own log")
}

func TestJobOutput_ALogItCannotReadIsAnError(t *testing.T) {
	_, path, o, _ := outputFixture(t)
	require.NoError(t, os.Mkdir(path, 0o755))
	assert.ErrorContains(t, o.copy(path), "copy the job's output: ")
}
