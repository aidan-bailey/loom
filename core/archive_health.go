package core

import (
	"time"

	"github.com/aidan-bailey/loom/session"
)

// archiveProbeInterval is how often a failing archive base is probed
// (maybeArchiveProbe): a dead drive costs a stat every interval, and a
// remounted one is noticed within it.
const archiveProbeInterval = 10 * time.Minute

// ArchiveView is the health of loom's archives as a client sees it
// (Core.ArchiveHealth): how many archive bases fail to be written, and the
// one failing longest, its latest error and since when. The zero value is
// healthy.
type ArchiveView struct {
	Failing int
	Dir     string
	Err     string
	Since   time.Time
}

// ArchiveHealth is the archives' health as the tick last read it from
// session's tracker (Core.ArchiveHealth).
func (m *Model) ArchiveHealth() ArchiveView { return m.archive }

// refreshArchiveHealth reads session's archive tracker into m.archive,
// which modelView publishes. Loop-goroutine only.
func (m *Model) refreshArchiveHealth() {
	failures := session.ArchiveFailures()
	if len(failures) == 0 {
		m.archive = ArchiveView{}
		return
	}
	f := failures[0]
	m.archive = ArchiveView{Failing: len(failures), Dir: f.Base, Err: f.Err, Since: f.Since}
}

// maybeArchiveProbe probes every failing archive base when gateArchiveProbe
// is due, in a background job; nothing while every base is healthy.
// Reports whether it dispatched.
func (m *Model) maybeArchiveProbe() bool {
	return m.dispatchGated(gateArchiveProbe, time.Now(), func() Job {
		if len(session.ArchiveFailures()) == 0 {
			return nil
		}
		var dirs []string
		for _, ws := range m.workspaces {
			if cfg := ws.configDir(); cfg != "" {
				dirs = append(dirs, cfg)
			}
		}
		return archiveProbeJob(dirs)
	})
}

// archiveProbeResult names the bases a probe found writable again.
type archiveProbeResult struct{ passed []string }

// archiveProbeJob runs session.ProbeArchives for the served workspaces'
// config dirs, which forgets a failing base none of them archives under
// any more and probes the rest; a pass clears nothing until the sweep it
// requests settles it (deliverArchiveProbe, claudeTmpSweepJob).
func archiveProbeJob(configDirs []string) Job {
	return func() any {
		return archiveProbeResult{passed: session.ProbeArchives(configDirs)}
	}
}

// deliverArchiveProbe catches up once a base takes writes again: the health
// is reread, and every served workspace's Claude temp and chat sweep is
// requested, which archives what Pause, Kill and earlier sweeps missed and,
// finishing with no failure, clears the warning
// (session.SettleArchiveProbes).
func (m *Model) deliverArchiveProbe(r archiveProbeResult) {
	if len(r.passed) == 0 {
		return
	}
	m.refreshArchiveHealth()
	for _, ws := range m.workspaces {
		if cfg := ws.configDir(); cfg != "" {
			m.requestClaudeTmpSweep(ws, cfg)
		}
	}
}
