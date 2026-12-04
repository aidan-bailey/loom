package memsync

import (
	"regexp"
	"strings"
)

// IndexFile is Claude's index file. Weaver generates it from the topic
// files and never stores it, so loom writes it locally and never pushes it.
const IndexFile = "MEMORY.md"

const (
	maxPathBytes = 255
	maxSegments  = 4
)

var pathSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// ValidPath reports whether rel is a memory file path Weaver accepts: at
// most 255 bytes and four "/"-separated segments, each a plain name that
// starts with a letter, digit or "_", ending in ".md". The root MEMORY.md,
// in any case, is the generated index and never a topic file; "sub/MEMORY.md"
// is an ordinary one.
func ValidPath(rel string) bool {
	if rel == "" || len(rel) > maxPathBytes || strings.EqualFold(rel, IndexFile) || !strings.HasSuffix(rel, ".md") {
		return false
	}
	segments := strings.Split(rel, "/")
	if len(segments) > maxSegments {
		return false
	}
	for _, s := range segments {
		if !pathSegment.MatchString(s) {
			return false
		}
	}
	return true
}
