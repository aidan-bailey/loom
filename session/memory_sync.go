package session

import (
	"sync/atomic"
	"time"

	"github.com/aidan-bailey/loom/memsync"
	"github.com/aidan-bailey/loom/session/hooks"
)

// MemorySync is the daemon's memory syncer as a launch sees it
// (memsync.Syncer): Launch answers the managed memory dir of a session's
// repository, "" when it is not synced; Hookless says a launch that could
// not carry loom's hooks (so cannot report its writes) was made.
type MemorySync interface {
	Launch(memsync.LaunchRequest) memsync.LaunchResult
	Hookless(req memsync.LaunchRequest, reason string)
}

// memorySync is the syncer the daemon set (SetMemorySync).
var memorySync atomic.Pointer[MemorySync]

// SetMemorySync names the syncer every Claude launch from now on asks for
// its memory dir. nil stops asking. The daemon sets it before its boot
// relaunches anything (internal/daemon.Serve), and never passes an
// interface holding a nil pointer, which is non-nil. It is process wide,
// like SetModSocket.
func SetMemorySync(ms MemorySync) {
	if ms == nil {
		memorySync.Store(nil)
		return
	}
	memorySync.Store(&ms)
}

func currentMemorySync() MemorySync {
	if p := memorySync.Load(); p != nil {
		return *p
	}
	return nil
}

// SetMemoryLoadWait lets the instance's next launch wait up to d for its
// memory dir to be loaded from Weaver (memsync.LaunchWait). The next
// prepareHooks consumes it, so only a launch that sets it waits: the
// others (a crash restart, a tick's relaunch) run on the model's loop,
// which must not block.
func (i *Instance) SetMemoryLoadWait(d time.Duration) {
	i.mu.Lock()
	i.memoryLoadWait = d
	i.mu.Unlock()
}

// takeMemoryLoadWait returns the wait SetMemoryLoadWait set and resets it.
func (i *Instance) takeMemoryLoadWait() time.Duration {
	i.mu.Lock()
	defer i.mu.Unlock()
	d := i.memoryLoadWait
	i.memoryLoadWait = 0
	return d
}

// memoryRequest is the syncer's launch request for this instance.
func (i *Instance) memoryRequest(claudeConfigDir string, wait time.Duration) memsync.LaunchRequest {
	return memsync.LaunchRequest{
		RepoPath:        i.Path,
		ConfigDir:       i.ConfigDir,
		ClaudeConfigDir: claudeConfigDir,
		Title:           i.Title,
		Wait:            wait,
	}
}

// memoryForLaunch asks the syncer for the launch's managed memory dir and
// the hook that reports writes to it. A "" dir leaves the launch as it was
// (accountMemoryDir's answer). With a dir but a loom binary or folder that
// can't be named in a hook command, the dir is used without the hook, so
// the session still shares the managed dir and the syncer's poll finds its
// writes.
func (i *Instance) memoryForLaunch(ms MemorySync, req memsync.LaunchRequest) (dir string, mem *hooks.MemoryHook) {
	res := ms.Launch(req)
	if res.Dir == "" {
		return "", nil
	}
	exe, err := flowExecutable()
	if err != nil || !hooks.SafePath(exe) || !hooks.SafePath(res.Dir) {
		i.getLogger().Warn("memory_sync.no_hook", "reason", "loom's own binary or the memory folder can't be named in a hook command")
		return res.Dir, nil
	}
	return res.Dir, &hooks.MemoryHook{Exe: exe, Dir: res.Dir}
}
