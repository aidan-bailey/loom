package config

import (
	"fmt"
	"slices"
)

// Settings is config.json's content: every persisted field, with the
// getters that read them. A plain value: the model hands copies of it
// across the boundary (core.WorkspaceView.Settings), and the TUI's
// settings overlay edits its own Config built from one (FromSettings).
// Config embeds it beside the mutex that guards the live, shared copy;
// JSON flattens the embedded struct, so config.json's format is the one
// Config always had.
type Settings struct {
	// DefaultProgram is the default program to run in new instances
	DefaultProgram string `json:"default_program"`
	// BranchPrefix is the prefix used for git branches created by the application.
	BranchPrefix string `json:"branch_prefix"`
	// BaseBranch names the branch new session worktrees are cut from.
	// Empty means auto-detect (origin/HEAD, then main, then master, then
	// whatever the root repo currently has checked out), cut from the local
	// branch or origin's copy, whichever is ahead — see git.ResolveBase. DefaultConfig deliberately leaves it empty:
	// unlike BranchPrefix there is no sensible universal literal, and
	// auto-detect is correct for main/master/develop repos alike.
	// Read through GetBaseBranch.
	BaseBranch string `json:"base_branch,omitempty"`
	// Profiles is a list of named program profiles.
	Profiles []Profile `json:"profiles,omitempty"`
	// ClaudeRemoteControl controls whether new Claude sessions launch
	// with `--remote-control` (named after the session title). It is a
	// pointer so a config file predating this field (nil) is treated as
	// enabled rather than taking the bool zero value; only an explicit
	// false disables it. Read it through RemoteControlEnabled.
	ClaudeRemoteControl *bool `json:"claude_remote_control,omitempty"`
	// ClaudeLoomContext controls whether new Claude sessions launch with
	// --append-system-prompt-file pointing at loom's embedded context
	// file (see session.WriteLoomContextFiles). nil is treated as enabled
	// (read via LoomContextEnabled), matching ClaudeRemoteControl. A no-op
	// for agents other than Claude.
	ClaudeLoomContext *bool `json:"claude_loom_context,omitempty"`
	// ClaudeSubagentTracking controls whether the subagents and teammates
	// loom's hooks track are shown, as a count on rail cards and as rows
	// on overview cards (see session/subagent). Every Claude launch gets
	// the hooks regardless, since they also carry status, the session ID
	// and the last message. nil is treated as enabled (read via
	// SubagentTrackingEnabled), matching ClaudeLoomContext. Takes effect
	// at once.
	ClaudeSubagentTracking *bool `json:"claude_subagent_tracking,omitempty"`
	// Flow controls whether new Claude sessions get the agent flow: the
	// `flow` plugin, its git guard hook and its context fragment (see
	// session.SetFlowEnabled). nil is treated as enabled (read via
	// FlowEnabled), matching ClaudeLoomContext.
	Flow *bool `json:"flow,omitempty"`
	// Watch switches the issue watcher on for this workspace (`loom
	// watch on`): the daemon starts a session per labelled GitHub issue
	// and follows its PR (see package watch). nil is off (read via
	// WatchEnabled), unlike Flow: nothing acts on a repository until
	// someone says so. Stored in the workspace's own config.json.
	Watch *bool `json:"watch,omitempty"`
	// PushOnCommit switches push on commit on for this workspace: the
	// daemon pushes each session's branch to origin whenever its head
	// moves, a plain push of existing commits only (core's pusher). nil is
	// off (read via PushOnCommitEnabled), like Watch: nothing is published
	// until someone says so. Stored in the workspace's own config.json.
	PushOnCommit *bool `json:"push_on_commit,omitempty"`
	// LandQueue switches the land queue on for this workspace (`loom
	// land-queue on`): the daemon lands queued commits as merges on
	// origin's base branch once the checks in loom-land.json pass (core's
	// landq). nil is off (read via LandQueueEnabled), like Watch: nothing
	// is pushed to the base until someone says so. Stored in the
	// workspace's own config.json.
	LandQueue *bool `json:"land_queue,omitempty"`
	// ClaudePermissionMode is the --permission-mode value new Claude
	// sessions launch with. Unlike ClaudeRemoteControl, DefaultConfig
	// sets this explicitly to "default" rather than leaving it nil — nil
	// only occurs for a config.json predating this field, and is
	// treated identically to "default" (no flag injected; Claude
	// chooses, as ClaudePermissionModes says). Read it through
	// PermissionMode.
	ClaudePermissionMode *string `json:"claude_permission_mode,omitempty"`
	// Theme names the active UI color theme (see ui.ThemeNames).
	// Empty (pre-existing config files) means the default theme.
	// Read through GetTheme.
	Theme string `json:"theme,omitempty"`
	// ClaudeTmpArchiveDir relocates the zips loom archives Claude's
	// per-session temp dirs into (session.ClaudeTmpArchiveDir): every
	// workspace's archives go under it, each workspace in its own
	// subfolder. Read from the global config.json only. Empty (the
	// default) keeps each workspace's archives in its own loom config
	// folder. Absolute, or starting with ~. Read through
	// ClaudeTmpArchiveRoot.
	ClaudeTmpArchiveDir string `json:"claude_tmp_archive_dir,omitempty"`
	// SessionTmpDir relocates the directory that holds every session's
	// temp dir (session.SessionTmpRoot), one subfolder a session, which a
	// launch names in TMPDIR. Read from the global config.json only, at
	// each launch. Empty (the default) keeps it at <global dir>/tmp.
	// Absolute, or starting with ~. Read through SessionTmpRoot.
	SessionTmpDir string `json:"session_tmp_dir,omitempty"`
	// BuildSweepAfterHours turns the build sweep on (session/buildsweep):
	// every 30 minutes the daemon deletes the Rust executables in idle and
	// paused sessions' target dirs that have gone unused this many hours.
	// 0, the default, leaves it off. Read from the global config.json
	// only, at each sweep, so an edit takes effect without a restart.
	// Read through GetBuildSweepAfterHours.
	BuildSweepAfterHours int `json:"build_sweep_after_hours,omitempty"`
	// HeadroomProxy controls whether new Claude sessions launch with
	// ANTHROPIC_BASE_URL pointed at Headroom's proxy (see
	// session.HeadroomProxyEnv). A no-op for agents other than Claude.
	// Loom does not start or manage the headroom proxy process itself —
	// the user is expected to have it running separately. Defaults to
	// off (DefaultConfig sets it explicitly to false) since it's
	// opt-in. Mutually exclusive with ClaudeRemoteControl: enabling one
	// disables the other, enforced in the Claude Preferences toggle
	// handler, the Session Launch Options modal, and defensively again
	// in launch.Compose so a hand-edited config.json with both
	// fields true still can't launch both at once. Read it through
	// HeadroomProxyEnabled.
	HeadroomProxy *bool `json:"headroom_proxy,omitempty"`
	// ClaudeModel is the --model value new Claude sessions launch with.
	// Values are short CLI aliases (not versioned IDs) so the list
	// stays valid as new models ship without a code change. "default"
	// is a no-op — Claude's own default applies. Read it through Model.
	ClaudeModel *string `json:"claude_model,omitempty"`
	// ClaudeEffort is the --effort value new Claude sessions launch
	// with. "default" is a no-op — Claude's own default applies. Read
	// it through Effort.
	ClaudeEffort *string `json:"claude_effort,omitempty"`
	// CacheTTL1h controls whether new Claude sessions launch with
	// ENABLE_PROMPT_CACHING_1H=1 (see session.CacheTTL1hEnv), extending
	// Claude's prompt cache from the default 5-minute TTL to 1 hour. A
	// no-op for agents other than Claude. Defaults to off (DefaultConfig
	// sets it explicitly to false) since it's opt-in. Read it through
	// CacheTTL1hEnabled.
	CacheTTL1h *bool `json:"cache_ttl_1h,omitempty"`
	// Claude1MContext controls whether new Claude sessions launch with
	// the [1m] long-context suffix appended to their --model alias
	// (e.g. "sonnet[1m]"). A no-op for agents other than Claude, and
	// for aliases that don't accept the suffix (see
	// ClaudeModelSupports1M). Defaults to off (DefaultConfig sets it
	// explicitly to false) since it's opt-in. Read it through
	// Context1MEnabled.
	Claude1MContext *bool `json:"claude_1m_context,omitempty"`
	// Scheduler holds the work queue's caps and defaults (see
	// sched.Resolve). Read from the global config.json only, at every
	// admission pass, so a hand edit applies without a restart; a
	// workspace's config.json never holds it. nil is the block absent: every
	// field takes the host's default. Read it through GetScheduler.
	Scheduler *SchedulerSettings `json:"scheduler,omitempty"`
	// Feedback holds the feedback inbox's settings (session feedback spec
	// §5, §7): the workspace a fix session starts in, and the grouper. Read
	// from the global config.json only, by the model, which rereads it from
	// disk; it is a field here so a settings save keeps it. nil is the block
	// absent. Read it through GetFeedback.
	Feedback *FeedbackSettings `json:"feedback,omitempty"`
	// Attention holds the stop classifier's settings (stop verdicts spec
	// §6). Read from the global config.json only, by the model, which
	// rereads it from disk; it is a field here so a settings save keeps it.
	// nil is the block absent. Read it through GetAttention.
	Attention *AttentionSettings `json:"attention,omitempty"`
}

// FeedbackSettings is the global config.json's "feedback" block: the
// workspace a fix session starts in, and the grouper, a headless Claude
// shaped like the scheduler's agent (feedback.Resolve).
type FeedbackSettings struct {
	Workspace string         `json:"workspace,omitempty"`
	Grouper   *AgentSettings `json:"grouper,omitempty"`
}

// clone deep-copies s: its grouper block is its own.
func (s FeedbackSettings) clone() FeedbackSettings {
	if s.Grouper != nil {
		g := *s.Grouper
		g.Enabled = clonePtr(s.Grouper.Enabled)
		s.Grouper = &g
	}
	return s
}

// AttentionSettings is the global config.json's "attention" block: the stop
// classifier, a headless Claude that judges each stopped turn's last message
// (attention.Resolve). An absent or 0 field takes its default.
type AttentionSettings struct {
	Enabled     *bool  `json:"enabled,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	MaxParallel int    `json:"max_parallel,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

// clone deep-copies s.
func (s AttentionSettings) clone() AttentionSettings {
	s.Enabled = clonePtr(s.Enabled)
	return s
}

// SchedulerSettings is the global config.json's "scheduler" block. A 0 or
// absent field takes the host's default (sched.Resolve).
type SchedulerSettings struct {
	CPUs               int            `json:"cpus,omitempty"`
	MemoryGB           int            `json:"memory_gb,omitempty"`
	IOJobs             int            `json:"io_jobs,omitempty"`
	DefaultClaim       *ClaimSettings `json:"default_claim,omitempty"`
	StarveAfterMinutes int            `json:"starve_after_minutes,omitempty"`
	KeepFinished       int            `json:"keep_finished,omitempty"`
	AgentJobs          int            `json:"agent_jobs,omitempty"` // agent jobs of one account that run at once (flow in loom part 3a)
	Agent              *AgentSettings `json:"agent,omitempty"`
	// ReleasePastPeaks lets a running job's hold fall below its claim once
	// its own past runs show its peaks are behind it; absent means true.
	ReleasePastPeaks *bool `json:"release_past_peaks,omitempty"`
	// ReleaseUnused lets a running job's reservation shrink towards the most
	// it has used, once it has run a few minutes; absent means true.
	ReleaseUnused *bool `json:"release_unused,omitempty"`
	// Contain runs each job in its own systemd scope, with greedy admission
	// and the ladder (cgroup spec §10); absent means true. JobsCPUWeight is
	// the jobs slice's CPUWeight.
	Contain       *bool `json:"contain,omitempty"`
	JobsCPUWeight int   `json:"jobs_cpu_weight,omitempty"`
	// Greedy admission (cgroup spec §10): the headroom kept for everything
	// outside the queue, the CPU pressure past which no job starts, and the
	// summed core claims allowed, as a multiple of cpus.
	InteractiveReserveGB int `json:"interactive_reserve_gb,omitempty"`
	CPUPressurePct       int `json:"cpu_pressure_pct,omitempty"`
	CPUOvercommit        int `json:"cpu_overcommit,omitempty"`
	// Borrow lets a job greedy admission holds back start on memory the
	// running jobs claim but don't use, giving it back when memory gets
	// tight (memory borrowing spec §9); absent means false.
	Borrow *bool `json:"borrow,omitempty"`
	// Explore lets a quiet host run a job wider than its claim to learn how
	// its command scales (exploration spec §5); absent means true.
	Explore *bool `json:"explore,omitempty"`
}

// AgentSettings is the scheduler block's "agent": the advisor, a headless
// Claude that estimates a job no run has measured (sched/advisor). An
// absent or 0 field takes its default (advisor.Resolve).
type AgentSettings struct {
	Enabled     *bool  `json:"enabled,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	Account     string `json:"account,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

// ClaimSettings is the default claim of a job that names none: whole cores
// and whole GB. A 0 field takes the host's default.
type ClaimSettings struct {
	CPUs     int `json:"cpus,omitempty"`
	MemoryGB int `json:"memory_gb,omitempty"`
}

// Clone deep-copies s: its default claim, its agent block and every switch
// are its own.
func (s SchedulerSettings) Clone() SchedulerSettings {
	out := s
	out.DefaultClaim = clonePtr(s.DefaultClaim)
	out.ReleasePastPeaks = clonePtr(s.ReleasePastPeaks)
	out.ReleaseUnused = clonePtr(s.ReleaseUnused)
	out.Contain = clonePtr(s.Contain)
	out.Borrow = clonePtr(s.Borrow)
	out.Explore = clonePtr(s.Explore)
	if s.Agent != nil {
		a := *s.Agent
		a.Enabled = clonePtr(s.Agent.Enabled)
		out.Agent = &a
	}
	return out
}

// Clone deep-copies s: Profiles and every pointer field are its own.
func (s Settings) Clone() Settings {
	out := s
	out.Profiles = slices.Clone(s.Profiles)
	out.ClaudeRemoteControl = clonePtr(s.ClaudeRemoteControl)
	out.ClaudeLoomContext = clonePtr(s.ClaudeLoomContext)
	out.ClaudeSubagentTracking = clonePtr(s.ClaudeSubagentTracking)
	out.Flow = clonePtr(s.Flow)
	out.Watch = clonePtr(s.Watch)
	out.PushOnCommit = clonePtr(s.PushOnCommit)
	out.LandQueue = clonePtr(s.LandQueue)
	out.ClaudePermissionMode = clonePtr(s.ClaudePermissionMode)
	out.HeadroomProxy = clonePtr(s.HeadroomProxy)
	out.ClaudeModel = clonePtr(s.ClaudeModel)
	out.ClaudeEffort = clonePtr(s.ClaudeEffort)
	out.CacheTTL1h = clonePtr(s.CacheTTL1h)
	out.Claude1MContext = clonePtr(s.Claude1MContext)
	if s.Scheduler != nil {
		block := s.Scheduler.Clone()
		out.Scheduler = &block
	}
	if s.Feedback != nil {
		block := s.Feedback.clone()
		out.Feedback = &block
	}
	if s.Attention != nil {
		block := s.Attention.clone()
		out.Attention = &block
	}
	return out
}

// clonePtr returns a pointer to a copy of *p, or nil.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// FromSettings builds a Config holding a copy of s: a new object with its
// own lock, for a caller that edits settings without touching anyone
// else's (the TUI's settings overlay).
func FromSettings(s Settings) *Config { return &Config{Settings: s.Clone()} }

// Snapshot is a deep copy of the settings, taken under the lock.
func (c *Config) Snapshot() Settings {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Settings.Clone()
}

// ReplaceSettings replaces every setting with a copy of s, under the lock.
func (c *Config) ReplaceSettings(s Settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Settings = s.Clone()
}

// GetBranchPrefix returns BranchPrefix. Config's own GetBranchPrefix reads
// it under the lock.
func (s Settings) GetBranchPrefix() string { return s.BranchPrefix }

// GetBaseBranch returns BaseBranch (see Config.GetBaseBranch).
func (s Settings) GetBaseBranch() string { return s.BaseBranch }

// GetTheme returns the configured UI theme name (see Config.GetTheme).
func (s Settings) GetTheme() string { return s.Theme }

// GetBuildSweepAfterHours returns BuildSweepAfterHours, with a negative
// value read as 0: the build sweep off.
func (s Settings) GetBuildSweepAfterHours() int { return max(s.BuildSweepAfterHours, 0) }

// MaxBuildSweepAfterHours is the largest build sweep threshold: a year.
const MaxBuildSweepAfterHours = 8760

// ValidateBuildSweepAfterHours refuses a build sweep threshold outside 0
// (off) to MaxBuildSweepAfterHours.
func ValidateBuildSweepAfterHours(hours int) error {
	if hours < 0 || hours > MaxBuildSweepAfterHours {
		return fmt.Errorf("the build sweep threshold must be 0 (off) to %d hours, not %d", MaxBuildSweepAfterHours, hours)
	}
	return nil
}

// GetFeedback returns a deep copy of the feedback block, or the zero value
// when it is absent (every field takes its default).
func (s Settings) GetFeedback() FeedbackSettings {
	if s.Feedback == nil {
		return FeedbackSettings{}
	}
	return s.Feedback.clone()
}

// GetAttention returns a deep copy of the attention block, or the zero value
// when there is none.
func (s Settings) GetAttention() AttentionSettings {
	if s.Attention == nil {
		return AttentionSettings{}
	}
	return s.Attention.clone()
}

// GetScheduler returns a deep copy of the scheduler block, or the zero value
// when there is none: every field then takes the host's default
// (sched.Resolve). Config's own GetScheduler reads it under the lock.
func (s Settings) GetScheduler() SchedulerSettings {
	if s.Scheduler == nil {
		return SchedulerSettings{}
	}
	return s.Scheduler.Clone()
}

// ClaudeTmpArchiveRoot returns ClaudeTmpArchiveDir with a leading ~
// expanded, or "" when it is unset. A value that is not absolute after
// expansion is an error: the caller keeps the default location rather than
// archive relative to whatever directory loom runs in.
func (s Settings) ClaudeTmpArchiveRoot() (string, error) {
	if s.ClaudeTmpArchiveDir == "" {
		return "", nil
	}
	return resolveEnvDir("claude_tmp_archive_dir", s.ClaudeTmpArchiveDir)
}

// SessionTmpRoot returns SessionTmpDir with a leading ~ expanded, or ""
// when it is unset. A value that is not absolute after expansion is an
// error: the caller keeps the default location.
func (s Settings) SessionTmpRoot() (string, error) {
	if s.SessionTmpDir == "" {
		return "", nil
	}
	return resolveEnvDir("session_tmp_dir", s.SessionTmpDir)
}

// RemoteControlEnabled reports whether new Claude sessions should launch
// with the --remote-control flag. Defaults to true when unset so the
// feature is on out of the box; only an explicit false disables it.
func (s Settings) RemoteControlEnabled() bool {
	return s.ClaudeRemoteControl == nil || *s.ClaudeRemoteControl
}

// LoomContextEnabled reports whether new Claude sessions should launch
// with loom's context file injected. nil (unset) is treated as enabled,
// mirroring RemoteControlEnabled. Read only from the main goroutine.
func (s Settings) LoomContextEnabled() bool {
	return s.ClaudeLoomContext == nil || *s.ClaudeLoomContext
}

// SubagentTrackingEnabled reports whether the subagents loom's hooks track
// are shown. nil (unset) is treated as enabled, mirroring
// LoomContextEnabled. Read only from the main goroutine.
func (s Settings) SubagentTrackingEnabled() bool {
	return s.ClaudeSubagentTracking == nil || *s.ClaudeSubagentTracking
}

// FlowEnabled reports whether new Claude sessions get the agent flow. nil
// (unset) is treated as enabled, mirroring LoomContextEnabled.
func (s Settings) FlowEnabled() bool { return s.Flow == nil || *s.Flow }

// WatchEnabled reports whether the issue watcher runs for this workspace.
// nil (unset) is off.
func (s Settings) WatchEnabled() bool { return s.Watch != nil && *s.Watch }

// PushOnCommitEnabled reports whether the daemon pushes this workspace's
// sessions' branches on every commit.
func (s Settings) PushOnCommitEnabled() bool { return s.PushOnCommit != nil && *s.PushOnCommit }

// LandQueueEnabled reports whether the land queue runs for this workspace.
// nil (unset) is off.
func (s Settings) LandQueueEnabled() bool { return s.LandQueue != nil && *s.LandQueue }

// GetLandQueueEnabled returns LandQueueEnabled under the config lock: the
// model's health tick reads it while `loom land-queue on` writes it.
func (c *Config) GetLandQueueEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Settings.LandQueueEnabled()
}

// GetWatchEnabled returns WatchEnabled under the config lock: the model's
// health tick reads it while `loom watch on` writes it.
func (c *Config) GetWatchEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Settings.WatchEnabled()
}

// PermissionMode returns the configured --permission-mode value,
// defaulting to "default" when unset (nil). Deliberately unlocked, like
// RemoteControlEnabled: it's read only from the main goroutine (view
// rendering, instance creation during key handling, and from inside a
// Mutate callback in the Claude Preferences cycle handler — a
// Mutate-held lock is not reentrant, so a locked accessor here would
// deadlock). If a future caller needs this from the Lua dispatch
// goroutine, add a locked variant rather than locking this one.
func (s Settings) PermissionMode() string {
	if s.ClaudePermissionMode == nil {
		return "default"
	}
	return *s.ClaudePermissionMode
}

// HeadroomProxyEnabled reports whether new Claude sessions should
// launch with ANTHROPIC_BASE_URL pointed at Headroom's proxy. Defaults
// to false when unset.
func (s Settings) HeadroomProxyEnabled() bool {
	return s.HeadroomProxy != nil && *s.HeadroomProxy
}

// Model returns the configured --model alias, defaulting to "default"
// when unset (nil). Unlocked for the same reason as PermissionMode.
func (s Settings) Model() string {
	if s.ClaudeModel == nil {
		return "default"
	}
	return *s.ClaudeModel
}

// Effort returns the configured --effort value, defaulting to
// "default" when unset. Unlocked for the same reason as
// PermissionMode/Model.
func (s Settings) Effort() string {
	if s.ClaudeEffort == nil {
		return "default"
	}
	return *s.ClaudeEffort
}

// CacheTTL1hEnabled reports whether new Claude sessions should launch
// with ENABLE_PROMPT_CACHING_1H=1. Defaults to false when unset.
func (s Settings) CacheTTL1hEnabled() bool {
	return s.CacheTTL1h != nil && *s.CacheTTL1h
}

// Context1MEnabled reports whether new Claude sessions should launch
// with the [1m] long-context suffix on their --model alias. Defaults to
// false when unset. Unlocked for the same reason as PermissionMode.
func (s Settings) Context1MEnabled() bool {
	return s.Claude1MContext != nil && *s.Claude1MContext
}

// GetProgram returns the program to run. If Profiles is non-empty and
// DefaultProgram matches a profile name, that profile's Program is returned.
// Otherwise DefaultProgram is returned as-is.
func (s Settings) GetProgram() string {
	for _, p := range s.Profiles {
		if p.Name == s.DefaultProgram {
			return p.Program
		}
	}
	return s.DefaultProgram
}

// GetProfiles returns a unified list of profiles. If Profiles is defined,
// those are returned with the default profile first. Otherwise, a single
// profile is synthesized from DefaultProgram.
func (s Settings) GetProfiles() []Profile {
	if len(s.Profiles) == 0 {
		return []Profile{{Name: s.DefaultProgram, Program: s.DefaultProgram}}
	}
	// Reorder so the default profile comes first.
	profiles := make([]Profile, 0, len(s.Profiles))
	for _, p := range s.Profiles {
		if p.Name == s.DefaultProgram {
			profiles = append(profiles, p)
			break
		}
	}
	for _, p := range s.Profiles {
		if p.Name != s.DefaultProgram {
			profiles = append(profiles, p)
		}
	}
	return profiles
}
