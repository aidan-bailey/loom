package core

import "time"

// cadences overrides the model's timing for a test daemon
// (SetCadencesForTest); the zero value keeps production's.
type cadences struct {
	// tick is the health tick's period, in place of tickInterval.
	tick time.Duration
	// queue is the queue's cadence (gateQueue, and the least time between
	// the admission passes the tick starts), in place of queueInterval.
	queue time.Duration
}

// tickCadence is the health tick's period: tickInterval unless a test set
// its own.
func (m *Model) tickCadence() time.Duration {
	if m.cadence.tick > 0 {
		return m.cadence.tick
	}
	return tickInterval()
}

// queueCadence is the queue's cadence: queueInterval unless a test set its
// own.
func (m *Model) queueCadence() time.Duration {
	if m.cadence.queue > 0 {
		return m.cadence.queue
	}
	return queueInterval
}
