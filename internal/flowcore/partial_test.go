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

// PartialModels reads what PartialNote writes, at the start of the text only.
func TestPartialModels(t *testing.T) {
	for _, models := range [][]string{{"claude-x-9"}, {"claude-x-9", "claude-y-9"}} {
		assert.Equal(t, models, PartialModels(PartialNote(models)+", $15.00 with estimated thinking (a note)"))
	}
	for _, s := range []string{"", PartialNote(nil), ", $15.00" + PartialNote([]string{"claude-x-9"}), " (partial: no price for claude-x-9"} {
		assert.Empty(t, PartialModels(s), s)
	}
}
