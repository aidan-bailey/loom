//go:build e2e

package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/internal/daemon"
	"github.com/aidan-bailey/loom/internal/devsandbox"
	"github.com/aidan-bailey/loom/sched"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The remote job workers with real processes: a sandbox daemon serving the web
// layer on a loopback port, and `loom worker --no-bootstrap` of the same build
// as a subprocess that joins it with a token from `loom worker enroll`.

// enrollTokenLine matches the line `loom worker enroll` prints the token on.
var enrollTokenLine = regexp.MustCompile(`(?m)^Enrollment token \(single use, expires \d\d:\d\d\): (\S+)$`)

// workerIdleLine and workerGoneLine match the daemon's log lines for a worker
// saying it is idle and for its connection ending; workerIDOf reads the worker
// out of the first.
var (
	workerIdleLine = regexp.MustCompile(`(?m)^.*msg=worker\.state\b.*\bstate=idle\b.*$`)
	workerGoneLine = regexp.MustCompile(`(?m)^.*msg=worker\.disconnected\b.*$`)
	workerIDOf     = regexp.MustCompile(`\bworker=(w-[0-9a-f]{8})\b`)
)

// lockedBuffer is a bytes.Buffer a subprocess writes to while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// workerProc is a `loom worker --no-bootstrap` subprocess.
type workerProc struct {
	cmd  *exec.Cmd
	out  *lockedBuffer
	done chan struct{}
}

// startWorkerProc starts the sandbox build's worker against origin with token,
// with a state and a work directory of its own. The test's cleanup kills it
// and, on a failure, shows what it printed.
func startWorkerProc(t *testing.T, sb *devsandbox.Sandbox, origin, token string) *workerProc {
	t.Helper()
	c := sb.Cmd(sb.LoomBin(), "worker", "--daemon", origin, "--join", token, "--no-bootstrap",
		"--state-dir", t.TempDir(), "--work-dir", t.TempDir())
	w := &workerProc{cmd: c, out: &lockedBuffer{}, done: make(chan struct{})}
	c.Stdout, c.Stderr = w.out, w.out
	require.NoError(t, c.Start())
	go func() {
		_ = c.Wait()
		close(w.done)
	}()
	t.Cleanup(func() {
		w.kill()
		if t.Failed() {
			t.Logf("loom worker's output:\n%s", w.out.String())
		}
	})
	return w
}

// kill ends the worker as a lost machine would end it, with no goodbye, and
// returns once the process is gone.
func (w *workerProc) kill() {
	_ = w.cmd.Process.Kill()
	<-w.done
}

// awaitServeLog waits until the daemon's serve.log holds a line matching re at
// or after byte offset from, and returns the line and the log's length then.
func awaitServeLog(t *testing.T, sb *devsandbox.Sandbox, re *regexp.Regexp, from int) (line string, end int) {
	t.Helper()
	path := daemon.LogPath(sb.GlobalDir())
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(path)
		if err != nil || len(b) < from {
			return false
		}
		line = re.FindString(string(b[from:]))
		end = len(b)
		return line != ""
	}, uiTimeout, 100*time.Millisecond, "the daemon's serve.log never held a line matching %s", re)
	return line, end
}

// jobRecord is job id's record in the sandbox daemon's jobs.json.
func jobRecord(t *testing.T, sb *devsandbox.Sandbox, id int) sched.Record {
	t.Helper()
	store, err := sched.LoadStore(filepath.Join(sb.GlobalDir(), "jobs"))
	require.NoError(t, err)
	for _, rec := range store.Jobs {
		if int(rec.ID) == id {
			return rec
		}
	}
	t.Fatalf("job %d is not in jobs.json", id)
	return sched.Record{}
}

// A job of a workspace with remote jobs on runs on a worker that joined with
// an enrollment token: its output and exit code reach `loom job wait`, and the
// queue's record says which worker ran it. With the worker gone, the next job
// runs here at once.
func TestE2E_Worker_RunsARemoteJobAndFallsBackWhenNoWorkerIsIdle(t *testing.T) {
	sb := newSandbox(t, "")
	addr := freeLoopbackAddr(t)
	origin := "http://" + addr
	webCommand(t, sb)("enable", "--listen", addr, "--origin", origin)
	awaitListening(t, addr)

	out, err := runLoom(t, sb, sb.LoomBin(), "workspace", "remote", devsandbox.WorkspaceName, "on")
	require.NoError(t, err, out)
	out, err = runLoom(t, sb, sb.LoomBin(), "workspace", "remote", devsandbox.WorkspaceName)
	require.NoError(t, err, out)
	require.Contains(t, out, "Remote jobs: on")

	enrolled, err := runLoom(t, sb, sb.LoomBin(), "worker", "enroll")
	require.NoError(t, err, enrolled)
	m := enrollTokenLine.FindStringSubmatch(enrolled)
	require.NotNil(t, m, "no token in %q", enrolled)
	token := m[1]
	assert.Contains(t, enrolled, "loom worker --daemon "+origin+" --join "+token)

	worker := startWorkerProc(t, sb, origin, token)
	// Until the daemon counts the worker idle, a job runs here and prints the
	// same: wait for its own word.
	idleLine, logEnd := awaitServeLog(t, sb, workerIdleLine, 0)
	id := workerIDOf.FindStringSubmatch(idleLine)
	require.NotNil(t, id, "no worker in %q", idleLine)

	jobID := submitJob(t, sb, sb.Dir, `echo hi; exit 3`)
	jobOut, code := waitJob(t, sb, jobID)
	assert.Equal(t, 3, code, jobOut)
	assert.Contains(t, jobOut, "hi", "the worker's output reaches `loom job wait`")
	rec := jobRecord(t, sb, jobID)
	assert.Equal(t, sched.PlaceRemote, rec.Placement)
	assert.Equal(t, id[1], rec.Worker, "the job ran on the worker that joined")
	assert.Empty(t, rec.RemoteNote)
	jobDir := sched.JobDir(filepath.Join(sb.GlobalDir(), "jobs"), sched.JobID(jobID))
	log, err := os.ReadFile(filepath.Join(jobDir, sched.LogFile))
	require.NoError(t, err)
	assert.Equal(t, "hi\n", string(log))
	exit, err := sched.ReadExit(jobDir)
	require.NoError(t, err)
	assert.Equal(t, 3, exit.Code)

	// With the worker gone, a job that would be remote runs here at once.
	worker.kill()
	awaitServeLog(t, sb, workerGoneLine, logEnd)
	localID := submitJob(t, sb, sb.Dir, `echo local`)
	localOut, localCode := waitJob(t, sb, localID)
	assert.Equal(t, 0, localCode, localOut)
	assert.Contains(t, localOut, "local")
	fallback := jobRecord(t, sb, localID)
	assert.Empty(t, fallback.Worker, "no worker was there to run it")
	assert.Empty(t, fallback.Placement)
	assert.Equal(t, "no worker was idle", fallback.RemoteNote)
}
