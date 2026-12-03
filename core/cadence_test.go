package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Without the hook the model keeps production's cadences.
func TestCadences_ProductionByDefault(t *testing.T) {
	m := NewForTest(Options{})
	assert.Equal(t, queueInterval, m.queueCadence())
	assert.Equal(t, tickInterval(), m.tickCadence())

	now := time.Now()
	m.gate(gateQueue).last = now.Add(-time.Second)
	assert.False(t, m.gateDue(gateQueue, now), "a second after its last dispatch, the 3 s queue gate is not due")
}

// SetCadencesForTest sets the model's tick and the queue's cadence: the
// queue gate and the admission pass the tick starts follow it, so a test
// daemon settles a finished job in milliseconds rather than seconds.
func TestSetCadencesForTest_SetsTheTickTheQueueGateAndAdmission(t *testing.T) {
	m := NewForTest(Options{})
	m.SetCadencesForTest(10*time.Millisecond, 20*time.Millisecond)
	assert.Equal(t, 10*time.Millisecond, m.tickCadence())
	assert.Equal(t, 20*time.Millisecond, m.queueCadence())

	now := time.Now()
	m.gate(gateQueue).last = now.Add(-30 * time.Millisecond)
	assert.True(t, m.gateDue(gateQueue, now), "30 ms after its last dispatch, a 20 ms queue gate is due")
	m.gate(gateRoster).last = now.Add(-30 * time.Millisecond)
	assert.False(t, m.gateDue(gateRoster, now), "other gates keep their own intervals")
}
