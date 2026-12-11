package core

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/session"
)

// CommandsView is a session's slash commands as ReadCommands answers: the
// entries in the order its Claude lists them (a name listed twice is listed
// twice), and when the list last changed (the loom mod posts only on a
// change, and a hello counts as one).
type CommandsView struct {
	Entries []CommandEntry
	At      time.Time
}

// CommandEntry is one listed command and what a chat may do with it.
type CommandEntry struct {
	Name string
	// Description is the one line Claude's typeahead shows, cut at
	// maxCommandDescription characters.
	Description string
	// Source is where the command comes from: Claude's builtin, plugin, user
	// and mcp, with user split into project (a file in the session's
	// project, found by labelCommands) and user.
	Source string
	// Plugin is the plugin that added the command, when Claude says.
	Plugin string
	// Args is what the command takes from a chat (commandRule): none,
	// optional or required.
	Args string
	// Runnable is whether send runs the command from a chat, and Refusal the
	// text it answers when not (commandRule): Runnable is Refusal == "".
	Runnable bool
	Refusal  string
}

// commandsResult is ReadCommands' job result.
type commandsResult struct {
	view CommandsView
	err  error
}

// ReadCommands answers with the Reply's Commands: the slash commands session
// id's Claude lists (its loom mod's last list), each marked with its source
// and with whether send runs it from a chat, by the rules send applies
// (commandRule). Refused as send is for a session that is not a started,
// running Claude, and for a list there is none to give: a launch with no
// mod, a mod that has not said hello or predates slash commands, and a list
// that is empty, which is a failed listing since a Claude always lists its
// built-ins. The list is the model's copy, current to within a poll of the
// mod; only the labelling reads files, in a job.
func (m *Model) ReadCommands(id InstanceID, req ReqID) {
	inst, _, ok := m.admit(opReadCommands, id, req)
	if !ok {
		return
	}
	l := m.linkFor(inst)
	if why := listRefusal(inst, l); why != "" {
		m.refuse(req, id, fmt.Errorf("%s %s: %s", opReadCommands, inst.Title, why))
		return
	}
	m.spawn(m.track(req, id, readCommandsJob(inst, slices.Clone(l.listed), maps.Clone(l.commands), l.listedAt, inst.GetWorktreePath(), inst.Path)))
}

// listRefusal is why l has no list to show, or "" when it has one. Its texts
// are commandRefusal's where they fit; a listing has no command to send
// again, so a mod that has not said hello is told to try again.
func listRefusal(inst *session.Instance, l *modLink) string {
	switch {
	case l.live == modAbsent:
		return webNoModReason(inst)
	case l.commands == nil && l.live == modLive:
		return "this session's loom mod predates slash commands: pause and resume the session to update it"
	case l.commands == nil:
		return "this session's loom mod has not said hello yet: try again in a moment"
	case len(l.listed) == 0:
		return "this session's Claude has not listed its commands yet: try again in a moment"
	}
	return ""
}

// readCommandsJob is ReadCommands' job: it labels listed against the files of
// the session's worktree, main checkout and Claude config dir, and rules each
// entry with commands, the model's name → built-in map, as send does. Its
// inputs are copies captured on the loop. A config dir loom can't name leaves
// every user entry user (labelCommands).
func readCommandsJob(inst *session.Instance, listed []ModCommand, commands map[string]bool, at time.Time, worktree, mainRoot string) Job {
	return func() any {
		configDir, err := inst.ClaudeConfigDir()
		if err != nil {
			log.For("core").Debug("commands.no_config_dir", "instance", inst.Title, "err", err)
			configDir = ""
		}
		labelled := labelCommands(listed, worktree, mainRoot, configDir)
		entries := make([]CommandEntry, len(labelled))
		for i, c := range labelled {
			args, refusal := commandRule(c.Name, c.Source, commands[c.Name])
			entries[i] = CommandEntry{
				Name: c.Name, Description: c.Description, Source: c.Source, Plugin: c.Plugin,
				Args: args, Runnable: refusal == "", Refusal: refusal,
			}
		}
		return commandsResult{view: CommandsView{Entries: entries, At: at}}
	}
}

// commandFile is where a command's file would be, as a path under a
// `.claude` folder, and which of its two folders it is in.
type commandFile struct {
	kind string // "skills" or "commands"
	rel  string
}

// commandFiles are the files a user command called name may come from: the
// skill folder's SKILL.md (skills/<name>/SKILL.md) and the command file
// (commands/<path>.md), whose path is the name with each ':' a '/' (a command
// in a subfolder). A name that would leave the folder (a separator, an empty
// or dot component) has no file for that kind, so a listed name never makes
// loom look outside the folders.
func commandFiles(name string) []commandFile {
	var files []commandFile
	if safePathPart(name) {
		files = append(files, commandFile{"skills", filepath.Join("skills", name, "SKILL.md")})
	}
	parts := strings.Split(name, ":")
	if slices.IndexFunc(parts, func(p string) bool { return !safePathPart(p) }) < 0 {
		files = append(files, commandFile{"commands", filepath.Join("commands", filepath.Join(parts...)+".md")})
	}
	return files
}

// safePathPart reports whether s is one path component: not empty, not dot
// or dot-dot, and no separator.
func safePathPart(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

// fileAt reports whether path is a file, with an error for a stat that
// failed for any reason but the path not being there.
func fileAt(path string) (bool, error) {
	fi, err := os.Stat(path)
	switch {
	case err == nil:
		return !fi.IsDir(), nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// projectRoots are the roots a project's skills and commands are read from:
// the worktree's, or for a kind whose folder (<worktree>/.claude/<kind>) the
// worktree lacks at its root, the main checkout's, as Claude does. A kind
// whose folder can't be told apart (a failed stat) has no root.
func projectRoots(worktree, mainRoot string) map[string]string {
	roots := map[string]string{}
	for _, kind := range []string{"skills", "commands"} {
		if worktree != "" {
			fi, err := os.Stat(filepath.Join(worktree, ".claude", kind))
			switch {
			case err == nil && fi.IsDir():
				roots[kind] = worktree
				continue
			case err != nil && !errors.Is(err, fs.ErrNotExist):
				continue
			}
		}
		roots[kind] = mainRoot
	}
	return roots
}

// labelCommands is list with each user entry whose file is the project's
// marked project: Claude calls both the project's own commands and the
// person's user, and a picker wants them apart. An entry is project when a
// skill or command file of its name (commandFiles) is under the project's
// `.claude` folder (projectRoots) and not under configDir, the Claude config
// dir: the person's wins a tie, as Claude's precedence does. Best-effort, as
// loom reads no frontmatter: a skill whose frontmatter name differs from its
// folder, a `.claude` folder nested below the worktree's root and a plugin's
// skill a project vendors stay user. An entry stays user whenever loom can't
// look in the person's folders: with no configDir, or when a stat there fails
// for any reason but the file not being there, so the label never claims
// project without having checked. Entries of every other source, and
// everything but Source, are as given; list is not changed.
func labelCommands(list []ModCommand, worktree, mainRoot, configDir string) []ModCommand {
	out := slices.Clone(list)
	if configDir == "" {
		return out
	}
	roots := projectRoots(worktree, mainRoot)
	for i, c := range out {
		if c.Source == "user" && projectCommand(c.Name, configDir, roots) {
			out[i].Source = "project"
		}
	}
	return out
}

// projectCommand reports whether the user command name is the project's (see
// labelCommands).
func projectCommand(name, configDir string, roots map[string]string) bool {
	files := commandFiles(name)
	for _, f := range files {
		if found, err := fileAt(filepath.Join(configDir, f.rel)); found || err != nil {
			return false
		}
	}
	for _, f := range files {
		root := roots[f.kind]
		if root == "" {
			continue
		}
		if found, _ := fileAt(filepath.Join(root, ".claude", f.rel)); found {
			return true
		}
	}
	return false
}
