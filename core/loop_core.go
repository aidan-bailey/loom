package core

import (
	"github.com/aidan-bailey/loom/account"
	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/feedback"
	"github.com/aidan-bailey/loom/landq"
	"github.com/aidan-bailey/loom/remote/wire"
	"github.com/aidan-bailey/loom/sched"
	"github.com/aidan-bailey/loom/session"
	"github.com/aidan-bailey/loom/session/buildsweep"
	"github.com/aidan-bailey/loom/session/git"
	"github.com/aidan-bailey/loom/session/github"
	"github.com/aidan-bailey/loom/session/launch"
	"github.com/aidan-bailey/loom/session/transcript"
)

// The Core methods of Loop: each runs its namesake on the model, on the
// loop's goroutine, and returns its results to the caller
// (TestLoopForwardsEachMethodToItsNamesake). Sync runs syncEvents, since
// the loop starts the jobs itself.

func (l *Loop) Sync() []Event { return get(l, (*Model).syncEvents) }

func (l *Loop) Workspaces() []WorkspaceView { return get(l, (*Model).Workspaces) }
func (l *Loop) Workspace(id WorkspaceID) (WorkspaceView, bool) {
	return get2(l, func(m *Model) (WorkspaceView, bool) { return m.Workspace(id) })
}
func (l *Loop) IsLoaded(id WorkspaceID) bool {
	return get(l, func(m *Model) bool { return m.IsLoaded(id) })
}
func (l *Loop) Open(id WorkspaceID) (WorkspaceView, error) {
	return get2(l, func(m *Model) (WorkspaceView, error) { return m.Open(id) })
}
func (l *Loop) SaveForQuit() error     { return get(l, (*Model).SaveForQuit) }
func (l *Loop) Registry() RegistryView { return get(l, (*Model).Registry) }
func (l *Loop) ReloadRegistry() error  { return get(l, (*Model).ReloadRegistry) }
func (l *Loop) Register(name, dir string) (WorkspaceView, error) {
	return get2(l, func(m *Model) (WorkspaceView, error) { return m.Register(name, dir) })
}

// Unregister runs Model.Unregister on the loop.
func (l *Loop) Unregister(name string) error {
	return get(l, func(m *Model) error { return m.Unregister(name) })
}

// RenameWorkspace runs Model.RenameWorkspace on the loop.
func (l *Loop) RenameWorkspace(from, to string) error {
	return get(l, func(m *Model) error { return m.RenameWorkspace(from, to) })
}

// Reset runs Model.Reset on the loop.
func (l *Loop) Reset(id WorkspaceID, req ReqID) error {
	return get(l, func(m *Model) error { return m.Reset(id, req) })
}
func (l *Loop) PersistOpenList(names []string) { l.do(func(m *Model) { m.PersistOpenList(names) }) }
func (l *Loop) SetLastUsed(name string) error {
	return get(l, func(m *Model) error { return m.SetLastUsed(name) })
}
func (l *Loop) SaveSettings(id WorkspaceID, s config.Settings) error {
	return get(l, func(m *Model) error { return m.SaveSettings(id, s) })
}
func (l *Loop) SetUIPrefs(id WorkspaceID, p config.UIPrefs) error {
	return get(l, func(m *Model) error { return m.SetUIPrefs(id, p) })
}
func (l *Loop) SetHelpScreensSeen(id WorkspaceID, seen uint32) error {
	return get(l, func(m *Model) error { return m.SetHelpScreensSeen(id, seen) })
}

func (l *Loop) Views(id WorkspaceID) []InstanceView {
	return get(l, func(m *Model) []InstanceView { return m.Views(id) })
}
func (l *Loop) View(id InstanceID) (InstanceView, bool) {
	return get2(l, func(m *Model) (InstanceView, bool) { return m.View(id) })
}
func (l *Loop) Create(id WorkspaceID, spec NewInstance, req ReqID) {
	l.do(func(m *Model) { m.Create(id, spec, req) })
}
func (l *Loop) Kill(id InstanceID, req ReqID)   { l.do(func(m *Model) { m.Kill(id, req) }) }
func (l *Loop) Pause(id InstanceID, req ReqID)  { l.do(func(m *Model) { m.Pause(id, req) }) }
func (l *Loop) Resume(id InstanceID, req ReqID) { l.do(func(m *Model) { m.Resume(id, req) }) }
func (l *Loop) ResumeWith(id InstanceID, opts launch.Options, base string, req ReqID) {
	l.do(func(m *Model) { m.ResumeWith(id, opts, base, req) })
}
func (l *Loop) Recover(id InstanceID, req ReqID) { l.do(func(m *Model) { m.Recover(id, req) }) }
func (l *Loop) Merge(target, source InstanceID, req ReqID) {
	l.do(func(m *Model) { m.Merge(target, source, req) })
}
func (l *Loop) Push(id InstanceID, req ReqID) { l.do(func(m *Model) { m.Push(id, req) }) }
func (l *Loop) Land(id InstanceID, head string, req ReqID) {
	l.do(func(m *Model) { m.Land(id, head, req) })
}
func (l *Loop) SendPrompt(id InstanceID, text string, req ReqID) {
	l.do(func(m *Model) { m.SendPrompt(id, text, req) })
}

// Send runs Model.Send on the loop.
func (l *Loop) Send(id InstanceID, msg Message, req ReqID) {
	l.do(func(m *Model) { m.Send(id, msg, req) })
}

// Interrupt runs Model.Interrupt on the loop.
func (l *Loop) Interrupt(id InstanceID, req ReqID) {
	l.do(func(m *Model) { m.Interrupt(id, req) })
}

// Answer runs Model.Answer on the loop.
func (l *Loop) Answer(id InstanceID, ask string, answer AskAnswer, req ReqID) {
	l.do(func(m *Model) { m.Answer(id, ask, answer, req) })
}

// CancelMessage runs Model.CancelMessage on the loop.
func (l *Loop) CancelMessage(id InstanceID, msg string, req ReqID) {
	l.do(func(m *Model) { m.CancelMessage(id, msg, req) })
}
func (l *Loop) FetchIssue(repo string, n int, req ReqID) {
	l.do(func(m *Model) { m.FetchIssue(repo, n, req) })
}
func (l *Loop) ReadTurns(id InstanceID, query transcript.Query, req ReqID) {
	l.do(func(m *Model) { m.ReadTurns(id, query, req) })
}
func (l *Loop) ReadChats(id InstanceID, req ReqID) { l.do(func(m *Model) { m.ReadChats(id, req) }) }
func (l *Loop) ExportChats(id InstanceID, req ReqID) {
	l.do(func(m *Model) { m.ExportChats(id, req) })
}
func (l *Loop) ReadDiff(id InstanceID, against git.DiffAgainst, req ReqID) {
	l.do(func(m *Model) { m.ReadDiff(id, against, req) })
}
func (l *Loop) ReadCommands(id InstanceID, req ReqID) {
	l.do(func(m *Model) { m.ReadCommands(id, req) })
}
func (l *Loop) ReadMockup(id InstanceID, req ReqID) {
	l.do(func(m *Model) { m.ReadMockup(id, req) })
}
func (l *Loop) ReadJobLog(id InstanceID, job sched.JobID, after int64, req ReqID) {
	l.do(func(m *Model) { m.ReadJobLog(id, job, after, req) })
}

func (l *Loop) EnsureTerminal(id InstanceID, req ReqID) {
	l.do(func(m *Model) { m.EnsureTerminal(id, req) })
}
func (l *Loop) ReadFlow(id InstanceID, plan string, req ReqID) {
	l.do(func(m *Model) { m.ReadFlow(id, plan, req) })
}
func (l *Loop) ReadFlows(req ReqID) {
	l.do(func(m *Model) { m.ReadFlows(req) })
}
func (l *Loop) ReadFlowDoc(id InstanceID, plan string, doc string, req ReqID) {
	l.do(func(m *Model) { m.ReadFlowDoc(id, plan, doc, req) })
}
func (l *Loop) AnswerFlow(id InstanceID, run string, key string, answer string, req ReqID) {
	l.do(func(m *Model) { m.AnswerFlow(id, run, key, answer, req) })
}
func (l *Loop) ResumeFlow(id InstanceID, run string, req ReqID) {
	l.do(func(m *Model) { m.ResumeFlow(id, run, req) })
}
func (l *Loop) SubmitFlow(submit FlowSubmit, req ReqID) {
	l.do(func(m *Model) { m.SubmitFlow(submit, req) })
}
func (l *Loop) DiscussFlow(id InstanceID, run string, key string, text string, req ReqID) {
	l.do(func(m *Model) { m.DiscussFlow(id, run, key, text, req) })
}
func (l *Loop) SweepBuilds(opts buildsweep.Options, req ReqID) {
	l.do(func(m *Model) { m.SweepBuilds(opts, req) })
}

func (l *Loop) SetSelected(id InstanceID)     { l.do(func(m *Model) { m.SetSelected(id) }) }
func (l *Loop) MarkOutput(sessionName string) { l.do(func(m *Model) { m.MarkOutput(sessionName) }) }
func (l *Loop) PaneOutput(id InstanceID)      { l.do(func(m *Model) { m.PaneOutput(id) }) }
func (l *Loop) PaneQuiet(id InstanceID)       { l.do(func(m *Model) { m.PaneQuiet(id) }) }
func (l *Loop) VerifyDead(id InstanceID)      { l.do(func(m *Model) { m.VerifyDead(id) }) }

func (l *Loop) RCAuth() session.RemoteControlAuth { return get(l, (*Model).RCAuth) }

func (l *Loop) GitHubSnapshot(repo string) (github.Snapshot, bool) {
	return get2(l, func(m *Model) (github.Snapshot, bool) { return m.GitHubSnapshot(repo) })
}
func (l *Loop) GitHubErr(repo string) error {
	return get(l, func(m *Model) error { return m.GitHubErr(repo) })
}
func (l *Loop) GitHubUnavailable() bool         { return get(l, (*Model).GitHubUnavailable) }
func (l *Loop) GitHubUnavailableReason() string { return get(l, (*Model).GitHubUnavailableReason) }
func (l *Loop) ExpediteGitHub()                 { l.do((*Model).ExpediteGitHub) }

// WatchGitHub runs Model.WatchGitHub on the loop.
func (l *Loop) WatchGitHub(repo string) { l.do(func(m *Model) { m.WatchGitHub(repo) }) }

func (l *Loop) AccountNames() AccountNames { return get(l, (*Model).AccountNames) }
func (l *Loop) AccountsLoaded() bool       { return get(l, (*Model).AccountsLoaded) }
func (l *Loop) HasExtraAccounts() bool     { return get(l, (*Model).HasExtraAccounts) }
func (l *Loop) Account(name string) (account.Account, bool) {
	return get2(l, func(m *Model) (account.Account, bool) { return m.Account(name) })
}
func (l *Loop) RCAuthFor(acct string) session.RemoteControlAuth {
	return get(l, func(m *Model) session.RemoteControlAuth { return m.RCAuthFor(acct) })
}
func (l *Loop) AccountLoggedOut(acct string) bool {
	return get(l, func(m *Model) bool { return m.AccountLoggedOut(acct) })
}
func (l *Loop) AccountSync(name string) (account.SyncReport, bool) {
	return get2(l, func(m *Model) (account.SyncReport, bool) { return m.AccountSync(name) })
}
func (l *Loop) AccountUsage(name string) (account.Usage, error) {
	return get2(l, func(m *Model) (account.Usage, error) { return m.AccountUsage(name) })
}
func (l *Loop) AccountEnv(name string) ([]string, error) {
	return get2(l, func(m *Model) ([]string, error) { return m.AccountEnv(name) })
}

// ClaudeProgram runs Model.ClaudeProgram on the loop.
func (l *Loop) ClaudeProgram() string { return get(l, (*Model).ClaudeProgram) }

// CredentialOverride runs Model.CredentialOverride on the loop.
func (l *Loop) CredentialOverride() string { return get(l, (*Model).CredentialOverride) }

// RunningAsAccount runs Model.RunningAsAccount on the loop.
func (l *Loop) RunningAsAccount() string { return get(l, (*Model).RunningAsAccount) }

// ReloadAccounts runs Model.ReloadAccounts on the loop.
func (l *Loop) ReloadAccounts() { l.do((*Model).ReloadAccounts) }

func (l *Loop) RequestAccountsRefresh(withDefault bool) {
	l.do(func(m *Model) { m.RequestAccountsRefresh(withDefault) })
}
func (l *Loop) RequestUsageProbe() { l.do((*Model).RequestUsageProbe) }
func (l *Loop) AddAccount(name string) (string, error) {
	return get2(l, func(m *Model) (string, error) { return m.AddAccount(name) })
}

// RemoveAccount runs Model.RemoveAccount on the loop.
func (l *Loop) RemoveAccount(name string, force bool) error {
	return get(l, func(m *Model) error { return m.RemoveAccount(name, force) })
}
func (l *Loop) SetDefaultAccount(name string) error {
	return get(l, func(m *Model) error { return m.SetDefaultAccount(name) })
}

// Web runs Model.Web on the loop.
func (l *Loop) Web() WebView { return get(l, (*Model).Web) }

// BuildSweep runs Model.BuildSweep on the loop.
func (l *Loop) BuildSweep() BuildSweepView { return get(l, (*Model).BuildSweep) }

// ArchiveHealth runs Model.ArchiveHealth on the loop.
func (l *Loop) ArchiveHealth() ArchiveView { return get(l, (*Model).ArchiveHealth) }

// ConfigureBuildSweep runs Model.ConfigureBuildSweep on the loop.
func (l *Loop) ConfigureBuildSweep(afterHours int) error {
	return get(l, func(m *Model) error { return m.ConfigureBuildSweep(afterHours) })
}

// ConfigureBorrow runs Model.ConfigureBorrow on the loop.
func (l *Loop) ConfigureBorrow(on bool) error {
	return get(l, func(m *Model) error { return m.ConfigureBorrow(on) })
}

// ConfigureWeb runs Model.ConfigureWeb on the loop.
func (l *Loop) ConfigureWeb(listen, origin string) error {
	return get(l, func(m *Model) error { return m.ConfigureWeb(listen, origin) })
}

// PairDevice runs Model.PairDevice on the loop.
func (l *Loop) PairDevice(name string) (Pairing, error) {
	return get2(l, func(m *Model) (Pairing, error) { return m.PairDevice(name) })
}

// RevokeDevice runs Model.RevokeDevice on the loop.
func (l *Loop) RevokeDevice(name string) error {
	return get(l, func(m *Model) error { return m.RevokeDevice(name) })
}

// ConfigureIntegration runs Model.ConfigureIntegration on the loop.
func (l *Loop) ConfigureIntegration(listen string) error {
	return get(l, func(m *Model) error { return m.ConfigureIntegration(listen) })
}

// AddIntegrationToken runs Model.AddIntegrationToken on the loop.
func (l *Loop) AddIntegrationToken(name string) (string, error) {
	return get2(l, func(m *Model) (string, error) { return m.AddIntegrationToken(name) })
}

// ConnectWeaver runs Model.ConnectWeaver on the loop.
func (l *Loop) ConnectWeaver(url string, apiKey string) error {
	return get(l, func(m *Model) error { return m.ConnectWeaver(url, apiKey) })
}

// DisconnectWeaver runs Model.DisconnectWeaver on the loop.
func (l *Loop) DisconnectWeaver() error {
	return get(l, func(m *Model) error { return m.DisconnectWeaver() })
}

// ReportMemoryWrite runs Model.ReportMemoryWrite on the loop.
func (l *Loop) ReportMemoryWrite(launch string, dir string, path string, agent string) {
	l.do(func(m *Model) { m.ReportMemoryWrite(launch, dir, path, agent) })
}

// RevokeIntegrationToken runs Model.RevokeIntegrationToken on the loop.
func (l *Loop) RevokeIntegrationToken(name string) error {
	return get(l, func(m *Model) error { return m.RevokeIntegrationToken(name) })
}

// SetWebTerminal runs Model.SetWebTerminal on the loop.
func (l *Loop) SetWebTerminal(on bool) error {
	return get(l, func(m *Model) error { return m.SetWebTerminal(on) })
}

// EnrollWorker runs Model.EnrollWorker on the loop.
func (l *Loop) EnrollWorker(req ReqID) {
	l.do(func(m *Model) { m.EnrollWorker(req) })
}

// SetWorkspaceRemote runs Model.SetWorkspaceRemote on the loop.
func (l *Loop) SetWorkspaceRemote(name string, set WorkspaceRemote, req ReqID) {
	l.do(func(m *Model) { m.SetWorkspaceRemote(name, set, req) })
}

// GetWorkspaceRemote runs Model.GetWorkspaceRemote on the loop.
func (l *Loop) GetWorkspaceRemote(name string, req ReqID) {
	l.do(func(m *Model) { m.GetWorkspaceRemote(name, req) })
}

// WorkerConnected runs Model.WorkerConnected on the loop.
func (l *Loop) WorkerConnected(worker string, conn uint64, hello wire.Hello, req ReqID) {
	l.do(func(m *Model) { m.WorkerConnected(worker, conn, hello, req) })
}

// WorkerReport runs Model.WorkerReport on the loop.
func (l *Loop) WorkerReport(worker string, conn uint64, frame wire.Frame, req ReqID) {
	l.do(func(m *Model) { m.WorkerReport(worker, conn, frame, req) })
}

// WorkerDisconnected runs Model.WorkerDisconnected on the loop.
func (l *Loop) WorkerDisconnected(worker string, conn uint64) {
	l.do(func(m *Model) { m.WorkerDisconnected(worker, conn) })
}

// Queue runs Model.Queue on the loop.
func (l *Loop) Queue() QueueView { return get(l, (*Model).Queue) }

// SubmitJob runs Model.SubmitJob on the loop.
func (l *Loop) SubmitJob(spec sched.Submit, req ReqID) {
	l.do(func(m *Model) { m.SubmitJob(spec, req) })
}

// CancelJob runs Model.CancelJob on the loop.
func (l *Loop) CancelJob(id sched.JobID, from CancelFrom, req ReqID) {
	l.do(func(m *Model) { m.CancelJob(id, from, req) })
}

// MoveJobToFront runs Model.MoveJobToFront on the loop.
func (l *Loop) MoveJobToFront(id sched.JobID, req ReqID) {
	l.do(func(m *Model) { m.MoveJobToFront(id, req) })
}

// ControlJob runs Model.ControlJob on the loop.
func (l *Loop) ControlJob(control JobControl, req ReqID) {
	l.do(func(m *Model) { m.ControlJob(control, req) })
}

// NotifyJob runs Model.NotifyJob on the loop.
func (l *Loop) NotifyJob(id sched.JobID, req ReqID) {
	l.do(func(m *Model) { m.NotifyJob(id, req) })
}

// SetSchedulerCaps runs Model.SetSchedulerCaps on the loop.
func (l *Loop) SetSchedulerCaps(s config.SchedulerSettings, req ReqID) {
	l.do(func(m *Model) { m.SetSchedulerCaps(s, req) })
}

// ReadBeliefs runs Model.ReadBeliefs on the loop.
func (l *Loop) ReadBeliefs(q sched.BeliefQuery, req ReqID) {
	l.do(func(m *Model) { m.ReadBeliefs(q, req) })
}

// ReadAgent runs Model.ReadAgent on the loop.
func (l *Loop) ReadAgent(limit int, req ReqID) {
	l.do(func(m *Model) { m.ReadAgent(limit, req) })
}

// Feedback runs Model.Feedback on the loop.
func (l *Loop) Feedback() FeedbackView { return get(l, (*Model).Feedback) }

// FileFeedback runs Model.FileFeedback on the loop.
func (l *Loop) FileFeedback(note FeedbackNote, req ReqID) {
	l.do(func(m *Model) { m.FileFeedback(note, req) })
}

// PublishThread runs Model.PublishThread on the loop.
func (l *Loop) PublishThread(thread feedback.ThreadID, issue string, through feedback.NoteID, req ReqID) {
	l.do(func(m *Model) { m.PublishThread(thread, issue, through, req) })
}

// CloseThread runs Model.CloseThread on the loop.
func (l *Loop) CloseThread(thread feedback.ThreadID, reason string, req ReqID) {
	l.do(func(m *Model) { m.CloseThread(thread, reason, req) })
}

// FixThread runs Model.FixThread on the loop.
func (l *Loop) FixThread(thread feedback.ThreadID, workspace, model, effort string, req ReqID) {
	l.do(func(m *Model) { m.FixThread(thread, workspace, model, effort, req) })
}

// ForgetBelief runs Model.ForgetBelief on the loop.
func (l *Loop) ForgetBelief(id sched.SignatureID, req ReqID) {
	l.do(func(m *Model) { m.ForgetBelief(id, req) })
}

// SetWatch runs Model.SetWatch on the loop.
func (l *Loop) SetWatch(id WorkspaceID, on bool, req ReqID) {
	l.do(func(m *Model) { m.SetWatch(id, on, req) })
}

// ReadWatch runs Model.ReadWatch on the loop.
func (l *Loop) ReadWatch(id WorkspaceID, dryRun bool, req ReqID) {
	l.do(func(m *Model) { m.ReadWatch(id, dryRun, req) })
}

// SetLandQueue runs Model.SetLandQueue on the loop.
func (l *Loop) SetLandQueue(id WorkspaceID, on bool, req ReqID) {
	l.do(func(m *Model) { m.SetLandQueue(id, on, req) })
}

// ReadLandQueue runs Model.ReadLandQueue on the loop.
func (l *Loop) ReadLandQueue(id WorkspaceID, req ReqID) {
	l.do(func(m *Model) { m.ReadLandQueue(id, req) })
}

// AddLandQueue runs Model.AddLandQueue on the loop.
func (l *Loop) AddLandQueue(id WorkspaceID, add landq.Add, req ReqID) {
	l.do(func(m *Model) { m.AddLandQueue(id, add, req) })
}

// RetryLandQueue runs Model.RetryLandQueue on the loop.
func (l *Loop) RetryLandQueue(id WorkspaceID, entry int64, req ReqID) {
	l.do(func(m *Model) { m.RetryLandQueue(id, entry, req) })
}

// CancelLandQueue runs Model.CancelLandQueue on the loop.
func (l *Loop) CancelLandQueue(id WorkspaceID, entry int64, req ReqID) {
	l.do(func(m *Model) { m.CancelLandQueue(id, entry, req) })
}
