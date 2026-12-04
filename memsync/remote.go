package memsync

import (
	"errors"
	"net/url"
	"strings"
)

// ErrInvalidRemote is returned for a string that names no repository host
// and path.
var ErrInvalidRemote = errors.New("invalid repository remote")

const githubHost = "github.com"

// NormalizeRemote returns the canonical https URL for a git remote, as
// Weaver stores it (a port of Weaver's api/internal/vcs Normalize): it
// accepts https/http/ssh URLs, scp-like "git@host:owner/repo", a bare
// "host/path" and GitHub's "owner/repo" shorthand. The host is lower-cased
// and loses "www."; a port is kept except on ssh; a trailing "/" and ".git"
// are dropped; github.com URLs keep only "owner/repo". The path keeps its
// case, so callers compare results with strings.EqualFold. Userinfo is
// dropped, and an error never quotes the input, which may hold a credential.
func NormalizeRemote(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrInvalidRemote
	}
	if !strings.Contains(s, "://") {
		if at, colon := strings.Index(s, "@"), strings.Index(s, ":"); at >= 0 && colon > at {
			s = "ssh://" + s[:colon] + "/" + s[colon+1:]
		} else if isGitHubShorthand(s) {
			s = "https://" + githubHost + "/" + strings.Trim(s, "/")
		} else {
			s = "https://" + s
		}
	}

	u, err := url.Parse(s)
	if err != nil {
		return "", ErrInvalidRemote
	}
	switch u.Scheme {
	case "https", "http", "ssh":
	default:
		return "", ErrInvalidRemote
	}

	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host == "" {
		return "", ErrInvalidRemote
	}
	if port := u.Port(); port != "" && u.Scheme != "ssh" {
		host += ":" + port
	}

	segments := splitPath(u.Path)
	if host == githubHost {
		if len(segments) < 2 {
			return "", ErrInvalidRemote
		}
		segments = segments[:2]
	}
	if len(segments) == 0 {
		return "", ErrInvalidRemote
	}
	last := len(segments) - 1
	segments[last] = strings.TrimSuffix(segments[last], ".git")
	if segments[last] == "" {
		return "", ErrInvalidRemote
	}
	return "https://" + host + "/" + strings.Join(segments, "/"), nil
}

// isGitHubShorthand reports whether s (with no scheme) is "owner/repo":
// exactly two non-empty segments, the first of which cannot be a host
// because it has no ".", ":" or "@".
func isGitHubShorthand(s string) bool {
	parts := strings.Split(strings.Trim(s, "/"), "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != "" && !strings.ContainsAny(parts[0], ".:@")
}

func splitPath(p string) []string {
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
}
