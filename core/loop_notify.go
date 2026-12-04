package core

// NotifyInfo shows every client an informational notice, from a goroutine
// outside the loop (the daemon's memory syncer). It is a synchronous round
// trip into the loop, so a caller must not hold what the loop may wait on.
// It is not a Core method: no client raises a notice for another.
func (l *Loop) NotifyInfo(text string) {
	l.do(func(m *Model) { m.notifyInfo(text) })
}
