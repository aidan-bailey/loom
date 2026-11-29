package worker

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDaemonURL(t *testing.T) {
	cases := []struct{ in, want, err string }{
		{"https://loom.example.com", "https://loom.example.com", ""},
		{"https://loom.example.com/", "https://loom.example.com", ""},
		{" http://127.0.0.1:7420 ", "http://127.0.0.1:7420", ""},
		{"https://h/prefix/?x=1#frag", "https://h/prefix", ""},
		{"", "", "is not an http or https URL"},
		{"loom.example.com", "", "is not an http or https URL"},
		{"ftp://loom.example.com", "", "is not an http or https URL"},
		{"https://", "", "is not an http or https URL"},
		{"http://%zz", "", "is not a URL"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			u, err := daemonURL(tc.in)
			if tc.err != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, u.String())
		})
	}
}

func TestConnectURL(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:7420": "ws://127.0.0.1:7420/api/v1/worker/connect",
		"https://h":             "wss://h/api/v1/worker/connect",
		"https://h/":            "wss://h/api/v1/worker/connect",
		"https://h/prefix":      "wss://h/prefix/api/v1/worker/connect",
	}
	for in, want := range cases {
		t.Run(in, func(t *testing.T) {
			u, err := daemonURL(in)
			require.NoError(t, err)
			assert.Equal(t, want, connectURL(u))
		})
	}
}

func TestStateDirFor(t *testing.T) {
	assert.Equal(t, "/srv/state", stateDirFor("/srv/state", 0, "/x", "/home/a"), "an explicit directory wins, even as root")
	assert.Equal(t, "/var/lib/loom-worker", stateDirFor("", 0, "/x", "/home/a"), "root keeps it under /var/lib")
	assert.Equal(t, "/x/loom-worker", stateDirFor("", 1000, "/x", "/home/a"), "another user follows XDG_STATE_HOME")
	assert.Equal(t, "/home/a/.local/state/loom-worker", stateDirFor("", 1000, "", "/home/a"), "and falls back to the home's default")
	assert.Equal(t, "", stateDirFor("", 1000, "", ""), "with neither there is nowhere to say")
}
