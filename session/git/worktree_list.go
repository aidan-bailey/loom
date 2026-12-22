package git

import (
	"regexp"
	"strings"
)

// worktreeEntry is a worktree as the repository registers it. head is ""
// when it has no commit yet, and branch is the full ref it has checked out.
type worktreeEntry struct {
	path, head, branch string
	detached, prunable bool
	// unread is set when git lists the worktree without being able to read
	// its HEAD.
	unread bool
	// garbled is set when the entry doesn't read as git writes one: a line
	// break in the path splits it, and path is only its first part.
	garbled bool
}

// worktreeHeadLine is the line git writes below a worktree's path, but for a
// bare repository's.
var worktreeHeadLine = regexp.MustCompile(`^HEAD [0-9a-f]{40,64}$`)

// parseWorktreeList reads the output of `git worktree list --porcelain`, the
// main checkout first. The form without -z, which git has only since 2.36.
// It writes a path as it is, unquoted, so a line break in one shows only as a
// line where HEAD belongs. A line it doesn't know anywhere else is one a
// newer git added, and is passed over.
func parseWorktreeList(out string) []worktreeEntry {
	out = strings.TrimSuffix(out, "\n\n")
	if out == "" {
		return nil
	}
	var trees []worktreeEntry
	for _, block := range strings.Split(out, "\n\n") {
		var e worktreeEntry
		lines := strings.Split(block, "\n")
		if path, ok := strings.CutPrefix(lines[0], "worktree "); ok {
			e.path = path
		}
		e.garbled = e.path == "" || len(lines) < 2 ||
			(lines[1] != "bare" && !worktreeHeadLine.MatchString(lines[1]))
		for n, line := range lines[1:] {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "HEAD":
				e.garbled = e.garbled || n > 0
				if strings.Trim(value, "0") != "" {
					e.head = value
				}
			case "branch":
				e.branch = value
			case "detached":
				e.detached = true
			case "prunable":
				e.prunable = true
			}
		}
		e.unread = e.head == "" && e.branch == ""
		trees = append(trees, e)
	}
	return trees
}
