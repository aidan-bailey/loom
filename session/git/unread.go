package git

import (
	"regexp"
	"slices"
	"strings"
)

// uncached goes before every command that looks for work in a checkout, so
// that git looks at the files. From its untracked cache git leaves out a
// directory it couldn't list the time before, and gives no second warning; a
// file system monitor's word that nothing changed is taken as it is. Both
// can be on by the user's config or by the index alone, and git passes these
// settings on to the status it runs in a submodule.
var uncached = []string{"-c", "core.untrackedCache=false", "-c", "core.fsmonitor=false"}

// dirtyStatus prints a line for each uncommitted change in a checkout. The
// flags are pinned since a user's own settings can hide both untracked files
// and a submodule's edits.
var dirtyStatus = []string{"status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none"}

// DirtyStatusArgs are the arguments of the git status whose silence lets a
// checkout be deleted: it has uncommitted changes when git prints a line,
// fails, or warns that it may have missed something (UnreadWarning).
func DirtyStatusArgs() []string { return slices.Concat(uncached, dirtyStatus) }

// harmlessWarnings are the lines git prints on stderr about a tree it read
// whole:
//   - advice, on lines of its own ("hint: …");
//   - the notice that an add took a nested repository in as a gitlink, which
//     nestedCheck judges;
//   - the notice that a line ending will be converted (core.autocrlf,
//     core.safecrlf), in git's present wording and the two-line one before it;
//   - a line of a .gitattributes file git can't use, which says how files are
//     converted and never which ones there are.
var harmlessWarnings = regexp.MustCompile(`^(` + strings.Join([]string{
	`hint:.*`,
	`warning: adding embedded git repository: .*`,
	`warning: in the working copy of '.*', (LF|CRLF) will be replaced by (LF|CRLF) the next time Git touches it`,
	`warning: (LF|CRLF) will be replaced by (LF|CRLF) in .*`,
	`The file will have its original line endings in your working directory\.?`,
	`warning: Negative patterns are ignored in git attributes`,
	`Use '\\!' for literal leading exclamation\.`,
	`(.* )?is not a valid attribute name: .+:\d+`,
	`.* not allowed: .*\.gitattributes:\d+`,
}, `|`) + `)$`)

// unreadForms are the ways git names a path it passed over. They come before
// harmlessWarnings, since a line can start with the path: the file f in a
// directory "hint: d" gives "hint: d/f: Permission denied".
var unreadForms = regexp.MustCompile(`^warning: (could not open directory|unable to access) |` +
	`: (Permission denied|Operation not permitted|Input/output error|Stale .*file handle|` +
	`Too many levels of symbolic links|File name too long|Too many open files.*|Cannot allocate memory|` +
	`Not a directory|No such file or directory|No such device.*|Transport endpoint is not connected|` +
	`Value too large for defined data type|Structure needs cleaning|Bad message|Remote I/O error|` +
	`Connection timed out|Host is down|Required key not available)$`)

// UnreadWarning returns the first line of stderr that may say git passed
// over part of the tree, "" when there is none. Git skips a directory it
// can't list or a file it can't stat with only a warning and exits 0, so a
// status that prints nothing may have seen nothing.
//
// It names the harmless lines, not the harmful ones: a message this doesn't
// know, from a newer git or from a clean filter git ran, makes a tree stay,
// where a missed one would let it be deleted. stderr must be of a command
// internalexec.GitCommand built, which keeps git's messages untranslated.
func UnreadWarning(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && (unreadForms.MatchString(line) || !harmlessWarnings.MatchString(line)) {
			return line
		}
	}
	return ""
}
