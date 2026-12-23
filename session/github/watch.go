package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	internalexec "github.com/aidan-bailey/loom/internal/exec"
)

// The watcher's own gh calls (docs/superpowers/specs/2026-11-13-issue-watcher-design.md
// §1, §7.1). They leave the existing poll's query, types and folds
// alone: the poll's PR carries only what the UI folds, the watcher's
// carries what ownership and nudges decide on.

// validRepo reports whether repo has gh's own form for a repository,
// HOST/OWNER/NAME. It refuses an "@" (a login or a token beside a host) and a
// leading "-", which gh would read as a flag.
func validRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	return len(parts) == 3 && !slices.Contains(parts, "") &&
		!strings.HasPrefix(repo, "-") && !strings.ContainsAny(repo, "@ \t\r\n")
}

// ghOn is gh for a command about repo (HOST/OWNER/NAME), which it names with
// a trailing -R: without it gh acts on its own default for dir, in a fork the
// upstream project. A repo that isn't in that form is an error and reaches no
// gh.
func ghOn(ctx context.Context, r internalexec.Executor, dir, repo string, timeout time.Duration, args ...string) ([]byte, error) {
	if !validRepo(repo) {
		return nil, fmt.Errorf("gh %s: %q does not name a repository (HOST/OWNER/NAME)", label(args), repo)
	}
	return ghWithTimeout(ctx, r, dir, timeout, append(args, "-R", repo)...)
}

// DefaultRepo asks gh which repository it works on in repoDir when no command
// names one (name ""), or what it calls the repository name (HOST/OWNER/NAME)
// today, since a renamed one answers with its new name. The answer is
// HOST/OWNER/NAME, the only form the watcher's other calls take; anything else
// gh prints is an error. A failure carries gh's own words.
func DefaultRepo(ctx context.Context, repoDir, name string, r internalexec.Executor) (string, error) {
	args := []string{"repo", "view"}
	if name != "" {
		if !validRepo(name) {
			return "", fmt.Errorf("gh repo view: %q does not name a repository (HOST/OWNER/NAME)", name)
		}
		args = append(args, name)
	}
	out, err := gh(ctx, r, repoDir, append(args, "--json", "url", "--jq", ".url")...)
	if err != nil {
		return "", internalexec.WithStderr(err)
	}
	_, repo, ok := strings.Cut(strings.TrimSpace(string(out)), "://")
	if !ok || !validRepo(repo) {
		return "", errors.New("gh repo view: the answer is not a repository's URL")
	}
	return repo, nil
}

// watchPRFields are the --json fields WatchPRs asks gh for.
const watchPRFields = "number,state,headRefName,baseRefName,headRefOid,baseRefOid,mergeable,author," +
	"isCrossRepository,closingIssuesReferences,statusCheckRollup,body,url"

// watchPRLimit is the --limit of WatchPRs' one call.
const watchPRLimit = "100"

// WatchPR is one pull request as the watcher reads it. State is OPEN,
// CLOSED or MERGED, and Mergeable is MERGEABLE, CONFLICTING or UNKNOWN,
// both as gh reports them. Closes holds the numbers of the issues the
// PR closes in this repository only (references to other repositories'
// issues are dropped), Author the author's login.
type WatchPR struct {
	Number      int
	State       string
	HeadRefName string
	BaseRefName string
	HeadSHA     string
	BaseSHA     string
	Mergeable   string
	Author      string
	CrossRepo   bool
	Closes      []int
	Failing     []FailedCheck
	Body        string
	URL         string
}

// FailedCheck is one check of a PR's head commit that concluded
// FAILURE, TIMED_OUT or ERROR. JobID is the Actions job in URL, 0 when
// URL names none (a legacy check run, an external status).
type FailedCheck struct {
	Name  string
	URL   string
	JobID int64
}

type rawLogin struct {
	Login string `json:"login"`
}

// rawIssueRef is one of gh's closingIssuesReferences: the issue's number
// and the repository it lives in, which may not be the PR's.
type rawIssueRef struct {
	Number     int `json:"number"`
	Repository struct {
		Name  string   `json:"name"`
		Owner rawLogin `json:"owner"`
	} `json:"repository"`
}

// rawWatchCheck is one element of gh's statusCheckRollup, in both of
// its shapes: a CheckRun (name, conclusion, detailsUrl) and a
// StatusContext (context, state, targetUrl). Decoded loosely, so a field
// gh adds never breaks it.
type rawWatchCheck struct {
	Name       string `json:"name"`
	Context    string `json:"context"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
	DetailsURL string `json:"detailsUrl"`
	TargetURL  string `json:"targetUrl"`
}

type rawWatchPR struct {
	Number                  int             `json:"number"`
	State                   string          `json:"state"`
	HeadRefName             string          `json:"headRefName"`
	BaseRefName             string          `json:"baseRefName"`
	HeadRefOid              string          `json:"headRefOid"`
	BaseRefOid              string          `json:"baseRefOid"`
	Mergeable               string          `json:"mergeable"`
	Author                  rawLogin        `json:"author"`
	IsCrossRepository       bool            `json:"isCrossRepository"`
	ClosingIssuesReferences []rawIssueRef   `json:"closingIssuesReferences"`
	StatusCheckRollup       []rawWatchCheck `json:"statusCheckRollup"`
	Body                    string          `json:"body"`
	URL                     string          `json:"url"`
}

// actionsJobRE finds the job in an Actions check's URL
// (.../actions/runs/<run>/job/<job>, possibly with a query).
var actionsJobRE = regexp.MustCompile(`/actions/runs/\d+/job/(\d+)`)

// jobIDFromURL returns the Actions job ID in u, or 0 when u names none.
func jobIDFromURL(u string) int64 {
	m := actionsJobRE.FindStringSubmatch(u)
	if m == nil {
		return 0
	}
	id, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// failed reports whether the check concluded FAILURE, TIMED_OUT or
// ERROR. A CheckRun's verdict is its conclusion, a StatusContext's its
// state; CANCELLED and an unfinished check (no verdict yet) do not
// count, since only a red check is a reason to nudge.
func (c rawWatchCheck) failed() (FailedCheck, bool) {
	verdict := c.Conclusion
	if verdict == "" {
		verdict = c.State
	}
	switch strings.ToUpper(verdict) {
	case "FAILURE", "TIMED_OUT", "ERROR":
		name, url := c.Name, c.DetailsURL
		if name == "" {
			name = c.Context
		}
		if url == "" {
			url = c.TargetURL
		}
		return FailedCheck{Name: name, URL: url, JobID: jobIDFromURL(url)}, true
	}
	return FailedCheck{}, false
}

// prRepo returns "owner/repo" from a PR's URL
// (https://host/owner/repo/pull/N), or "" when it has no such shape.
func prRepo(url string) string {
	_, rest, ok := strings.Cut(url, "://")
	if !ok {
		return ""
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 5 || parts[1] == "" || parts[2] == "" || parts[3] != "pull" {
		return ""
	}
	return parts[1] + "/" + parts[2]
}

func (rp rawWatchPR) pr() WatchPR {
	pr := WatchPR{
		Number:      rp.Number,
		State:       rp.State,
		HeadRefName: rp.HeadRefName,
		BaseRefName: rp.BaseRefName,
		HeadSHA:     rp.HeadRefOid,
		BaseSHA:     rp.BaseRefOid,
		Mergeable:   rp.Mergeable,
		Author:      rp.Author.Login,
		CrossRepo:   rp.IsCrossRepository,
		Body:        rp.Body,
		URL:         rp.URL,
	}
	owner, repo, _ := strings.Cut(prRepo(rp.URL), "/")
	for _, c := range rp.ClosingIssuesReferences {
		// Only this repo's issues: "Closes other/repo#7" names an issue
		// that is no watcher's N. A reference whose repository, or a PR
		// whose URL, can't be read is dropped rather than trusted.
		rr := c.Repository
		if repo == "" || rr.Name == "" || !strings.EqualFold(rr.Name, repo) || !strings.EqualFold(rr.Owner.Login, owner) {
			continue
		}
		pr.Closes = append(pr.Closes, c.Number)
	}
	for _, c := range rp.StatusCheckRollup {
		if fc, ok := c.failed(); ok {
			pr.Failing = append(pr.Failing, fc)
		}
	}
	return pr
}

// WatchPRs lists repo's PRs the viewer authored, in every state (the
// newest 100). A gh or parse failure is an error, never an empty list:
// the caller makes no decisions from a failed read.
func WatchPRs(ctx context.Context, repoDir, repo string, r internalexec.Executor) ([]WatchPR, error) {
	out, err := ghOn(ctx, r, repoDir, repo, ghTimeout, "pr", "list", "--author", "@me", "--state", "all",
		"--limit", watchPRLimit, "--json", watchPRFields)
	if err != nil {
		return nil, err
	}
	var raw []rawWatchPR
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parsing gh pr list: %w", err)
	}
	prs := make([]WatchPR, 0, len(raw))
	for _, rp := range raw {
		prs = append(prs, rp.pr())
	}
	return prs, nil
}

// WatchIssueLimit is how many labelled issues one tick considers (spec
// §7.1). WatchIssues returns one more than this at most, so that a 51st
// tells the caller more issues exist than it will consider.
const WatchIssueLimit = 50

// watchIssueListFields and watchIssueViewFields are the --json fields of
// WatchIssues and ViewWatchIssue. The list leaves out state: it lists
// open issues only.
const (
	watchIssueListFields = "number,title,body,url,labels,comments"
	watchIssueViewFields = "number,title,body,state,url,labels,comments"
)

// IssueComment is one comment on a watched issue. Association is gh's
// authorAssociation (OWNER, MEMBER, COLLABORATOR, NONE, ...), and ID its
// node ID, which is stable and so serves as a fingerprint.
type IssueComment struct {
	ID          string
	Author      string
	Association string
	Body        string
	CreatedAt   time.Time
}

// WatchIssue is an issue with the body and comments the watcher's
// prompts and its issue-changed nudge read.
type WatchIssue struct {
	Number   int
	Title    string
	Body     string
	URL      string
	Labels   []string
	Closed   bool
	Comments []IssueComment
}

type rawName struct {
	Name string `json:"name"`
}

type rawComment struct {
	ID                string    `json:"id"`
	Author            rawLogin  `json:"author"`
	AuthorAssociation string    `json:"authorAssociation"`
	Body              string    `json:"body"`
	CreatedAt         time.Time `json:"createdAt"`
}

type rawWatchIssue struct {
	Number   int          `json:"number"`
	Title    string       `json:"title"`
	Body     string       `json:"body"`
	State    string       `json:"state"`
	URL      string       `json:"url"`
	Labels   []rawName    `json:"labels"`
	Comments []rawComment `json:"comments"`
}

func (ri rawWatchIssue) issue() WatchIssue {
	is := WatchIssue{
		Number: ri.Number,
		Title:  ri.Title,
		Body:   ri.Body,
		URL:    ri.URL,
		Closed: ri.State == "CLOSED",
	}
	for _, l := range ri.Labels {
		is.Labels = append(is.Labels, l.Name)
	}
	for _, c := range ri.Comments {
		is.Comments = append(is.Comments, IssueComment{
			ID:          c.ID,
			Author:      c.Author.Login,
			Association: c.AuthorAssociation,
			Body:        c.Body,
			CreatedAt:   c.CreatedAt,
		})
	}
	return is
}

// WatchIssues lists repo's open issues carrying label, oldest first, with
// bodies and comments: gh answers newest first by default, so the search
// sort is what makes the limit keep the lowest-numbered issues. It
// returns at most WatchIssueLimit+1 issues sorted by number; the caller
// considers the first WatchIssueLimit. An empty label is an error (it
// would list every open issue), as is any gh or parse failure.
func WatchIssues(ctx context.Context, repoDir, repo, label string, r internalexec.Executor) ([]WatchIssue, error) {
	if label == "" {
		return nil, fmt.Errorf("listing watched issues: the label is empty")
	}
	out, err := ghOn(ctx, r, repoDir, repo, ghTimeout, "issue", "list", "--label", label, "--state", "open",
		"--search", "sort:created-asc", "--limit", strconv.Itoa(WatchIssueLimit+1),
		"--json", watchIssueListFields)
	if err != nil {
		return nil, err
	}
	var raw []rawWatchIssue
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("parsing gh issue list: %w", err)
	}
	issues := make([]WatchIssue, 0, len(raw))
	for _, ri := range raw {
		issues = append(issues, ri.issue())
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Number < issues[j].Number })
	if len(issues) > WatchIssueLimit+1 {
		issues = issues[:WatchIssueLimit+1]
	}
	return issues, nil
}

// ViewWatchIssue fetches one of repo's issues in any state with its comments, for
// the closed issues a watcher session or PR names.
func ViewWatchIssue(ctx context.Context, repoDir, repo string, number int, r internalexec.Executor) (WatchIssue, error) {
	out, err := ghOn(ctx, r, repoDir, repo, ghTimeout, "issue", "view", strconv.Itoa(number), "--json", watchIssueViewFields)
	if err != nil {
		return WatchIssue{}, err
	}
	var ri rawWatchIssue
	if err := json.Unmarshal(out, &ri); err != nil {
		return WatchIssue{}, fmt.Errorf("parsing gh issue view: %w", err)
	}
	return ri.issue(), nil
}

// Viewer returns the login gh is authenticated as on host ("" for gh's
// default host): the identity whose PRs the watcher treats as its own
// (spec §2). gh api takes no -R, and with two hosts logged in it asks
// github.com unless one is named. An empty answer is an error, never a login.
func Viewer(ctx context.Context, repoDir, host string, r internalexec.Executor) (string, error) {
	args := []string{"api", "user", "--jq", ".login"}
	if host != "" {
		args = append(args, "--hostname", host)
	}
	out, err := gh(ctx, r, repoDir, args...)
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(string(out))
	if login == "" {
		return "", fmt.Errorf("gh api user: the reply names no login")
	}
	return login, nil
}

// failedLogsTimeout bounds FailedJobLogs (spec §7.1): a failed job's
// log can be large, so it gets longer than ghTimeout.
// A var so a test can shorten it.
var failedLogsTimeout = 30 * time.Second

// ghWithTimeout is gh with its own timeout in place of ghTimeout. gh
// itself cannot take a longer one: a parent context's deadline only
// ever shortens a child's.
func ghWithTimeout(ctx context.Context, r internalexec.Executor, dir string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := internalexec.GhCommand(ctx, args...)
	c.Dir = dir
	out, err := runner(r).Output(c)
	if err != nil {
		return nil, fmt.Errorf("gh %s: %w", label(args), err)
	}
	return out, nil
}

// FailedJobLogs returns the last lines lines of the failed steps' log of an
// Actions job of repo. It is called only when a ci nudge is sent. A job ID of 0
// (a check with no Actions job) or a non-positive lines is an error and
// reaches no gh call.
func FailedJobLogs(ctx context.Context, repoDir, repo string, jobID int64, lines int, r internalexec.Executor) (string, error) {
	if jobID <= 0 {
		return "", fmt.Errorf("fetching a failed job's log: job %d is not an Actions job", jobID)
	}
	if lines <= 0 {
		return "", fmt.Errorf("fetching a failed job's log: %d lines asked for", lines)
	}
	out, err := ghOn(ctx, r, repoDir, repo, failedLogsTimeout,
		"run", "view", "--job", strconv.FormatInt(jobID, 10), "--log-failed")
	if err != nil {
		return "", err
	}
	return tailLines(string(out), lines), nil
}

// tailLines returns the last n lines of s, without the newline that
// ends it.
func tailLines(s string, n int) string {
	s = strings.TrimRight(s, "\r\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ClosePR closes a PR of repo, leaving comment on it first when comment is not
// empty.
func ClosePR(ctx context.Context, repoDir, repo string, number int, comment string, r internalexec.Executor) error {
	args := []string{"pr", "close", strconv.Itoa(number)}
	if comment != "" {
		args = append(args, "--comment", comment)
	}
	_, err := ghOn(ctx, r, repoDir, repo, ghTimeout, args...)
	return err
}

// CommentIssue adds a comment to an issue of repo.
func CommentIssue(ctx context.Context, repoDir, repo string, number int, body string, r internalexec.Executor) error {
	_, err := ghOn(ctx, r, repoDir, repo, ghTimeout, "issue", "comment", strconv.Itoa(number), "--body", body)
	return err
}

// AddLabel adds the label name to an issue of repo, creating the label first
// when repo has none of that name. It lists the labels (all of them,
// up to 1000: gh's --search is not a substring match) and compares the
// names exactly here; no --force on the create, so a label made in the
// meantime keeps its colour. A failed or unparsable list, a failed
// create and a failed add are all errors, and nothing is retried. It
// never reads gh's error text.
func AddLabel(ctx context.Context, repoDir, repo string, number int, name string, r internalexec.Executor) error {
	out, err := ghOn(ctx, r, repoDir, repo, ghTimeout, "label", "list", "--json", "name", "--limit", "1000")
	if err != nil {
		return err
	}
	var labels []rawName
	if err := json.Unmarshal(out, &labels); err != nil {
		return fmt.Errorf("parsing gh label list: %w", err)
	}
	exists := false
	for _, l := range labels {
		if l.Name == name {
			exists = true
			break
		}
	}
	if !exists {
		if _, err := ghOn(ctx, r, repoDir, repo, ghTimeout, "label", "create", name); err != nil {
			return fmt.Errorf("creating label %q: %w", name, err)
		}
	}
	_, err = ghOn(ctx, r, repoDir, repo, ghTimeout, "issue", "edit", strconv.Itoa(number), "--add-label", name)
	return err
}
