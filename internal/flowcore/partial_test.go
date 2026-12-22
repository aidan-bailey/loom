package flowcore

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPartialNote(t *testing.T) {
	assert.Empty(t, PartialNote(nil))
	assert.Empty(t, PartialNote([]string{}))
	assert.Equal(t, " (partial: no price for claude-x-9, claude-y-9)", PartialNote([]string{"claude-x-9", "claude-y-9"}))
}
