package landq

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// check builds one check object around the required keys, with extra keys
// merged over them (a nil value removes the key).
func check(extra map[string]any) map[string]any {
	m := map[string]any{"name": "a", "command": []string{"true"}, "mem": 1}
	for k, v := range extra {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return m
}

func file(checks ...map[string]any) map[string]any {
	return map[string]any{"version": 1, "checks": checks}
}

func enc(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return data
}

func mustParse(t *testing.T, s string) Config {
	t.Helper()
	cfg, err := ParseConfig([]byte(s))
	require.NoError(t, err)
	return cfg
}

func names(checks []Check) []string {
	var out []string
	for _, c := range checks {
		out = append(out, c.Name)
	}
	return out
}

func strs(n int, s string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func TestParseConfig_AnyFaultInvalidatesTheWholeFile(t *testing.T) {
	many := make([]map[string]any, 21)
	for i := range many {
		many[i] = check(map[string]any{"name": fmt.Sprintf("c%d", i)})
	}
	withFile := func(m map[string]any) []byte { return enc(t, m) }
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"unknown top-level key", []byte(`{"version":1,"checks":[{"name":"a","command":["x"],"mem":1}],"extra":1}`), "unknown field"},
		{"unknown check key", []byte(`{"version":1,"checks":[{"name":"a","command":["x"],"mem":1,"nope":1}]}`), "unknown field"},
		{"version missing", []byte(`{"checks":[{"name":"a","command":["x"],"mem":1}]}`), "version: required"},
		{"version 2", []byte(`{"version":2,"checks":[{"name":"a","command":["x"],"mem":1}]}`), "version: 2"},
		{"checks missing", []byte(`{"version":1}`), "checks: required"},
		{"checks empty", []byte(`{"version":1,"checks":[]}`), "checks: want 1 to 20"},
		{"21 checks", withFile(map[string]any{"version": 1, "checks": many}), "checks: want 1 to 20"},
		{"two checks named alike", withFile(file(check(nil), check(nil))), "checks[1].name"},

		{"name missing", withFile(file(check(map[string]any{"name": nil}))), "checks[0].name: required"},
		{"name capitalised", withFile(file(check(map[string]any{"name": "Race"}))), "checks[0].name"},
		{"name of 33 characters", withFile(file(check(map[string]any{"name": strings.Repeat("a", 33)}))), "checks[0].name"},
		{"name with underscore", withFile(file(check(map[string]any{"name": "a_b"}))), "checks[0].name"},
		{"name empty", withFile(file(check(map[string]any{"name": ""}))), "checks[0].name"},

		{"command missing", withFile(file(check(map[string]any{"command": nil}))), "checks[0].command: required"},
		{"command empty", withFile(file(check(map[string]any{"command": []string{}}))), "checks[0].command: want 1 to 32"},
		{"command of 33 strings", withFile(file(check(map[string]any{"command": strs(33, "x")}))), "checks[0].command: want 1 to 32"},
		{"command with an empty program", withFile(file(check(map[string]any{"command": []string{"", "x"}}))), "checks[0].command: the first string"},

		{"mem missing", withFile(file(check(map[string]any{"mem": nil}))), "checks[0].mem: required"},
		{"mem 0", withFile(file(check(map[string]any{"mem": 0}))), "checks[0].mem: 0"},
		{"mem 65", withFile(file(check(map[string]any{"mem": 65}))), "checks[0].mem: 65"},

		{"cpus 0", withFile(file(check(map[string]any{"cpus": 0}))), "checks[0].cpus: 0"},
		{"cpus 257", withFile(file(check(map[string]any{"cpus": 257}))), "checks[0].cpus: 257"},

		{"nine locks", withFile(file(check(map[string]any{"locks": strs(9, "l")}))), "checks[0].locks: want at most 8"},
		{"a lock of 65 characters", withFile(file(check(map[string]any{"locks": []string{strings.Repeat("l", 65)}}))), "checks[0].locks[0]"},

		{"timeout under a minute", withFile(file(check(map[string]any{"timeout": "30s"}))), "checks[0].timeout: 30s"},
		{"timeout over four hours", withFile(file(check(map[string]any{"timeout": "5h"}))), "checks[0].timeout: 5h0m0s"},
		{"timeout that is no duration", withFile(file(check(map[string]any{"timeout": "soon"}))), "checks[0].timeout: \"soon\""},

		{"when empty", withFile(file(check(map[string]any{"when": map[string]any{}}))), "checks[0].when: want exactly one"},
		{"when with both", withFile(file(check(map[string]any{"when": map[string]any{"paths": []string{"a"}, "paths_ignore": []string{"b"}}}))), "checks[0].when: want exactly one"},
		{"when with an empty glob", withFile(file(check(map[string]any{"when": map[string]any{"paths": []string{"a", ""}}}))), "checks[0].when.paths[1]"},
		{"when with a rooted glob", withFile(file(check(map[string]any{"when": map[string]any{"paths_ignore": []string{"/a"}}}))), "checks[0].when.paths_ignore[0]"},
		{"when with a directory glob", withFile(file(check(map[string]any{"when": map[string]any{"paths": []string{"a/**", "flow/"}}}))), `checks[0].when.paths[1]: "flow/" has an empty segment`},
		{"when with no globs", withFile(file(check(map[string]any{"when": map[string]any{"paths": []string{}}}))), "checks[0].when.paths: want 1 to 64"},

		{"failure_pattern that does not compile", withFile(file(check(map[string]any{"failure_pattern": "("}))), "checks[0].failure_pattern"},
		{"failure_pattern with no group", withFile(file(check(map[string]any{"failure_pattern": "FAIL"}))), "0 capture groups"},
		{"failure_pattern with two groups", withFile(file(check(map[string]any{"failure_pattern": "(a)(b)"}))), "2 capture groups"},

		{"file over 64 KiB", []byte(`{"version":1,"checks":[],"x":"` + strings.Repeat("a", 64<<10) + `"}`), "the limit is"},
		{"empty file", []byte("  \n"), "is empty"},
		{"two objects", []byte(`{"version":1,"checks":[{"name":"a","command":["x"],"mem":1}]} {}`), "unexpected data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfig(tc.data)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Equal(t, Config{}, cfg)
		})
	}
}

func TestParseConfig_TheBoundsThemselvesAreValid(t *testing.T) {
	twenty := make([]map[string]any, 20)
	for i := range twenty {
		twenty[i] = check(map[string]any{"name": fmt.Sprintf("c%d", i)})
	}
	cfg, err := ParseConfig(enc(t, map[string]any{"version": 1, "checks": twenty}))
	require.NoError(t, err)
	assert.Len(t, cfg.Checks, 20)

	cfg, err = ParseConfig(enc(t, file(check(map[string]any{
		"name":    strings.Repeat("a", 31) + "-",
		"command": strs(32, "x"),
		"mem":     64,
		"cpus":    256,
		"locks":   append(strs(7, "l"), strings.Repeat("l", 64)),
		"timeout": "4h",
		"when":    map[string]any{"paths": []string{strings.Repeat("a", 256)}},
	}))))
	require.NoError(t, err)
	assert.Equal(t, 64, cfg.Checks[0].Mem)

	cfg, err = ParseConfig(enc(t, file(check(map[string]any{"mem": 1, "cpus": 1, "timeout": "1m"}))))
	require.NoError(t, err)
	assert.Equal(t, Duration(time.Minute), cfg.Checks[0].Timeout)
}

func TestParseConfig_AppliesTheDefaults(t *testing.T) {
	cfg := mustParse(t, `{"version":1,"checks":[{"name":"a","command":["true"],"mem":2}]}`)
	require.Len(t, cfg.Checks, 1)
	c := cfg.Checks[0]
	assert.Equal(t, Duration(60*time.Minute), c.Timeout)
	assert.Equal(t, 0, c.CPUs)
	assert.Empty(t, c.Locks)
	assert.Equal(t, When{}, c.When)
	sel, skip := cfg.Select([]string{"anything"})
	assert.Equal(t, []string{"a"}, names(sel))
	assert.Empty(t, skip)
}

const specExample = `{
  "version": 1,
  "checks": [
    { "name": "race",
      "command": ["go", "test", "-race", "-count=1", "-timeout", "30m", "./..."],
      "mem": 4, "timeout": "45m",
      "failure_pattern": "^\\s*--- FAIL: (\\S+)" },
    { "name": "lint", "command": ["bash", "script/land-lint.sh"], "mem": 3 },
    { "name": "docs", "command": ["go", "test", "./tools/claudemd/"], "mem": 2 },
    { "name": "web", "command": ["bash", "script/land-web.sh"], "mem": 4,
      "when": { "paths": ["internal/web/ui/**", "internal/web/dist/**", "tools/webshot/**"] } },
    { "name": "flow", "command": ["bash", "flow/lib/test.sh"], "mem": 2,
      "when": { "paths": ["flow/**"] } }
  ]
}`

func TestParseConfig_TheSpecsExampleParses(t *testing.T) {
	cfg := mustParse(t, specExample)
	assert.Equal(t, []string{"race", "lint", "docs", "web", "flow"}, names(cfg.Checks))
	race := cfg.Checks[0]
	assert.Equal(t, Duration(45*time.Minute), race.Timeout)
	assert.Equal(t, `^\s*--- FAIL: (\S+)`, race.FailurePattern)
	assert.Equal(t, []string{"flow/**"}, cfg.Checks[4].When.Paths)

	sel, skip := cfg.Select([]string{"flow/lib/test.sh"})
	assert.Equal(t, []string{"race", "lint", "docs", "flow"}, names(sel))
	assert.Equal(t, []string{"web"}, skip)
}

func TestSelect_RunsByWhen(t *testing.T) {
	cfg := mustParse(t, `{"version":1,"checks":[
  {"name":"always","command":["true"],"mem":1},
  {"name":"web","command":["true"],"mem":1,"when":{"paths":["internal/web/ui/**"]}},
  {"name":"code","command":["true"],"mem":1,"when":{"paths_ignore":["docs/**","**/*.md"]}}]}`)
	sel, skip := cfg.Select([]string{"docs/a.md", "README.md"})
	assert.Equal(t, []string{"always"}, names(sel))
	assert.Equal(t, []string{"web", "code"}, skip)
	sel, _ = cfg.Select([]string{"docs/a.md", "core/x.go"})
	assert.Equal(t, []string{"always", "code"}, names(sel)) // paths_ignore: runs unless every path matches
	sel, _ = cfg.Select(nil)
	assert.Equal(t, []string{"always"}, names(sel)) // no changed path: only unconditional checks
	sel, skip = cfg.Select([]string{"core/x.go", "internal/web/ui/src/a.ts"})
	assert.Equal(t, []string{"always", "web", "code"}, names(sel))
	assert.Empty(t, skip)
}

func TestDuration_JSONIsAGoDurationString(t *testing.T) {
	data, err := json.Marshal(Check{Name: "a", Timeout: Duration(45 * time.Minute)})
	require.NoError(t, err)
	assert.Contains(t, string(data), `"timeout":"45m0s"`)
	assert.NotContains(t, string(data), `"when"`)
	var back Check
	require.NoError(t, json.Unmarshal(data, &back))
	assert.Equal(t, Duration(45*time.Minute), back.Timeout)
	assert.Error(t, json.Unmarshal([]byte(`{"timeout":30}`), &back))
	assert.Error(t, json.Unmarshal([]byte(`{"timeout":"soon"}`), &back))
}

func TestFailedTests_NamesWhatThePatternCaptures(t *testing.T) {
	const pattern = `^\s*--- FAIL: (\S+)`
	log := []string{"--- FAIL: TestA (0.01s)", "    --- FAIL: TestA/sub (0.00s)", "ok", "--- FAIL: TestA (0.01s)"}
	assert.Equal(t, []string{"TestA", "TestA/sub"}, FailedTests(log, pattern))

	var many []string
	for i := range 25 {
		many = append(many, fmt.Sprintf("--- FAIL: Test%02d (0s)", i))
	}
	got := FailedTests(many, pattern)
	require.Len(t, got, 20)
	assert.Equal(t, "Test00", got[0])
	assert.Equal(t, "Test19", got[19])

	assert.Nil(t, FailedTests(log, ""))
	assert.Nil(t, FailedTests(log, "("))
	assert.Nil(t, FailedTests([]string{"ok"}, pattern))
}
