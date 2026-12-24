package sched

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	sddbus "github.com/coreos/go-systemd/v22/dbus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDialConfiner_TheConnectionOutlivesTheDialContext pins that ending the
// context a confiner was made with leaves its connection's context alive,
// and that only the confiner's stop ends it: godbus closes a connection once
// its dial context is done, and the daemon's probes cancel theirs on return,
// so every confiner died with its probe.
func TestDialConfiner_TheConnectionOutlivesTheDialContext(t *testing.T) {
	var life context.Context
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	c, err := dialConfiner(ctx, func(dctx context.Context) (*sddbus.Conn, error) {
		life = dctx
		return nil, nil
	})
	require.NoError(t, err)
	cancel()
	assert.NoError(t, life.Err(), "the dial's context ended the connection's")
	c.stop()
	assert.ErrorIs(t, life.Err(), context.Canceled, "the confiner's stop leaves its connection's context running")
}

// TestDialConfiner_AFailedDialEndsTheConnectionsContext pins the other side:
// a dial that fails, or outlasts its context, ends the connection's context,
// so a connection made late is closed rather than left open.
func TestDialConfiner_AFailedDialEndsTheConnectionsContext(t *testing.T) {
	t.Run("the dial fails", func(t *testing.T) {
		var life context.Context
		_, err := dialConfiner(context.Background(), func(dctx context.Context) (*sddbus.Conn, error) {
			life = dctx
			return nil, errors.New("no bus here")
		})
		require.ErrorContains(t, err, "connect to the user's systemd: no bus here")
		assert.ErrorIs(t, life.Err(), context.Canceled)
	})
	t.Run("the dial outlasts its context", func(t *testing.T) {
		lives := make(chan context.Context, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := dialConfiner(ctx, func(dctx context.Context) (*sddbus.Conn, error) {
			lives <- dctx
			<-dctx.Done()
			return nil, dctx.Err()
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		select {
		case <-(<-lives).Done():
		case <-time.After(time.Second):
			t.Fatal("the connection's context outlived a dial that timed out")
		}
	})
}

// TestScopeProps_AFailedScopeIsKept pins what lets the daemon tell an
// out-of-memory kill from a job that vanished: the kill takes the whole
// scope, its shim included, so only systemd can say what happened, and it
// forgets a failed scope that CollectMode has it collect.
func TestScopeProps_AFailedScopeIsKept(t *testing.T) {
	got := map[string]any{}
	for _, p := range scopeProps(ScopeSpec{Unit: "loom-ab-job-1-1.scope", Slice: "loom_ab.slice", CPUWeight: 200}, 42) {
		got[p.Name] = p.Value.Value()
	}
	assert.Equal(t, "inactive", got["CollectMode"])
	assert.Equal(t, "kill", got["OOMPolicy"])
	assert.Equal(t, "loom_ab.slice", got["Slice"])
	assert.Equal(t, uint64(200), got["CPUWeight"])
}

func TestScopeEnd(t *testing.T) {
	unset := uint64(math.MaxUint64)
	cases := []struct {
		name, state string
		props       map[string]any
		want        ScopeEnd
	}{
		{"running", "active", nil, ScopeEnd{Live: true}},
		{"stopping", "deactivating", nil, ScopeEnd{Live: true}},
		{"a state this build doesn't know", "refreshing", nil, ScopeEnd{Live: true}},
		{"ended, or unknown to systemd", "inactive", nil, ScopeEnd{}},
		{"killed by systemd-oomd", "failed", map[string]any{"Result": "oom-kill", "OOMKills": uint64(0), "ManagedOOMKills": uint64(1)},
			ScopeEnd{Failed: true, OOMKiller: "systemd-oomd"}},
		{"killed by the kernel", "failed", map[string]any{"Result": "oom-kill", "OOMKills": uint64(2), "ManagedOOMKills": uint64(0)},
			ScopeEnd{Failed: true, OOMKiller: "the kernel"}},
		{"counts not set", "failed", map[string]any{"Result": "oom-kill", "OOMKills": unset, "ManagedOOMKills": unset},
			ScopeEnd{Failed: true, OOMKiller: "the system"}},
		{"a systemd without the counts", "failed", map[string]any{"Result": "oom-kill"}, ScopeEnd{Failed: true, OOMKiller: "the system"}},
		{"failed for another reason", "failed", map[string]any{"Result": "timeout", "ManagedOOMKills": uint64(1)}, ScopeEnd{Failed: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, scopeEnd(c.state, c.props)) })
	}
}
