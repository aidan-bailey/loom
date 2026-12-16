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
// repository root), or has a "**" that is not a whole segment ("a**").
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

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return len(segs) > 0
			}
			for skip := 0; skip <= len(segs); skip++ {
				if matchSegments(pat[1:], segs[skip:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 || !matchSegment(pat[0], segs[0]) {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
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
