package git

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/aidan-bailey/loom/cmd/cmd_test"
	"github.com/stretchr/testify/assert"
)

func TestParseShortStat(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		added   int
		removed int
	}{
		{"both", " 3 files changed, 10 insertions(+), 5 deletions(-)\n", 10, 5},
		{"insertions only", " 1 file changed, 3 insertions(+)\n", 3, 0},
		{"deletions only", " 1 file changed, 2 deletions(-)\n", 0, 2},
		{"empty", "", 0, 0},
		{"whitespace", "  \n", 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			added, removed := parseShortStat(tt.input)
			assert.Equal(t, tt.added, added)
			assert.Equal(t, tt.removed, removed)
		})
	}
}

// TestDiffUncommitted_AFailureQuotesNoURLsUser: in a partial clone a diff
// fetches what it lacks, and git then quotes the remote's URL.
func TestDiffUncommitted_AFailureQuotesNoURLsUser(t *testing.T) {
	denied := cmd_test.MockCmdExec{CombinedOutputFunc: func(*exec.Cmd) ([]byte, error) {
		return []byte("fatal: could not read Password for 'https://s3cret@github.com'"), errors.New("exit status 128")
	}}

	assert.EqualError(t, DiffUncommitted("/repo", denied).Error,
		"git diff failed: fatal: could not read Password for 'https://github.com' (exit status 128)")
	assert.EqualError(t, DiffUncommittedShortStat("/repo", denied).Error,
		"git diff --shortstat failed: fatal: could not read Password for 'https://github.com' (exit status 128)")
}
