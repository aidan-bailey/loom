package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/landq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// landqReqRig is a land queue rig with the one check, and its workspace's ID.
func landqReqRig(t *testing.T) (*landqRig, WorkspaceID) {
	t.Helper()
	rig := newLandqRig(t, landqChecksFile(landqCheck("pass", landqPass...)))
	return rig, rig.m.wsIDOf(rig.ws)
}

// landqSwitch sets the rig's in-memory switch, as a workspace loaded with it
// that way would hold it.
func (r *landqRig) landqSwitch(on bool) {
	r.ws.cfg.Mutate(func(c *config.Config) { c.LandQueue = &on })
}

// answered pumps the model's jobs and returns the Reply to req.
func (r *landqRig) answered(req ReqID) Reply {
	r.t.Helper()
	r.pump()
	rep := replyTo(r.events, req)
	require.NotNil(r.t, rep, "a Reply to request %d", req)
	return *rep
}

// landqPacket is a valid JSON packet of exactly n bytes.
func landqPacket(n int) json.RawMessage {
	return json.RawMessage(`"` + strings.Repeat("a", n-2) + `"`)
}

func TestSetLandQueue_WritesTheSwitchToTheWorkspaceConfig(t *testing.T) {
	rig, id := landqReqRig(t)
	rig.landqSwitch(false)
	mark := time.Now()
	rig.m.gate(gateLandQueue).last = mark // not due: only the expedite makes a tick happen

	rig.m.SetLandQueue(id, true, 1)

	require.NoError(t, requestReply(t, rig.m, 1).Err)
	assert.True(t, rig.ws.cfg.GetLandQueueEnabled())
	assert.True(t, config.LoadConfigFrom(rig.ws.ctx.ConfigDir).LandQueueEnabled(), "and the file")
	v, _ := rig.m.Workspace(id)
	assert.True(t, v.Settings.LandQueueEnabled(), "and the published settings")
	assert.True(t, rig.m.gate(gateLandQueue).last.After(mark), "a switch-on ticks the queue at once, not at the next cadence")

	mark = time.Now()
	rig.m.gate(gateLandQueue).last = mark
	rig.m.SetLandQueue(id, false, 2)

	require.NoError(t, requestReply(t, rig.m, 2).Err)
	assert.False(t, rig.ws.cfg.GetLandQueueEnabled())
	assert.False(t, config.LoadConfigFrom(rig.ws.ctx.ConfigDir).LandQueueEnabled(), "off is written too, not left unset")
	assert.True(t, rig.m.gate(gateLandQueue).last.Equal(mark), "switching off ticks nothing")
}

func TestSetLandQueue_RefusesWhatItCannotSwitch(t *testing.T) {
	t.Run("an unserved workspace", func(t *testing.T) {
		rig, _ := landqReqRig(t)

		rig.m.SetLandQueue(99, true, 1)

		r := requestReply(t, rig.m, 1)
		assert.ErrorIs(t, r.Err, ErrRefused)
		assert.Contains(t, r.Err.Error(), "not served")
	})
	t.Run("a workspace with no repository", func(t *testing.T) {
		m := NewForTest(Options{})
		ws := storedWorkspace(t, "global")
		m.SetWorkspacesForTest(ws)

		m.SetLandQueue(m.wsIDOf(ws), true, 1)

		r := requestReply(t, m, 1)
		assert.ErrorIs(t, r.Err, ErrRefused)
		assert.Contains(t, r.Err.Error(), "no repository")
		assert.False(t, ws.cfg.GetLandQueueEnabled())
	})
	t.Run("a save that fails puts the switch back", func(t *testing.T) {
		rig, id := landqReqRig(t)
		rig.landqSwitch(false)
		require.NoError(t, os.MkdirAll(filepath.Join(rig.ws.ctx.ConfigDir, config.ConfigFileName), 0o755), "fixture: the file's path is a directory")

		rig.m.SetLandQueue(id, true, 1)

		assert.ErrorIs(t, requestReply(t, rig.m, 1).Err, ErrRefused)
		assert.False(t, rig.ws.cfg.GetLandQueueEnabled())
	})
}

func TestReadLandQueue_AnswersTheQueueWithoutItsPackets(t *testing.T) {
	rig, id := landqReqRig(t)
	sha := rig.branch("feat-a", "a.txt", "a")
	n := rig.add(landq.Add{Commit: sha, Branch: "feat-a", Packet: landqPacket(1024)})
	other := rig.add(landq.Add{Commit: rig.branch("feat-b", "b.txt", "b"), Branch: "feat-b"})
	st := rig.st()
	st.base = "main"
	st.q.Entries[0].State = landq.Merging
	require.NotNil(t, st.q.Entries[0].Packet, "fixture: the queue holds the packet")

	rig.m.ReadLandQueue(id, 1)

	r := requestReply(t, rig.m, 1)
	require.NoError(t, r.Err)
	v := r.LandQueue
	assert.True(t, v.On)
	assert.Equal(t, "main", v.Base)
	assert.Equal(t, n, v.Active)
	require.Len(t, v.Entries, 2)
	assert.Equal(t, n, v.Entries[0].ID)
	assert.Nil(t, v.Entries[0].Packet, "the packet stays out of the view")
	assert.Equal(t, 1024, v.Entries[0].PacketSize, "its size stays")
	assert.Equal(t, other, v.Entries[1].ID)
	assert.NotNil(t, st.q.Entries[0].Packet, "the queue itself keeps the packet")
	assert.Zero(t, v.Entry)
}

func TestReadLandQueue_AnOffWorkspaceStillAnswersItsEntries(t *testing.T) {
	rig, id := landqReqRig(t)
	rig.add(landq.Add{Commit: rig.branch("feat-a", "a.txt", "a"), Branch: "feat-a"})
	rig.landqSwitch(false)

	rig.m.ReadLandQueue(id, 1)

	r := requestReply(t, rig.m, 1)
	require.NoError(t, r.Err)
	assert.False(t, r.LandQueue.On)
	require.Len(t, r.LandQueue.Entries, 1)
	assert.Equal(t, "feat-a", r.LandQueue.Entries[0].Branch)
}

func TestReadLandQueue_RefusesAWorkspaceItCannotAnswerFor(t *testing.T) {
	rig, _ := landqReqRig(t)
	rig.m.ReadLandQueue(99, 1)
	r := requestReply(t, rig.m, 1)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "not served")

	m := NewForTest(Options{})
	ws := storedWorkspace(t, "global")
	m.SetWorkspacesForTest(ws)
	m.ReadLandQueue(m.wsIDOf(ws), 2)
	r = requestReply(t, m, 2)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "no repository")
}

func TestReadLandQueue_SaysWhyTheQueueWaits(t *testing.T) {
	t.Run("the checks file's fault", func(t *testing.T) {
		rig, id := landqReqRig(t)
		rig.st().cfgErr = "loom-land.json is missing on origin/main"

		rig.m.ReadLandQueue(id, 1)

		v := requestReply(t, rig.m, 1).LandQueue
		assert.Equal(t, "loom-land.json is missing on origin/main", v.Waiting)
		assert.Empty(t, v.Err)
	})
	t.Run("the fetch's fault comes before the checks file's", func(t *testing.T) {
		rig, id := landqReqRig(t)
		st := rig.st()
		st.cfgErr, st.fetchErr = "the checks file", "fetch origin: no route"

		rig.m.ReadLandQueue(id, 1)

		assert.Equal(t, "fetch origin: no route", requestReply(t, rig.m, 1).LandQueue.Waiting)
	})
	t.Run("a wait the last tick decided is the reason", func(t *testing.T) {
		rig, id := landqReqRig(t)
		rig.st().actions = []landq.Action{{Kind: landq.ActWait, Reason: "waiting for origin"}}

		rig.m.ReadLandQueue(id, 1)

		v := requestReply(t, rig.m, 1).LandQueue
		assert.Equal(t, "waiting for origin", v.Waiting)
		assert.Equal(t, rig.st().actions, v.Actions)
	})
	t.Run("a bad queue file is the view's Err", func(t *testing.T) {
		rig, id := landqReqRig(t)
		require.NoError(t, os.MkdirAll(rig.ws.ctx.ConfigDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rig.ws.ctx.ConfigDir, landq.QueueFile), []byte("{not json"), 0o600))

		rig.m.ReadLandQueue(id, 1)

		r := requestReply(t, rig.m, 1)
		require.NoError(t, r.Err, "a read still answers")
		assert.NotEmpty(t, r.LandQueue.Err)
		assert.Equal(t, rig.st().loadErr, r.LandQueue.Err)
		assert.Empty(t, r.LandQueue.Entries)
	})
	t.Run("a queue with nothing wrong says nothing", func(t *testing.T) {
		rig, id := landqReqRig(t)
		rig.m.ReadLandQueue(id, 1)
		v := requestReply(t, rig.m, 1).LandQueue
		assert.Empty(t, v.Waiting)
		assert.Empty(t, v.Err)
	})
}

func TestAddLandQueue_AddsAndAsksForAnEarlyPoll(t *testing.T) {
	rig, id := landqReqRig(t)
	sha := rig.branch("feat-a", "a.txt", "a")
	rig.m.gate(gateLandQueue).last = time.Now() // not due: only the add's own kick makes a tick happen

	rig.m.AddLandQueue(id, landq.Add{Commit: sha, Branch: "feat-a", Key: "ADEVT-1", PullRequest: "pr/7", Packet: landqPacket(64)}, 1)

	r := rig.answered(1)
	require.NoError(t, r.Err)
	assert.EqualValues(t, 1, r.LandQueue.Entry)
	assert.False(t, r.LandQueue.Existed)
	require.Len(t, r.LandQueue.Entries, 1)
	assert.Nil(t, r.LandQueue.Entries[0].Packet)
	assert.Equal(t, 64, r.LandQueue.Entries[0].PacketSize)
	onDisk, err := landq.LoadQueue(rig.st().path)
	require.NoError(t, err)
	e, ok := onDisk.Find(1)
	require.True(t, ok, "the file on disk holds the entry")
	assert.Equal(t, sha, e.Commit)
	assert.Equal(t, "ADEVT-1", e.Key)
	assert.Equal(t, "pr/7", e.PullRequest)
	assert.Len(t, e.Packet, 64, "the file keeps the packet")
	assert.False(t, rig.st().fetched.IsZero(), "the add ticked the queue, which polled origin, with no tick from the test")
	assert.Equal(t, "main", rig.st().base)

	// The pump alone (the Drain/Deliver chain: poll, merge, checks selected,
	// check job submitted; each delivery kicks the next step) took the entry
	// off the queue with no tick forced by the test and the gate still not due.
	e = rig.entry(1)
	assert.Equal(t, landq.Checking, e.State, "the add's own kick drove the entry to its checks")
	require.Len(t, e.Checks, 1)
	assert.NotEmpty(t, e.Checks[0].Runs, "and its check job is submitted")
	// The work queue runs the job and ticks bring the entry to its land.
	rig.until("the land", finished(1))
	assert.Equal(t, landq.Landed, rig.entry(1).State)
}

func TestAddLandQueue_RefusesWhileOffABranchThatIsTheBaseOrAnInvalidBranchName(t *testing.T) {
	sha := func(rig *landqRig) string { return rig.branch("feat-a", "a.txt", "a") }
	for _, tc := range []struct {
		name   string
		setup  func(*landqRig)
		branch string
		why    string
	}{
		{"the switch is off", func(r *landqRig) { r.landqSwitch(false) }, "feat-a", "is off"},
		{"the branch is the base", func(*landqRig) {}, "main", "base branch"},
		{"the branch is not a branch name", func(*landqRig) {}, "bad..name", "not a valid branch name"},
		{"the branch is missing", func(*landqRig) {}, "", "branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, id := landqReqRig(t)
			tc.setup(rig)

			rig.m.AddLandQueue(id, landq.Add{Commit: sha(rig), Branch: tc.branch}, 1)

			r := rig.answered(1)
			require.Error(t, r.Err)
			assert.ErrorIs(t, r.Err, ErrRefused)
			assert.Contains(t, r.Err.Error(), tc.why)
			assert.Empty(t, rig.st().q.Entries, "nothing was added")
			_, err := os.Stat(rig.st().path)
			assert.True(t, os.IsNotExist(err), "and nothing was written")
		})
	}
	t.Run("a good branch is added, the other side of each guard", func(t *testing.T) {
		rig, id := landqReqRig(t)
		rig.m.AddLandQueue(id, landq.Add{Commit: sha(rig), Branch: "feat/a-1"}, 1)
		r := rig.answered(1)
		require.NoError(t, r.Err)
		assert.EqualValues(t, 1, r.LandQueue.Entry)
	})
	t.Run("a bad commit is the queue's own refusal", func(t *testing.T) {
		rig, id := landqReqRig(t)
		rig.m.AddLandQueue(id, landq.Add{Commit: "abc123", Branch: "feat-a"}, 1)
		r := rig.answered(1)
		assert.ErrorIs(t, r.Err, ErrRefused)
		assert.Contains(t, r.Err.Error(), "40 lower-case hex")
		assert.Empty(t, rig.st().q.Entries)
		assert.LessOrEqual(t, rig.st().q.NextID, int64(1), "no ID was spent")
	})
}

func TestAddLandQueue_TheSameCommitGetsItsEntryBack(t *testing.T) {
	rig, id := landqReqRig(t)
	sha := rig.branch("feat-a", "a.txt", "a")
	n := rig.add(landq.Add{Commit: sha, Branch: "feat-a"})

	rig.m.AddLandQueue(id, landq.Add{Commit: sha, Branch: "feat-a"}, 1)

	r := rig.answered(1)
	require.NoError(t, r.Err)
	assert.Equal(t, n, r.LandQueue.Entry)
	assert.True(t, r.LandQueue.Existed)
	assert.Len(t, rig.st().q.Entries, 1)

	other := rig.branch("feat-b", "b.txt", "b")
	rig.m.AddLandQueue(id, landq.Add{Commit: other, Branch: "feat-b"}, 2)
	r = rig.answered(2)
	require.NoError(t, r.Err)
	assert.False(t, r.LandQueue.Existed, "another commit is a new entry")
	assert.Equal(t, n+1, r.LandQueue.Entry)
}

func TestAddLandQueue_AnAddWhoseSwitchWentOffWhileItWasCheckedIsRefused(t *testing.T) {
	rig, id := landqReqRig(t)
	sha := rig.branch("feat-a", "a.txt", "a")
	rig.m.AddLandQueue(id, landq.Add{Commit: sha, Branch: "feat-a"}, 1)
	rig.landqSwitch(false) // between the request and its delivery

	r := rig.answered(1)

	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Empty(t, rig.st().q.Entries)
}

func TestRetryLandQueue_PutsAStoppedEntryNext(t *testing.T) {
	rig, id := landqReqRig(t) // the replies are read without running the jobs the kick queued, so the entries stay where the request left them
	first := rig.add(landq.Add{Commit: rig.branch("feat-a", "a.txt", "a"), Branch: "feat-a"})
	second := rig.add(landq.Add{Commit: rig.branch("feat-b", "b.txt", "b"), Branch: "feat-b"})
	st := rig.st()
	st.q.Entries[1].State = landq.Failed
	st.q.Entries[1].StopReason = "a check failed"

	rig.m.RetryLandQueue(id, second, 1)

	r := requestReply(t, rig.m, 1)
	require.NoError(t, r.Err)
	assert.Equal(t, second, r.LandQueue.Entry)
	assert.Equal(t, landq.Queued, rig.entry(second).State)
	next, _ := rig.st().q.Next()
	assert.Equal(t, second, next.ID, "it goes ahead of the entry that waited")
	assert.Equal(t, landq.Queued, rig.entry(first).State)
	onDisk, err := landq.LoadQueue(st.path)
	require.NoError(t, err)
	saved, _ := onDisk.Find(second)
	assert.Equal(t, landq.Queued, saved.State, "and the file")

	rig.m.RetryLandQueue(id, first, 2)
	r = requestReply(t, rig.m, 2)
	assert.ErrorIs(t, r.Err, ErrRefused, "a queued entry is not stopped")
	assert.Contains(t, r.Err.Error(), "only a conflict or failed entry")
	rig.m.RetryLandQueue(id, 77, 3)
	r = requestReply(t, rig.m, 3)
	assert.ErrorIs(t, r.Err, ErrRefused)
	assert.Contains(t, r.Err.Error(), "no such entry")
}

func TestCancelLandQueue_CancelsAQueuedEntryAtOnceAndTheActiveOneByTheRuleTable(t *testing.T) {
	rig, id := landqReqRig(t) // the replies are read without running the jobs the kick queued, so the entries stay where the request left them
	queued := rig.add(landq.Add{Commit: rig.branch("feat-a", "a.txt", "a"), Branch: "feat-a"})
	active := rig.add(landq.Add{Commit: rig.branch("feat-b", "b.txt", "b"), Branch: "feat-b"})
	rig.st().q.Entries[1].State = landq.Merging

	rig.m.CancelLandQueue(id, queued, 1)

	r := requestReply(t, rig.m, 1)
	require.NoError(t, r.Err)
	assert.Equal(t, queued, r.LandQueue.Entry)
	assert.Equal(t, landq.Cancelled, rig.entry(queued).State, "a queued entry is cancelled at once")

	rig.m.CancelLandQueue(id, active, 2)

	r = requestReply(t, rig.m, 2)
	require.NoError(t, r.Err)
	e := rig.entry(active)
	assert.True(t, e.CancelAsked, "the active entry is asked to stop")
	assert.NotEqual(t, landq.Cancelled, e.State, "the rule table ends it when its action returns")
	onDisk, err := landq.LoadQueue(rig.st().path)
	require.NoError(t, err)
	saved, _ := onDisk.Find(active)
	assert.True(t, saved.CancelAsked, "and the file")

	rig.m.CancelLandQueue(id, queued, 3)
	r = requestReply(t, rig.m, 3)
	assert.ErrorIs(t, r.Err, ErrRefused, "a cancelled entry can't be cancelled again")
}

func TestLandQueueRequests_RefuseWhileTheQueueFileIsUnreadable(t *testing.T) {
	rig, id := landqReqRig(t)
	path := filepath.Join(rig.ws.ctx.ConfigDir, landq.QueueFile)
	require.NoError(t, os.MkdirAll(rig.ws.ctx.ConfigDir, 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{"version": 99, "entries": []}`), 0o600))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	sha := rig.branch("feat-a", "a.txt", "a")

	rig.m.AddLandQueue(id, landq.Add{Commit: sha, Branch: "feat-a"}, 1)
	rig.m.RetryLandQueue(id, 1, 2)
	rig.m.CancelLandQueue(id, 1, 3)

	require.NotEmpty(t, rig.st().loadErr, "fixture: the file does not load")
	for req := ReqID(1); req <= 3; req++ {
		r := rig.answered(req)
		require.Error(t, r.Err, "request %d", req)
		assert.ErrorIs(t, r.Err, ErrRefused)
		assert.Contains(t, r.Err.Error(), rig.st().loadErr, "request %d names the load error", req)
	}
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "the file is untouched")
	assert.Empty(t, rig.st().q.Entries)
}
