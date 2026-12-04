package daemon

import (
	"path/filepath"
	"sync"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/memsync"
)

// startMemorySync starts the daemon's memory syncer under globalDir. notify
// shows the owner a warning; the syncer calls it on a goroutine of its own, so
// it may block. A syncer that can't start is logged and costs only memory
// sync: it returns nil, and the caller must not hand a nil *Syncer to the
// model as a MemorySyncer.
func startMemorySync(globalDir string, notify func(string)) *memsync.Syncer {
	s, err := memsync.New(memsync.Options{
		GlobalDir:     globalDir,
		Notify:        notify,
		WorkspaceName: workspaceNameFor,
	})
	if err != nil {
		log.For("serve").Warn("serve.memsync_start_failed", "err", err)
		return nil
	}
	return s
}

// workspaceNameFor is the name of the registered workspace whose config dir
// is configDir, "" when none is (the global config dir included). It runs on
// the syncer's worker goroutine, so it only reads the registry file, never
// the model: a registry it can't read names nothing.
func workspaceNameFor(configDir string) string {
	reg, err := config.LoadWorkspaceRegistry()
	if err != nil {
		log.For("serve").Warn("serve.memsync_registry_unreadable", "err", err)
		return ""
	}
	want := filepath.Clean(configDir)
	for i := range reg.Workspaces {
		ws := &reg.Workspaces[i]
		if filepath.Clean(config.WorkspaceConfigDir(ws)) == want {
			return ws.Name
		}
	}
	return ""
}

// noticeSink shows the owner an info notice: the daemon's loop.
type noticeSink interface{ NotifyInfo(text string) }

// noticeRelay carries the memory syncer's warnings to the owner. The syncer
// starts before the model boots, and warns from then on (an unreadable
// record at its start, a refused key during the boot's relaunches); the loop
// that shows a warning exists only after the boot, and the syncer shows each
// of its warnings once per run, so a warning dropped before the loop is gone
// for good. The relay holds those until attach gives it the loop, and hands them back
// for the server to keep for the first client, as the boot's notices are.
type noticeRelay struct {
	mu      sync.Mutex
	sink    noticeSink
	pending []string
}

// notify shows text at once when a sink is attached, and holds it until
// attach otherwise. It never waits on the sink while holding its lock.
func (n *noticeRelay) notify(text string) {
	n.mu.Lock()
	sink := n.sink
	if sink == nil {
		n.pending = append(n.pending, text)
	}
	n.mu.Unlock()
	if sink != nil {
		sink.NotifyInfo(text)
	}
}

// attach makes sink the relay's, from now on, and returns the texts held
// until now, for the caller to show through the boot's own notice path.
// The sink is set and the held texts taken under one lock, so a text
// arriving meanwhile either is among them or goes straight to the sink:
// none is lost or shown twice. It never waits on the sink.
func (n *noticeRelay) attach(sink noticeSink) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sink = sink
	held := n.pending
	n.pending = nil
	return held
}
