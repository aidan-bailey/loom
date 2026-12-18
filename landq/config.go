package landq

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// ConfigFile is the checks file, tracked at the repository root and read only
// from origin's base branch.
const ConfigFile = "loom-land.json"

// maxConfigBytes is the most loom-land.json may hold.
const maxConfigBytes = 64 << 10

// maxFailedTests is how many failed test names FailedTests returns.
const maxFailedTests = 20

// Config is loom-land.json after ParseConfig: defaults applied, bounds checked.
type Config struct {
	Version int
	Checks  []Check
}

// Check is one check of loom-land.json. It keeps the file's keys as its JSON
// tags: the queue file stores a selected check whole, so a later change to
// loom-land.json never changes a check already selected for an entry.
type Check struct {
	Name           string   `json:"name"`
	Command        []string `json:"command"`
	Mem            int      `json:"mem"`
	CPUs           int      `json:"cpus,omitempty"`
	Locks          []string `json:"locks,omitempty"`
	Timeout        Duration `json:"timeout"`
	When           When     `json:"when,omitzero"`
	FailurePattern string   `json:"failure_pattern,omitempty"`
}

// When says which lands run a check. The zero When is every land. Paths runs
// the check when any changed path matches one of its globs; PathsIgnore runs
// it unless every changed path matches one. At most one is set.
type When struct {
	Paths       []string `json:"paths,omitempty"`
	PathsIgnore []string `json:"paths_ignore,omitempty"`
}

// Duration is a time.Duration whose JSON is a Go duration string ("45m").
type Duration time.Duration

// MarshalJSON writes d as its duration string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON reads a duration string.
func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("a duration is a string such as \"45m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// rawConfig is the file's shape; a pointer tells an absent key from a zero.
type rawConfig struct {
	Version *int        `json:"version"`
	Checks  *[]rawCheck `json:"checks"`
}

type rawCheck struct {
	Name           *string   `json:"name"`
	Command        *[]string `json:"command"`
	Mem            *int      `json:"mem"`
	CPUs           *int      `json:"cpus"`
	Locks          *[]string `json:"locks"`
	Timeout        *string   `json:"timeout"`
	When           *rawWhen  `json:"when"`
	FailurePattern *string   `json:"failure_pattern"`
}

type rawWhen struct {
	Paths       *[]string `json:"paths"`
	PathsIgnore *[]string `json:"paths_ignore"`
}

var checkName = regexp.MustCompile(`^[a-z0-9-]+$`)

// ParseConfig reads loom-land.json: one JSON object of at most 64 KiB with no
// unknown key, the defaults applied and every bound checked. Any fault is an
// error naming the key, and the Config is then zero: the land queue waits for
// a workspace whose file is invalid.
func ParseConfig(data []byte) (Config, error) {
	if len(data) > maxConfigBytes {
		return Config{}, fmt.Errorf("%s is %d bytes, the limit is %d", ConfigFile, len(data), maxConfigBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Config{}, fmt.Errorf("%s is empty", ConfigFile)
	}
	var raw rawConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return Config{}, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("%s: unexpected data after the JSON object", ConfigFile)
	}
	if raw.Version == nil {
		return Config{}, errors.New("version: required")
	}
	if *raw.Version != 1 {
		return Config{}, fmt.Errorf("version: %d is not supported, want 1", *raw.Version)
	}
	if raw.Checks == nil {
		return Config{}, errors.New("checks: required")
	}
	if n := len(*raw.Checks); n < 1 || n > 20 {
		return Config{}, fmt.Errorf("checks: want 1 to 20 checks, got %d", n)
	}
	cfg := Config{Version: 1}
	seen := map[string]int{}
	for i, rc := range *raw.Checks {
		c, err := buildCheck(i, rc)
		if err != nil {
			return Config{}, err
		}
		if j, dup := seen[c.Name]; dup {
			return Config{}, fmt.Errorf("checks[%d].name: %q is also checks[%d]'s", i, c.Name, j)
		}
		seen[c.Name] = i
		cfg.Checks = append(cfg.Checks, c)
	}
	return cfg, nil
}

func buildCheck(i int, raw rawCheck) (Check, error) {
	key := func(k string) string { return fmt.Sprintf("checks[%d].%s", i, k) }
	var c Check
	if raw.Name == nil {
		return Check{}, fmt.Errorf("%s: required", key("name"))
	}
	if n := len(*raw.Name); n < 1 || n > 32 || !checkName.MatchString(*raw.Name) {
		return Check{}, fmt.Errorf("%s: %q is not 1 to 32 characters of a-z, 0-9 and -", key("name"), *raw.Name)
	}
	c.Name = *raw.Name

	if raw.Command == nil {
		return Check{}, fmt.Errorf("%s: required", key("command"))
	}
	if n := len(*raw.Command); n < 1 || n > 32 {
		return Check{}, fmt.Errorf("%s: want 1 to 32 strings, got %d", key("command"), n)
	}
	if (*raw.Command)[0] == "" {
		return Check{}, fmt.Errorf("%s: the first string, the program, is empty", key("command"))
	}
	for _, s := range *raw.Command {
		if strings.ContainsRune(s, 0) {
			return Check{}, fmt.Errorf("%s: a string holds a NUL byte", key("command"))
		}
	}
	c.Command = slices.Clone(*raw.Command)

	if raw.Mem == nil {
		return Check{}, fmt.Errorf("%s: required", key("mem"))
	}
	if *raw.Mem < 1 || *raw.Mem > 64 {
		return Check{}, fmt.Errorf("%s: %d is outside 1 to 64 (whole GB)", key("mem"), *raw.Mem)
	}
	c.Mem = *raw.Mem

	if raw.CPUs != nil {
		if *raw.CPUs < 1 || *raw.CPUs > 256 {
			return Check{}, fmt.Errorf("%s: %d is outside 1 to 256", key("cpus"), *raw.CPUs)
		}
		c.CPUs = *raw.CPUs
	}

	if raw.Locks != nil {
		if len(*raw.Locks) > 8 {
			return Check{}, fmt.Errorf("%s: want at most 8 names, got %d", key("locks"), len(*raw.Locks))
		}
		for j, l := range *raw.Locks {
			if l == "" || len(l) > 64 || strings.ContainsFunc(l, unicode.IsControl) {
				return Check{}, fmt.Errorf("%s[%d]: %q is not 1 to 64 characters without a control character", key("locks"), j, l)
			}
		}
		c.Locks = slices.Clone(*raw.Locks)
	}

	c.Timeout = Duration(60 * time.Minute)
	if raw.Timeout != nil {
		d, err := time.ParseDuration(*raw.Timeout)
		if err != nil {
			return Check{}, fmt.Errorf("%s: %q is not a duration such as \"45m\" or \"2h\"", key("timeout"), *raw.Timeout)
		}
		if d < time.Minute || d > 4*time.Hour {
			return Check{}, fmt.Errorf("%s: %s is outside 1m0s to 4h0m0s", key("timeout"), d)
		}
		c.Timeout = Duration(d)
	}

	if raw.When != nil {
		w, err := buildWhen(key("when"), *raw.When)
		if err != nil {
			return Check{}, err
		}
		c.When = w
	}

	if raw.FailurePattern != nil {
		re, err := regexp.Compile(*raw.FailurePattern)
		if err != nil {
			return Check{}, fmt.Errorf("%s: %w", key("failure_pattern"), err)
		}
		if re.NumSubexp() != 1 {
			return Check{}, fmt.Errorf("%s: %q has %d capture groups, want exactly one (the test name)", key("failure_pattern"), *raw.FailurePattern, re.NumSubexp())
		}
		c.FailurePattern = *raw.FailurePattern
	}
	return c, nil
}

func buildWhen(key string, raw rawWhen) (When, error) {
	if (raw.Paths == nil) == (raw.PathsIgnore == nil) {
		return When{}, fmt.Errorf("%s: want exactly one of paths and paths_ignore", key)
	}
	name, globs := "paths", raw.Paths
	if globs == nil {
		name, globs = "paths_ignore", raw.PathsIgnore
	}
	if n := len(*globs); n < 1 || n > 64 {
		return When{}, fmt.Errorf("%s.%s: want 1 to 64 globs, got %d", key, name, n)
	}
	for j, g := range *globs {
		if err := ValidGlob(g); err != nil {
			return When{}, fmt.Errorf("%s.%s[%d]: %w", key, name, j, err)
		}
	}
	if name == "paths" {
		return When{Paths: slices.Clone(*globs)}, nil
	}
	return When{PathsIgnore: slices.Clone(*globs)}, nil
}

// Select returns the checks a land runs, in the file's order, and the names of
// those it skips. A check with no when runs on every land; a check with paths
// runs when any changed path matches; a check with paths_ignore runs unless
// every changed path matches one of its globs. With no changed path only the
// unconditional checks run.
func (c Config) Select(changed []string) (selected []Check, skipped []string) {
	for _, chk := range c.Checks {
		if chk.When.runs(changed) {
			selected = append(selected, chk)
		} else {
			skipped = append(skipped, chk.Name)
		}
	}
	return selected, skipped
}

func (w When) runs(changed []string) bool {
	switch {
	case len(w.Paths) > 0:
		return slices.ContainsFunc(changed, func(p string) bool { return matchAny(w.Paths, p) })
	case len(w.PathsIgnore) > 0:
		return len(changed) > 0 && slices.ContainsFunc(changed, func(p string) bool { return !matchAny(w.PathsIgnore, p) })
	}
	return true
}

func matchAny(globs []string, p string) bool {
	return slices.ContainsFunc(globs, func(g string) bool { return MatchPath(g, p) })
}

// FailedTests returns the names pattern captures from the lines of a check's
// log, each once in order of first appearance, at most 20. An empty or
// uncompilable pattern, or one that matches nothing, gives nil.
func FailedTests(log []string, pattern string) []string {
	if pattern == "" {
		return nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil || re.NumSubexp() != 1 {
		return nil
	}
	var out []string
	for _, line := range log {
		m := re.FindStringSubmatch(line)
		if m == nil || m[1] == "" || slices.Contains(out, m[1]) {
			continue
		}
		out = append(out, m[1])
		if len(out) == maxFailedTests {
			break
		}
	}
	return out
}
