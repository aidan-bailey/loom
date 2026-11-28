package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuarantineCorruptFile_MovesTheFileAsideAndKeepsItsBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remote.json")
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))

	got := QuarantineCorruptFile(path)

	require.NotEmpty(t, got)
	assert.True(t, strings.HasPrefix(got, path+".corrupted-"), "got %s", got)
	assert.NoFileExists(t, path)
	data, err := os.ReadFile(got)
	require.NoError(t, err)
	assert.Equal(t, "{not json", string(data))
}

func TestQuarantineCorruptFile_AFileThatCannotBeMovedGivesNoPath(t *testing.T) {
	got := QuarantineCorruptFile(filepath.Join(t.TempDir(), "absent.json"))

	assert.Empty(t, got, "the caller reads an empty path as: the file is still where it was")
}
