package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceNameFor_FindsTheRegisteredName(t *testing.T) {
	global := globalDir(t)
	toy := config.Workspace{Name: "toy", Path: t.TempDir()}
	other := config.Workspace{Name: "other", Path: t.TempDir()}
	require.NoError(t, config.SaveWorkspaceRegistry(&config.WorkspaceRegistry{Workspaces: []config.Workspace{toy, other}}))

	assert.Equal(t, "toy", workspaceNameFor(config.WorkspaceConfigDir(&toy)))
	assert.Equal(t, "other", workspaceNameFor(config.WorkspaceConfigDir(&other)+string(filepath.Separator)), "a trailing separator is the same dir")
	assert.Empty(t, workspaceNameFor(global), "the global dir is no workspace's")
	assert.Empty(t, workspaceNameFor(filepath.Join(t.TempDir(), ".loom")), "an unregistered dir")
}

func TestWorkspaceNameFor_AnUnreadableRegistryNamesNothing(t *testing.T) {
	global := globalDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(global, "workspaces.json"), []byte("{not json"), 0o600))

	assert.Empty(t, workspaceNameFor(filepath.Join(t.TempDir(), ".loom")))
}

func TestStartMemorySync_StartsUnderTheGlobalDirAndCloses(t *testing.T) {
	global := globalDir(t)

	s := startMemorySync(global, func(string) {})

	require.NotNil(t, s)
	s.Close()
}
