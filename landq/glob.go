package landq

import (
	"errors"
	"fmt"
	"strings"
)

// maxGlobBytes is the longest glob loom-land.json may hold.
const maxGlobBytes = 256

// ValidGlob reports why pattern is not a glob MatchPath understands: it is
// empty, longer than 256 bytes, starts with "/" (paths are relative to the
// repository root), has an empty segment ("flow/", "a//b"), a "." or ".."
// segment, or a "**" that is not a whole segment ("a**"). Each of these is a
// glob that can never match a changed path, so a paths check would never run.
func ValidGlob(pattern string) error {
	switch {
	case pattern == "":
		return errors.New("is empty")
	case len(pattern) > maxGlobBytes:
		return fmt.Errorf("is %d bytes, the limit is %d", len(pattern), maxGlobBytes)
	case strings.HasPrefix(pattern, "/"):
		return fmt.Errorf("%q starts with \"/\": a glob is relative to the repository root", pattern)
	}
	for _, seg := range strings.Split(pattern, "/") {
		switch seg {
		case "":
			return fmt.Errorf("%q has an empty segment (a trailing or doubled \"/\"): name what a directory holds with \"dir/**\"", pattern)
		case ".", "..":
			return fmt.Errorf("%q has a %q segment: a changed path never holds one", pattern, seg)
		}
		if seg != "**" && strings.Contains(seg, "**") {
			return fmt.Errorf("%q has a \"**\" that is not a whole segment", pattern)
		}
	}
	return nil
}

// MatchPath reports whether the slash-separated path matches pattern. "*"
// matches any run of characters within one segment, and a segment of "**"
// matches zero or more whole segments, except at the end of a pattern, where
// it matches one or more (so "flow/**" is everything under flow/ and not flow
// itself). There is no "?", character class or escape: every other character
// matches itself.
func MatchPath(pattern, path string) bool {
	if pattern == "" || path == "" {
		return false
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(path, "/"))
}

// matchSegments matches the pattern's segments against the path's by dynamic
// programming over (pattern index, path index), so the cost is O(P*S) however
// many "**" segments the pattern holds: ok[i][j] is whether pat[i:] matches
// segs[j:].
func matchSegments(pat, segs []string) bool {
	p, s := len(pat), len(segs)
	ok := make([][]bool, p+1)
	for i := range ok {
		ok[i] = make([]bool, s+1)
	}
	ok[p][s] = true
	for i := p - 1; i >= 0; i-- {
		for j := s; j >= 0; j-- {
			switch {
			case pat[i] == "**" && i == p-1:
				ok[i][j] = j < s
			case pat[i] == "**":
				ok[i][j] = ok[i+1][j] || (j < s && ok[i][j+1])
			default:
				ok[i][j] = j < s && matchSegment(pat[i], segs[j]) && ok[i+1][j+1]
			}
		}
	}
	return ok[0][0]
}

// matchSegment matches one path segment against a pattern segment whose only
// wildcard is "*".
func matchSegment(pat, s string) bool {
	parts := strings.Split(pat, "*")
	if len(parts) == 1 {
		return pat == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, last)
}
