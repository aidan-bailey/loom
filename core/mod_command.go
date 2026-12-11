package core

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxModCommands bounds the slash commands a mod's list may hold; past it
// the rest are dropped.
const maxModCommands = 2000

// maxCommandDescription bounds, in characters, a listed command's
// description; the mod cuts it too.
const maxCommandDescription = 300

// maxListedName and maxListedPlugin bound, in bytes, a listed command's name
// and its plugin's.
const (
	maxListedName   = 256
	maxListedPlugin = 128
)

// maxCommandOutput bounds, in characters, a command's output in the notice
// that reports it.
const maxCommandOutput = 2000

// commandName is a slash command's name as a reply and a mod's list give it:
// 1 to 128 letters, digits, '_', '-' and ':' (a plugin's commands are
// plugin:name). A path's second '/' fails it, so a reply that starts with a
// path stays a message.
var commandName = regexp.MustCompile(`^[A-Za-z0-9_:-]{1,128}$`)

// commandSources are the sources $.command.list() gives.
var commandSources = map[string]bool{"builtin": true, "plugin": true, "user": true, "mcp": true}

// slashCommand is a reply that runs a slash command: its name, without the
// slash, and its arguments.
type slashCommand struct {
	name, args string
}

// parseCommand reports whether text is a slash command: once trimmed, a
// first word of '/' and a name (commandName), the rest its arguments.
func parseCommand(text string) (slashCommand, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return slashCommand{}, false
	}
	word, rest := text, ""
	if end := strings.IndexFunc(text, unicode.IsSpace); end >= 0 {
		word, rest = text[:end], text[end:]
	}
	if !commandName.MatchString(word[1:]) {
		return slashCommand{}, false
	}
	return slashCommand{name: word[1:], args: strings.TrimSpace(rest)}, true
}

// command is msg's slash command, when it is one: only a CLI or a web
// message runs one, and every other origin's text goes as a prompt.
func (msg Message) command() (slashCommand, bool) {
	if !msg.Origin.needsMod() {
		return slashCommand{}, false
	}
	return parseCommand(msg.Text)
}

// commandsOf is the list a mod gives (its hello, ModCommands), by name: true
// for a name any of its entries gives as a built-in (a built-in and a user
// skill can share one, and which runs is Claude's to say). An entry whose
// name or source the model doesn't take is dropped, and every entry past
// maxModCommands. nil for a hello that listed none: an older mod, which
// can't run a command.
func commandsOf(list []ModCommand) map[string]bool {
	if list == nil {
		return nil
	}
	list = list[:min(len(list), maxModCommands)]
	out := make(map[string]bool, len(list))
	for _, c := range list {
		if commandName.MatchString(c.Name) && commandSources[c.Source] {
			out[c.Name] = out[c.Name] || c.Source == "builtin"
		}
	}
	return out
}

// listedOf is a mod's list as the model keeps it to show: the entries in
// Claude's order, duplicates kept, looser than commandsOf, since a list shows
// what Claude offers and not only what runs. An entry is kept when its name
// is 1 to maxListedName bytes of valid UTF-8 with no control character (an
// MCP prompt's "server:prompt (MCP)" passes) and its source one Claude gives;
// its description is cut to maxCommandDescription characters and its plugin
// to maxListedPlugin bytes. Only the first maxModCommands entries are read,
// as commandsOf reads them. nil for nil: an older mod.
func listedOf(list []ModCommand) []ModCommand {
	if list == nil {
		return nil
	}
	list = list[:min(len(list), maxModCommands)]
	out := make([]ModCommand, 0, len(list))
	for _, c := range list {
		if !listedName(c.Name) || !commandSources[c.Source] {
			continue
		}
		if r := []rune(c.Description); len(r) > maxCommandDescription {
			c.Description = string(r[:maxCommandDescription])
		}
		c.Plugin = cutBytes(c.Plugin, maxListedPlugin)
		out = append(out, c)
	}
	return out
}

// listedName reports whether name may be listed: 1 to maxListedName bytes of
// valid UTF-8 with no control character.
func listedName(name string) bool {
	if name == "" || len(name) > maxListedName || !utf8.ValidString(name) {
		return false
	}
	return !strings.ContainsFunc(name, unicode.IsControl)
}

// cutBytes is s cut to at most n bytes, on a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// recordCommands records list as the commands the link's mod lists: the
// names send judges by (commandsOf), the entries a list shows (listedOf) and
// when. A nil list (an older mod's hello) leaves both nil.
func (l *modLink) recordCommands(list []ModCommand) {
	l.commands = commandsOf(list)
	l.listed = listedOf(list)
	l.listedAt = time.Now()
}

// ModCommands records the commands launch's mod lists after its hello, as
// its hello's list is recorded: Claude gained or lost one mid-session. A post
// from another poller than the recorded hello's is ErrModSuperseded and
// changes nothing; one before any hello is recorded (askLink), since after a
// daemon restart the new link has none until the mod's next failed call. It
// changes nothing about the link's liveness. A nil list (a body whose
// commands are null or absent) is recorded as an empty one: only a hello
// that lists none means an older mod.
func (m *Model) ModCommands(launch, poller string, commands []ModCommand) error {
	_, l, err := m.askLink(launch, poller)
	if err != nil {
		return err
	}
	if commands == nil {
		commands = []ModCommand{}
	}
	l.recordCommands(commands)
	return nil
}

// commandRefusal is why cmd, sent as msg, can't run on the launch l links,
// or "" when it can. A command needs the mod's list, so an older mod, or one
// that has not said hello, is refused. compact, clear and model are the
// built-ins a reply may run whatever the list says, each finishing on its
// own (a bare /model opens a menu); reload-skills is a fourth, run only when
// the session's Claude lists it. Any other built-in is refused, and so is a
// name the session's Claude doesn't list, an alias among them. commandRule
// decides what a chat may do with a listed name, for this refusal and for
// the list a client shows.
func commandRefusal(msg Message, cmd slashCommand, l *modLink) string {
	switch {
	case msg.Origin == OriginCLI && msg.From != "":
		return "a slash command takes no --from"
	case l.commands == nil && l.live == modLive:
		return "this session's loom mod predates slash commands: pause and resume the session to update it"
	case l.commands == nil:
		return "this session's loom mod has not said hello yet: send the command again in a moment"
	}
	builtin, listed := l.commands[cmd.name]
	if !listed && !runsUnlisted(cmd.name) {
		return fmt.Sprintf("this session's Claude has no /%s command", cmd.name)
	}
	args, refusal := commandRule(cmd.name, "", builtin)
	switch {
	case refusal != "":
		return refusal
	case args == argsNone && cmd.args != "":
		return fmt.Sprintf("/%s takes no arguments", cmd.name)
	case args == argsRequired && cmd.args == "":
		return "/model needs a model name: a bare /model opens a menu nobody can answer"
	}
	return ""
}

// The arguments a command takes from a chat, as commandRule gives them.
const (
	argsNone     = "none"
	argsOptional = "optional"
	argsRequired = "required"
)

// runsUnlisted reports whether a reply may run the built-in name without the
// session's Claude listing it: compact, clear and model.
func runsUnlisted(name string) bool {
	return name == "compact" || name == "clear" || name == "model"
}

// commandRule is what a chat may do with the listed command name, whose
// source is Claude's ("" when send asks, which doesn't know it) and whose
// builtin is whether any entry of that name is a built-in: the arguments it
// takes (argsNone for clear and for the built-in reload-skills, argsRequired
// for model, else argsOptional) and the text send refuses it with, "" when a
// reply may run it. The refusal is per name: a user skill sharing a
// built-in's name gets the built-in's, as send does. A name commandName
// fails is refused, since send takes such a text as a message: an MCP
// prompt's with its own words, any other with the neutral ones.
func commandRule(name, source string, builtin bool) (args, refusal string) {
	args = argsOptional
	switch {
	case name == "clear", name == "reload-skills" && builtin:
		args = argsNone
	case name == "model":
		args = argsRequired
	}
	switch {
	case !commandName.MatchString(name) && source == "mcp":
		return args, "loom doesn't run an MCP server's prompt from a chat"
	case !commandName.MatchString(name):
		return args, fmt.Sprintf("loom can't send /%s from a chat: its name has characters a reply can't carry", name)
	case !builtin, runsUnlisted(name), name == "reload-skills":
		return args, ""
	}
	return args, fmt.Sprintf("/%s is a built-in loom doesn't run from a reply: it may open a menu or end the session", name)
}

// commandResult is what a command's run tells its sender: its output after
// its name, cut at maxCommandOutput characters, or that it ran, when it
// printed nothing (as /compact, /model and a skill do).
func commandResult(name, args, output string) string {
	output = strings.TrimSpace(output)
	if output == "" {
		return strings.TrimSpace("Ran /"+name+" "+args) + "."
	}
	if r := []rune(output); len(r) > maxCommandOutput {
		output = string(r[:maxCommandOutput]) + "…"
	}
	return "/" + name + ": " + output
}
