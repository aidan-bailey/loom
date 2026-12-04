package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aidan-bailey/loom/core/rpc"
	"github.com/aidan-bailey/loom/internal/daemon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reported struct{ dir, rel, agent string }

func hookRun(t *testing.T, input, dir string) []reported {
	t.Helper()
	var got []reported
	runMemoryHook(strings.NewReader(input), "launch1", dir, func(d, rel, agent string) error {
		got = append(got, reported{d, rel, agent})
		return nil
	})
	return got
}

func payload(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	require.NoError(t, err)
	return string(b)
}

func TestRunMemoryHook_ReportsAWriteInsideTheDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	in := payload(t, map[string]any{
		"cwd": "/work", "agent_type": "Explore",
		"tool_input":    map[string]any{"file_path": filepath.Join(dir, "sub", "topic.md"), "content": "x"},
		"tool_response": map[string]any{"type": "create"},
	})
	assert.Equal(t, []reported{{dir, "sub/topic.md", "Explore"}}, hookRun(t, in, dir))
}

func TestRunMemoryHook_MainThreadHasNoAgentType(t *testing.T) {
	dir := t.TempDir()
	in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, "a.md")}})
	assert.Equal(t, []reported{{dir, "a.md", ""}}, hookRun(t, in, dir))
}

func TestRunMemoryHook_RelativePathJoinsCwd(t *testing.T) {
	dir := t.TempDir()
	in := payload(t, map[string]any{"cwd": dir, "tool_input": map[string]any{"file_path": "notes/x.md"}})
	assert.Equal(t, []reported{{dir, "notes/x.md", ""}}, hookRun(t, in, dir))

	none := payload(t, map[string]any{"tool_input": map[string]any{"file_path": "x.md"}})
	assert.Empty(t, hookRun(t, none, dir), "a relative path with no cwd is nowhere")
}

func TestRunMemoryHook_IgnoresPathsOutsideTheDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	for _, p := range []string{
		filepath.Join(filepath.Dir(dir), "memory-other", "a.md"),
		filepath.Join(filepath.Dir(dir), "a.md"),
		filepath.Join(dir, "..", "a.md"),
		"/etc/passwd.md",
		dir,
	} {
		in := payload(t, map[string]any{"cwd": dir, "tool_input": map[string]any{"file_path": p}})
		assert.Empty(t, hookRun(t, in, dir), p)
	}
}

func TestRunMemoryHook_IgnoresMemoryMDAndInvalidNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"MEMORY.md", "memory.md", "a.txt", ".hidden.md", "a b.md", "a/b/c/d/e.md"} {
		in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, name)}})
		assert.Empty(t, hookRun(t, in, dir), name)
	}
	// The ordinary case still reports.
	in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, "ok.md")}})
	assert.Len(t, hookRun(t, in, dir), 1)
}

func TestRunMemoryHook_IgnoresAFailedCall(t *testing.T) {
	dir := t.TempDir()
	in := payload(t, map[string]any{
		"tool_input":    map[string]any{"file_path": filepath.Join(dir, "a.md")},
		"tool_response": "Error: permission denied",
	})
	assert.Empty(t, hookRun(t, in, dir))
}

func TestRunMemoryHook_IgnoresGarbageAndMissingFlags(t *testing.T) {
	dir := t.TempDir()
	assert.Empty(t, hookRun(t, "not json", dir))
	assert.Empty(t, hookRun(t, "", dir))
	in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, "a.md")}})
	called := false
	runMemoryHook(strings.NewReader(in), "", dir, func(string, string, string) error { called = true; return nil })
	runMemoryHook(strings.NewReader(in), "l", "", func(string, string, string) error { called = true; return nil })
	assert.False(t, called)
}

// countingReader serves n bytes of a payload that starts as valid JSON,
// then padding, and counts what was read.
type countingReader struct {
	left, read int
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), c.left)
	for i := range n {
		p[i] = ' '
	}
	c.left -= n
	c.read += n
	return n, nil
}

func TestRunMemoryHook_DrainsAHugeInput(t *testing.T) {
	const size = 20 << 20
	r := &countingReader{left: size}
	runMemoryHook(r, "l", t.TempDir(), func(string, string, string) error {
		t.Fatal("reported a payload that is only padding")
		return nil
	})
	assert.Equal(t, size, r.read, "Claude's write must not fail: every byte is read")
	assert.Zero(t, r.left)
}

func TestMemoryHookCmd_ExitsZeroWithNoDaemon(t *testing.T) {
	prev := Dial
	t.Cleanup(func() { Dial = prev })
	dialed := 0
	Dial = func() (*rpc.Client, error) { dialed++; return nil, daemon.ErrNoDaemon }
	dir := t.TempDir()
	in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, "a.md")}})

	cmd := newMemoryCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(in))
	cmd.SetArgs([]string{"hook", "--launch", "l1", "--dir", dir})

	require.NoError(t, cmd.Execute())
	assert.Equal(t, 1, dialed, "it tried the daemon")
	assert.Empty(t, out.String(), "quietly")
}

func TestMemoryHookCmd_ExitsZeroOnBadFlagsAndAnyDialError(t *testing.T) {
	prev := Dial
	t.Cleanup(func() { Dial = prev })
	Dial = func() (*rpc.Client, error) { return nil, errors.New("boom") }
	dir := t.TempDir()
	in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, "a.md")}})

	for _, args := range [][]string{
		{"hook", "--launch", "l1", "--dir", dir},
		{"hook", "--nonsense"},
		{"hook"},
	} {
		cmd := newMemoryCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetIn(strings.NewReader(in))
		cmd.SetArgs(args)
		assert.NoError(t, cmd.Execute(), args)
		assert.Empty(t, out.String(), args)
	}
}

func TestMemoryHookCmd_NeverJoins(t *testing.T) {
	prevJoin, prevDial := Join, Dial
	t.Cleanup(func() { Join, Dial = prevJoin, prevDial })
	Join = func() (*rpc.Client, error) {
		t.Fatal("the memory hook must never start or join a daemon")
		return nil, nil
	}
	Dial = func() (*rpc.Client, error) { return nil, daemon.ErrNoDaemon }
	dir := t.TempDir()
	in := payload(t, map[string]any{"tool_input": map[string]any{"file_path": filepath.Join(dir, "a.md")}})

	cmd := newMemoryCmd()
	cmd.SetIn(strings.NewReader(in))
	cmd.SetArgs([]string{"hook", "--launch", "l1", "--dir", dir})
	require.NoError(t, cmd.Execute())
}
