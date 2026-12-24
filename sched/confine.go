package sched

import "context"

// ScopeSpec is the scope a job's shim creates for itself (spec.json's
// scope; cgroup spec §5.1).
type ScopeSpec struct {
	Unit      string `json:"unit"`
	Slice     string `json:"slice"`
	CPUWeight uint64 `json:"cpu_weight"`
}

// SliceProps are what the daemon sets on its jobs' slice (cgroup spec §5.2).
type SliceProps struct {
	CPUWeight      uint64
	MemoryMaxBytes uint64 // 0: no limit
}

// ScopeEnd is how a job's scope ended, as the user's service manager tells
// it. The zero value is an end that was no failure, and any end of a scope
// the manager no longer knows.
type ScopeEnd struct {
	// Live is set while it has not ended: a process of it is left, or the
	// manager has yet to see that none is.
	Live bool
	// Failed is set when the manager calls it failed, and so keeps it until
	// ForgetScope.
	Failed bool
	// OOMKiller names what killed it for want of memory ("systemd-oomd", "the
	// kernel", or "the system" when the manager doesn't say which), "" for any
	// other end.
	OOMKiller string
}

// Confiner is the user's service manager as the queue drives it (cgroup
// spec §5). Every call waits on D-Bus: the model makes them from a spawned
// job, never on its loop.
type Confiner interface {
	// JoinScope creates s as a transient scope holding pid, and returns
	// once systemd has started it.
	JoinScope(ctx context.Context, s ScopeSpec, pid int) error
	// EnsureSlice sets name's properties, creating it when nothing has.
	EnsureSlice(ctx context.Context, name string, p SliceProps) error
	// SetMemoryHigh sets unit's MemoryHigh; 0 is no limit.
	SetMemoryHigh(ctx context.Context, unit string, bytes uint64) error
	// Freeze and Thaw pause and resume every process of unit.
	Freeze(ctx context.Context, unit string) error
	Thaw(ctx context.Context, unit string) error
	// ScopeEnd says how unit, a job's scope, ended.
	ScopeEnd(ctx context.Context, unit string) (ScopeEnd, error)
	// ForgetScope drops unit, a failed scope: until then the manager keeps it
	// loaded, for ScopeEnd to read.
	ForgetScope(ctx context.Context, unit string) error
	// Close drops the connection.
	Close()
}
