package memsync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeRemote(t *testing.T) {
	const gh = "https://github.com/acme/api"
	cases := []struct{ in, want string }{
		{"https://github.com/acme/api", gh},
		{"https://github.com/acme/api.git", gh},
		{"https://github.com/acme/api/", gh},
		{"http://www.GitHub.com/acme/api", gh},
		{"  https://github.com/acme/api  ", gh},
		{"git@github.com:acme/api.git", gh},
		{"ssh://git@github.com/acme/api.git", gh},
		{"github.com/acme/api", gh},
		{"acme/api", gh},
		{"acme/api.git", gh},
		{" /acme/api/ ", gh},
		{"gitlab.com/acme", "https://gitlab.com/acme"},
		{"https://github.com/acme/api/tree/main?tab=readme#top", gh},
		{"https://github.com/acme/api/issues/4", gh},
		{"https://gitlab.com/group/sub/proj.git", "https://gitlab.com/group/sub/proj"},
		{"https://git.example.com:8443/team/repo", "https://git.example.com:8443/team/repo"},
		{"git@GitHub.com:Acme/API.git", "https://github.com/Acme/API"},
		{"ssh://git@git.example.com:2222/team/repo.git", "https://git.example.com/team/repo"},
		{"https://user:secret@github.com/acme/api.git", gh},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, err := NormalizeRemote(tc.in)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNormalizeRemote_Invalid(t *testing.T) {
	for _, in := range []string{
		"",
		"   ",
		"https://github.com",
		"https://github.com/acme",
		"ftp://github.com/acme/api",
		"https://not a host/x",
		"https://gitlab.com/.git",
		"git@github.com",
		"acme",
		"acme/",
	} {
		t.Run(in, func(t *testing.T) {
			_, err := NormalizeRemote(in)
			assert.ErrorIs(t, err, ErrInvalidRemote)
		})
	}
}

// A remote can carry a credential; an error must never quote it.
func TestNormalizeRemote_InvalidNeverQuotesTheInput(t *testing.T) {
	_, err := NormalizeRemote("https://user:hunter2@not a host/x")
	require.ErrorIs(t, err, ErrInvalidRemote)
	assert.NotContains(t, err.Error(), "hunter2")
}
