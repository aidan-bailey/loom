package worker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCurrentUser(t *testing.T) {
	u, err := currentUser()
	require.NoError(t, err)
	assert.Equal(t, uint32(os.Geteuid()), u.UID)
	assert.Equal(t, uint32(os.Getegid()), u.GID)
	assert.NotEmpty(t, u.Name)
	assert.True(t, filepath.IsAbs(u.Home), "the home %q is a path", u.Home)
}
