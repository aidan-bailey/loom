package worker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatPath(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	require.NoError(t, os.Mkdir(empty, 0o755))
	full := filepath.Join(dir, "full")
	require.NoError(t, os.Mkdir(full, 0o755))
	file := filepath.Join(full, "f")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	uid := uint32(os.Geteuid())

	assert.Equal(t, pathState{Exists: true, UID: uid, Dir: true, Empty: true}, statPath(empty))
	assert.Equal(t, pathState{Exists: true, UID: uid, Dir: true}, statPath(full), "a directory with an entry is not empty")
	assert.Equal(t, pathState{Exists: true, UID: uid}, statPath(file), "a file is not a directory, empty or not")
	assert.Equal(t, pathState{}, statPath(filepath.Join(dir, "missing")))
}

func TestFlakesEnabled(t *testing.T) {
	for _, tc := range []struct {
		name, conf string
		want       bool
	}{
		{"empty", "", false},
		{"both", "experimental-features = nix-command flakes\n", true},
		{"either order", "experimental-features = flakes nix-command\n", true},
		{"no spaces", "experimental-features=nix-command flakes", true},
		{"only one", "experimental-features = nix-command\n", false},
		{"commented out", "# experimental-features = nix-command flakes\n", false},
		{"another setting", "max-jobs = 4\nsubstituters = nix-command flakes\n", false},
		{"among others", "max-jobs = 4\nexperimental-features = nix-command flakes ca-derivations\n", true},
		{"the last one wins", "experimental-features = nix-command flakes\nexperimental-features = nix-command\n", false},
		{"a later one adds", "experimental-features = nix-command\nexperimental-features = nix-command flakes\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, flakesEnabled(tc.conf))
		})
	}
}
