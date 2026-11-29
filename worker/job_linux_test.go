package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCurrentUser(t *testing.T) {
	u, err := currentUser()
	require.NoError(t, err)
	assert.Equal(t, uint32(os.Geteuid()), u.UID)
	assert.Equal(t, uint32(os.Getegid()), u.GID)
	assert.NotEmpty(t, u.Name)
	assert.True(t, filepath.IsAbs(u.Home), "the home %q is a path", u.Home)
}

func newTestSpool(t *testing.T, limit int64) *spool {
	t.Helper()
	sp, err := newSpool(filepath.Join(t.TempDir(), "spool"), limit)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sp.close() })
	return sp
}

func TestSpool_WritesAndReadsBack(t *testing.T) {
	sp := newTestSpool(t, 1<<20)

	n, err := sp.Write([]byte("hello "))
	require.NoError(t, err)
	assert.Equal(t, 6, n)
	_, err = sp.Write([]byte("world"))
	require.NoError(t, err)

	assert.Equal(t, int64(11), sp.Size())
	got, err := sp.Output(0, 100)
	require.NoError(t, err)
	assert.Equal(t, "hello world", string(got))
	got, err = sp.Output(6, 3)
	require.NoError(t, err)
	assert.Equal(t, "wor", string(got), "the length bounds the read")
	for _, off := range []int64{11, 50} {
		got, err = sp.Output(off, 5)
		require.NoError(t, err, "offset %d", off)
		assert.Empty(t, got, "at or past the end is empty, not an error")
	}
	_, err = sp.Output(-1, 5)
	assert.Error(t, err, "a negative offset")

	file, err := os.Stat(sp.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), file.Mode().Perm())
	dir, err := os.Stat(filepath.Dir(sp.path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
}

func TestSpool_TheCapKeepsTheFirstBytesAndStopsOnce(t *testing.T) {
	sp := newTestSpool(t, 10)
	var stops []string
	sp.onStop = func(reason string) { stops = append(stops, reason) }

	n, err := sp.Write([]byte("0123456789"))
	require.NoError(t, err)
	assert.Equal(t, 10, n)
	assert.Empty(t, stops, "filling the spool exactly is not past it")

	n, err = sp.Write([]byte("abc"))
	require.NoError(t, err, "a full spool still takes the bytes, so the job's pipe keeps draining")
	assert.Equal(t, 3, n)
	_, err = sp.Write([]byte("def"))
	require.NoError(t, err)

	assert.Equal(t, []string{"the log spool is full"}, stops, "it stops the job once")
	assert.Equal(t, int64(10), sp.Size())
	got, err := sp.Output(0, 100)
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(got))
}

func TestSpool_AWriteThatStraddlesTheCapKeepsWhatFits(t *testing.T) {
	sp := newTestSpool(t, 10)
	var stops []string
	sp.onStop = func(reason string) { stops = append(stops, reason) }

	_, err := sp.Write([]byte("01234567"))
	require.NoError(t, err)
	n, err := sp.Write([]byte("abcdef"))
	require.NoError(t, err)
	assert.Equal(t, 6, n, "the copier is told every byte was taken")

	assert.Equal(t, int64(10), sp.Size())
	got, err := sp.Output(0, 100)
	require.NoError(t, err)
	assert.Equal(t, "01234567ab", string(got))
	assert.Equal(t, []string{"the log spool is full"}, stops)
}

func TestSpool_AWriteErrorStopsTheJobAndKeepsDraining(t *testing.T) {
	sp := newTestSpool(t, 1<<20)
	var stops []string
	sp.onStop = func(reason string) { stops = append(stops, reason) }
	require.NoError(t, sp.f.Close()) // the disk went away under it

	n, err := sp.Write([]byte("lost"))
	require.NoError(t, err, "the copier must not stop reading the pipe")
	assert.Equal(t, 4, n)
	require.Len(t, stops, 1)
	assert.True(t, strings.HasPrefix(stops[0], "the log spool failed: "), stops[0])
	_, err = sp.Write([]byte("more"))
	require.NoError(t, err)
	assert.Len(t, stops, 1, "it stops the job once")
}

func TestSpool_ReadsWhileItIsWritten(t *testing.T) {
	sp := newTestSpool(t, 1<<20)
	const chunks = 200
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < chunks; i++ {
			_, _ = sp.Write([]byte("0123456789"))
		}
	}()

	var got []byte
	deadline := time.Now().Add(20 * time.Second)
	for int64(len(got)) < chunks*10 {
		require.True(t, time.Now().Before(deadline), "the reader never caught up")
		b, err := sp.Output(int64(len(got)), 64)
		require.NoError(t, err)
		got = append(got, b...)
	}
	<-done
	assert.Equal(t, strings.Repeat("0123456789", chunks), string(got))
	assert.Equal(t, int64(chunks*10), sp.Size())
}

func TestSpool_RefusesAnExistingSpool(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	first, err := newSpool(dir, 10)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.close() })

	_, err = newSpool(dir, 10)
	assert.Error(t, err, "another run's output is neither appended to nor truncated")
}
