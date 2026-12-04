package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/memsync"
)

// WeaverFile is the name of the file, in the global config dir, that holds
// the Weaver connection (URL and API key) memory sync uses.
const WeaverFile = "weaver.json"

// MemorySyncer is the daemon's memory syncer as the model uses it: told the
// Weaver connection, and told about each memory file a session wrote. Both
// calls return at once; *memsync.Syncer is the implementation.
type MemorySyncer interface {
	SetConnection(*memsync.Connection)
	Report(dir, rel string, a memsync.Attribution) error
}

// UseMemorySync gives the model the daemon's syncer, before Boot. It is not
// a Core method: only the daemon owns a syncer. The model never calls a nil
// syncer's methods; pass none (not a typed nil) to run without sync.
func (m *Model) UseMemorySync(s MemorySyncer) { m.memsync = s }

// weaverState is the Weaver connection (weaver.json). The key lives here and
// in the file only: no view, log line, error or notice carries it. Loop
// goroutine only.
type weaverState struct {
	path    string
	conn    *memsync.Connection // nil: not connected
	at      time.Time           // when it was connected
	loadErr string              // why weaver.json was left alone, "" when it was read
}

// weaverFile is weaver.json.
type weaverFile struct {
	URL         string    `json:"url"`
	APIKey      string    `json:"api_key"`
	ConnectedAt time.Time `json:"connected_at"`
}

// fill sets the Weaver fields of v: the URL, the time and an error text,
// never the key.
func (w *weaverState) fill(v *IntegrationView) {
	if w.conn != nil {
		v.WeaverURL, v.WeaverConnectedAt = w.conn.URL, w.at
	}
	v.WeaverError = w.loadErr
}

// leftAlone is why a change is refused while weaver.json is left alone.
func (w *weaverState) leftAlone() error {
	return fmt.Errorf("weaver.json is left alone: %s; fix or remove the file", w.loadErr)
}

// initWeaver loads weaver.json at Boot, after initWeb. A missing file is no
// connection; one that cannot be read or holds no valid connection is left
// as it is, shown in IntegrationView.WeaverError with a notice, and no
// connection is made (fail closed). Loop goroutine only.
func (m *Model) initWeaver() {
	m.weaver = weaverState{}
	dir, err := config.GetGlobalConfigDir()
	if err != nil {
		log.For("weaver").Warn("weaver.no_global_dir", "err", err.Error())
		return
	}
	path := filepath.Join(dir, WeaverFile)
	conn, at, err := loadWeaver(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		m.weaver.path = path
	case err != nil:
		log.For("weaver").Error("weaver.load_failed", "path", path, "err", err.Error())
		m.weaver = weaverState{path: path, loadErr: err.Error()}
		m.notifyErr(fmt.Errorf("weaver: %s; memory sync stays off and weaver.json is left as it is", err))
	default:
		m.weaver = weaverState{path: path, conn: &conn, at: at}
		if m.memsync != nil {
			m.memsync.SetConnection(&conn)
		}
	}
}

// loadWeaver reads and validates the weaver.json at path. Its errors name
// the path and the problem, never the file's content.
func loadWeaver(path string) (memsync.Connection, time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return memsync.Connection{}, time.Time{}, err
		}
		return memsync.Connection{}, time.Time{}, fmt.Errorf("read %s: %w", path, err)
	}
	var f weaverFile
	if err := json.Unmarshal(data, &f); err != nil {
		return memsync.Connection{}, time.Time{}, fmt.Errorf("parse %s: %w", path, err)
	}
	conn, err := memsync.ParseConnection(f.URL, f.APIKey)
	if err != nil {
		return memsync.Connection{}, time.Time{}, fmt.Errorf("validate %s: %w", path, err)
	}
	return conn, f.ConnectedAt, nil
}

// ConnectWeaver stores the Weaver connection and tells the syncer
// (Core.ConnectWeaver). The URL and key must pass memsync.ParseConnection,
// else the error wraps ErrRefused with a text that quotes neither. It writes
// weaver.json (mode 0600) before it changes anything, so a failed write
// leaves the old connection; it is refused while weaver.json is left alone.
func (m *Model) ConnectWeaver(url string, apiKey string) error {
	w := &m.weaver
	if w.loadErr != "" {
		return w.leftAlone()
	}
	conn, err := memsync.ParseConnection(url, apiKey)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrRefused, err)
	}
	path, err := m.weaverPath()
	if err != nil {
		return err
	}
	at := m.web.clock()
	data, err := json.MarshalIndent(weaverFile{URL: conn.URL, APIKey: conn.APIKey, ConnectedAt: at}, "", "  ")
	if err != nil {
		return fmt.Errorf("weaver: encode: %w", err)
	}
	if err := config.AtomicWriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("weaver: write %s: %w", path, err)
	}
	w.path, w.conn, w.at = path, &conn, at
	if m.memsync != nil {
		m.memsync.SetConnection(&conn)
	}
	log.For("weaver").Info("weaver.connected", "url", conn.URL)
	return nil
}

// DisconnectWeaver forgets the Weaver connection: it removes weaver.json and
// tells the syncer to stop (Core.DisconnectWeaver). Nothing connected is not
// an error. A file that cannot be removed leaves the connection as it was;
// refused while weaver.json is left alone.
func (m *Model) DisconnectWeaver() error {
	w := &m.weaver
	if w.loadErr != "" {
		return w.leftAlone()
	}
	path, err := m.weaverPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("weaver: remove %s: %w", path, err)
	}
	w.path, w.conn, w.at = path, nil, time.Time{}
	if m.memsync != nil {
		m.memsync.SetConnection(nil)
	}
	log.For("weaver").Info("weaver.disconnected")
	return nil
}

// weaverPath is where weaver.json lives: where Boot found it, else the
// global config dir's.
func (m *Model) weaverPath() (string, error) {
	if m.weaver.path != "" {
		return m.weaver.path, nil
	}
	dir, err := config.GetGlobalConfigDir()
	if err != nil {
		return "", fmt.Errorf("weaver: no global config dir: %w", err)
	}
	return filepath.Join(dir, WeaverFile), nil
}

// ReportMemoryWrite tells the syncer a session wrote the memory file path in
// dir (Core.ReportMemoryWrite), from the memory hook. The launch names the
// session (Instance.HookLaunch): its title and workspace become the write's
// attribution; a launch the model does not know keeps only the agent, and the
// write still pokes the repository. An empty agent is memsync.AgentClaude.
// The syncer's Report never blocks, so this runs on the loop; a dir the
// syncer does not manage is logged at debug and dropped.
func (m *Model) ReportMemoryWrite(launch string, dir string, path string, agent string) {
	if m.memsync == nil {
		return
	}
	if agent == "" {
		agent = memsync.AgentClaude
	}
	attr := memsync.Attribution{Agent: agent}
	if inst := m.instByLaunch(launch); inst != nil {
		attr.Session = inst.Title
		attr.Workspace = m.holding(inst).Name()
	}
	if err := m.memsync.Report(dir, path, attr); err != nil {
		log.For("weaver").Debug("weaver.report_dropped", "err", err.Error())
	}
}
