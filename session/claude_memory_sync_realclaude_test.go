package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
	"github.com/aidan-bailey/loom/session/hooks"
	"github.com/aidan-bailey/loom/session/tmux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRealClaude_MemoryHookFiresUnprompted pins what the synced memory dir
// assumes, against a real interactive Claude launched with the settings loom
// writes for a mapped session (hooks.PrepareMemory): a memory written in the
// managed dir asks no permission, and Claude runs the PostToolUse hook for
// it, unprompted, with the file's absolute path in the payload. The hook
// command here is a script that records its stdin, standing in for
// `loom memory hook`. It spends a few cents of haiku usage on the user's own
// Claude login and leaves a trust entry for its temp repository in
// ~/.claude.json, so it only runs with LOOM_TEST_REAL_CLAUDE=1 and never in
// CI. Claude runs on a private tmux server only.
func TestRealClaude_MemoryHookFiresUnprompted(t *testing.T) {
	if os.Getenv("LOOM_TEST_REAL_CLAUDE") != "1" {
		t.Skip("set LOOM_TEST_REAL_CLAUDE=1 to run against real Claude (costs money)")
	}
	for _, bin := range []string{"tmux", "claude", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo := filepath.Join(root, "repo")
	memDir := filepath.Join(root, "memory")
	require.NoError(t, os.MkdirAll(memDir, 0o700))
	out, err := internalexec.GitCommand(ctx, "", "init", "-q", repo).CombinedOutput()
	require.NoError(t, err, string(out))
	out, err = internalexec.GitCommand(ctx, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init").CombinedOutput()
	require.NoError(t, err, string(out))

	record := filepath.Join(root, "record")
	exe := filepath.Join(root, "record-hook.sh")
	require.NoError(t, os.WriteFile(exe, []byte("#!/bin/sh\ncat >> '"+record+"'\nexit 0\n"), 0o700))
	hooksDir := filepath.Join(root, "hooks")
	_, err = hooks.PrepareMemory(hooksDir, memDir, "", "", &hooks.MemoryHook{Exe: exe, Dir: memDir})
	require.NoError(t, err)

	sock := fmt.Sprintf("loommemsync-%d", os.Getpid())
	tm := func(args ...string) string {
		t.Helper()
		out, err := tmux.CommandOnSocket(ctx, sock, args...).CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	t.Cleanup(func() {
		_ = tmux.CommandOnSocket(ctx, sock, "kill-server").Run()
		time.Sleep(3 * time.Second) // Claude writes its transcript as it exits
	})

	const name = "memsync"
	target := tmux.PaneTarget(name) // the session, not :0: base-index may be 1
	screen := func() string { return tm("capture-pane", "-p", "-J", "-t", target) }
	tm("new-session", "-d", "-s", name, "-x", "250", "-y", "50", "-c", repo)
	// TestMain points CLAUDE_CONFIG_DIR at an empty dir, where Claude is
	// logged out; this Claude runs as the default account, under ~/.claude.
	tm("send-keys", "-t", target, "env -u CLAUDE_CONFIG_DIR claude --model haiku --permission-mode default --settings '"+hooks.SettingsPath(hooksDir)+"'", "Enter")
	const trustDialog = "trust this folder"
	waitForRealClaude(t, screen, 60*time.Second, func() bool {
		s := screen()
		return strings.Contains(s, trustDialog) || strings.Contains(s, "Claude Code")
	})
	if s := screen(); strings.Contains(s, trustDialog) {
		if strings.Contains(s, "❯ No, exit") {
			tm("send-keys", "-t", target, "Down")
		}
		tm("send-keys", "-t", target, "Enter")
	}
	waitForRealClaude(t, screen, 60*time.Second, func() bool {
		s := screen()
		return strings.Contains(s, "Claude Code") && !strings.Contains(s, trustDialog)
	})
	time.Sleep(2 * time.Second) // let the input box take focus
	tm("send-keys", "-t", target, "-l", "Automated test. Use the Write tool to save an auto-memory file named probe.md in your memory directory, then reply DONE.")
	time.Sleep(300 * time.Millisecond)
	tm("send-keys", "-t", target, "Enter")

	probe := filepath.Join(memDir, "probe.md")
	const ask = "Do you want to"
	reported := func() bool {
		for _, p := range recordedWrites(record) {
			if p == probe {
				return true
			}
		}
		return false
	}
	waitForRealClaude(t, screen, 2*time.Minute, func() bool {
		return reported() || strings.Contains(screen(), ask)
	})
	assert.NotContains(t, screen(), ask, "a memory write in the managed dir needs no permission")
	assert.FileExists(t, probe)
	waitForRealClaude(t, screen, 30*time.Second, reported)
}

// recordedWrites is the file path of each Write payload in the record the
// test's hook script appended to: the payloads are JSON values back to back.
func recordedWrites(record string) []string {
	f, err := os.Open(record)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var paths []string
	dec := json.NewDecoder(f)
	for {
		var p struct {
			ToolName  string `json:"tool_name"`
			ToolInput struct {
				FilePath string `json:"file_path"`
			} `json:"tool_input"`
		}
		if err := dec.Decode(&p); err != nil {
			return paths // io.EOF, or a payload cut off mid-write
		}
		if p.ToolName == "Write" {
			paths = append(paths, p.ToolInput.FilePath)
		}
	}
}
