package daemon

import (
	"path/filepath"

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
