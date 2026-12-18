package landq

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMergeMessages_SubjectAndTrailers(t *testing.T) {
	e := Entry{Key: "ADEVT-1164", Branch: "aidanb/land-queue", PullRequest: "weaver:pr/42"}
	assert.Equal(t, []string{
		"[ADEVT-1164] Merge branch 'aidanb/land-queue'",
		"Landed-by: loom land queue\nPull-request: weaver:pr/42",
	}, MergeMessages(e))
	e.Key, e.PullRequest = "", ""
	assert.Equal(t, []string{"Merge branch 'aidanb/land-queue'", "Landed-by: loom land queue"}, MergeMessages(e))
}

func TestMergeMessages_CarryAnyBranchNameAsOneArgument(t *testing.T) {
	long := strings.Repeat("b", 250)
	for _, branch := range []string{`it's"x`, long} {
		msgs := MergeMessages(Entry{Branch: branch})
		assert.Len(t, msgs, 2)
		assert.Equal(t, "Merge branch '"+branch+"'", msgs[0])
	}
}
