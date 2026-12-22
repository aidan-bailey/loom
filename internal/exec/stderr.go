package exec

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// urlUsers matches a URL's scheme and the user part after it, up to the last
// "@" before the first slash.
var urlUsers = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`)

// WithoutURLUsers is text without the user part (user[:password]@) of any URL
// in it. git and gh quote a remote's URL when they fail, a token in it can be
// the user name as well as the password, and an error is shown and logged.
func WithoutURLUsers(text string) string {
	return urlUsers.ReplaceAllString(text, "$1")
}

// WithStderr adds to err what a failed command printed on stderr, trimmed, so
// that a failure reads as more than "exit status 1", without the user part of
// any URL (WithoutURLUsers). Output captures it when the command's own Stderr
// is unset. Any other error comes back unchanged.
func WithStderr(err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if words := strings.TrimSpace(string(exitErr.Stderr)); words != "" {
			return fmt.Errorf("%w: %s", err, WithoutURLUsers(words))
		}
	}
	return err
}
