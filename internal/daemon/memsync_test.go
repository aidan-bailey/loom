package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/aidan-bailey/loom/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceNameFor_FindsTheRegisteredName(t *testing.T) {
	global := globalDir(t)
	toy := config.Workspace{Name: "toy", Path: t.TempDir()}
	other := config.Workspace{Name: "other", Path: t.TempDir()}
	require.NoError(t, config.SaveWorkspaceRegistry(&config.WorkspaceRegistry{Workspaces: []config.Workspace{toy, other}}))

	assert.Equal(t, "toy", workspaceNameFor(config.WorkspaceConfigDir(&toy)))
	assert.Equal(t, "other", workspaceNameFor(config.WorkspaceConfigDir(&other)+string(filepath.Separator)), "a trailing separator is the same dir")
	assert.Empty(t, workspaceNameFor(global), "the global dir is no workspace's")
	assert.Empty(t, workspaceNameFor(filepath.Join(t.TempDir(), ".loom")), "an unregistered dir")
}

func TestWorkspaceNameFor_AnUnreadableRegistryNamesNothing(t *testing.T) {
	global := globalDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(global, "workspaces.json"), []byte("{not json"), 0o600))

	assert.Empty(t, workspaceNameFor(filepath.Join(t.TempDir(), ".loom")))
}

func TestStartMemorySync_StartsUnderTheGlobalDirAndCloses(t *testing.T) {
	global := globalDir(t)

	s := startMemorySync(global, func(string) {})

	require.NotNil(t, s)
	s.Close()
}

type recordingSink struct {
	mu    sync.Mutex
	texts []string
}

func (s *recordingSink) NotifyInfo(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.texts = append(s.texts, text)
}

func (s *recordingSink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.texts...)
}

func TestNoticeRelay_HoldsWhatCameBeforeTheLoopAndSendsTheRestStraightOn(t *testing.T) {
	r := &noticeRelay{}
	r.notify("unreadable record")
	r.notify("key refused")

	sink := &recordingSink{}
	held := r.attach(sink)

	assert.Equal(t, []string{"unreadable record", "key refused"}, held, "the warnings of the boot window are handed back, in order")
	assert.Empty(t, sink.got(), "attach itself shows nothing: the caller keeps them for the first client")
	r.notify("later")
	assert.Equal(t, []string{"later"}, sink.got(), "after attach a warning goes to the loop")
	assert.Empty(t, r.attach(sink), "nothing is handed back twice")
}

// Notices racing the attach are shown exactly once, wherever they land.
func TestNoticeRelay_ANoticeDuringAttachIsNeitherLostNorRepeated(t *testing.T) {
	const n = 200
	r := &noticeRelay{}
	sink := &recordingSink{}
	var held []string
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			r.notify(strconv.Itoa(i))
		}
	}()
	held = r.attach(sink)
	wg.Wait()

	seen := map[string]int{}
	for _, s := range append(held, sink.got()...) {
		seen[s]++
	}
	assert.Len(t, seen, n)
	for s, c := range seen {
		assert.Equal(t, 1, c, "notice %s", s)
	}
}
