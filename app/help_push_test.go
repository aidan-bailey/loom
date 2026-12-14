package app

import (
	"testing"

	"github.com/aidan-bailey/loom/keys"
	"github.com/stretchr/testify/assert"
)

// TestHelp_PushPromisesNoCommit: p pushes the branch's commits and commits
// nothing, so no help screen may say it commits: a user who believed it
// would kill a session expecting its uncommitted work saved.
func TestHelp_PushPromisesNoCommit(t *testing.T) {
	n := 0
	for _, table := range [][]helpEntry{generalHandoffEntries, instanceStartHandoffEntries} {
		for _, e := range table {
			for _, b := range e.bindings {
				if b == keys.KeySubmit {
					n++
					assert.Equal(t, "Push the branch's commits to origin", e.desc)
				}
			}
		}
	}
	assert.Equal(t, 2, n, "both help screens list p")
}
