package exec

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithoutURLUsers(t *testing.T) {
	for text, want := range map[string]string{
		"fatal: could not read Password for 'https://s3cret@github.com': terminal prompts disabled": "fatal: could not read Password for 'https://github.com': terminal prompts disabled",
		"https://user:pw@host/x":           "https://host/x",
		"https://user:p@w@host/x":          "https://host/x",
		"HTTPS://a@h/x and ssh://git@h2/y": "HTTPS://h/x and ssh://h2/y",
		"https://host/a@b":                 "https://host/a@b",
		"git@github.com:me/fork":           "git@github.com:me/fork",
		"fatal: bad config, ask me@home":   "fatal: bad config, ask me@home",
		"":                                 "",
	} {
		assert.Equal(t, want, WithoutURLUsers(text))
	}
}

func TestWithStderr_AddsTheWordsWithoutAURLsUser(t *testing.T) {
	_, err := exec.Command("sh", "-c", "echo \"unable to access 'https://s3cret@h/x'\" >&2; exit 3").Output()
	require.Error(t, err)

	got := WithStderr(err)

	assert.EqualError(t, got, "exit status 3: unable to access 'https://h/x'")
	assert.ErrorIs(t, got, err)

	_, err = exec.Command("sh", "-c", "exit 3").Output()
	assert.EqualError(t, WithStderr(err), "exit status 3", "a silent command")
	other := errors.New("no such file")
	assert.Equal(t, other, WithStderr(other))
	assert.NoError(t, WithStderr(nil))
}
