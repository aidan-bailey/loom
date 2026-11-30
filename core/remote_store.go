package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/aidan-bailey/loom/config"
	"github.com/aidan-bailey/loom/log"
	"github.com/aidan-bailey/loom/remote"
	"github.com/aidan-bailey/loom/sched"
)

// RemoteFile is remote.json's name in the global dir.
const RemoteFile = "remote.json"

// remoteFileVersion is the remote.json version this build reads and writes. A
// file naming a newer one is left alone, as is one that holds a value this
// build would never have written: remote placement refuses, every job runs
// locally, a notice tells the next TUI, and nothing writes over the file. A
// file that is not JSON of the shape this build writes is moved aside
// (config.QuarantineCorruptFile) and the state starts empty.
const remoteFileVersion = 1

// How long an enrollment token lives, how many wait at once, the most workers
// enrolled at once, and how long a worker's credential lives.
const (
	EnrollmentTTL         = 10 * time.Minute
	MaxPendingEnrollments = 4
	MaxWorkers            = 8
	WorkerMaxAge          = 4 * time.Hour
)

// errRemoteNoDir is why a change can't be kept when the model has no
// remote.json path and the global config dir can't be found either.
var errRemoteNoDir = errors.New("remote: the global config dir can't be found, so remote.json has no place")

// errRemoteNewer is why remote.json is left alone when it names a newer
// version.
var errRemoteNewer = errors.New("remote.json is from a newer loom")

// remoteParseError is a remote.json that is not JSON of the shape this build
// writes: the one failure initRemote quarantines the file for.
type remoteParseError struct{ err error }

func (e *remoteParseError) Error() string { return e.err.Error() }
func (e *remoteParseError) Unwrap() error { return e.err }

// WorkspaceRemote is a workspace's remote-job setting, kept in remote.json by
// the workspace's canonical path: whether its build jobs go to a worker, the
// environment names its offers pass on, and the secret-file patterns it adds.
// SecretPatterns holds only the workspace's own patterns: the defaults always
// apply beside them.
type WorkspaceRemote struct {
	On             bool
	Env            []string
	SecretPatterns []string
}

// enrollment is a token nobody has redeemed. The model keeps its hash, never
// the token.
type enrollment struct {
	id        string
	tokenHash [32]byte
	created   time.Time
	expires   time.Time
}

// enrolledWorker is a worker that joined: its credential's hash, never the
// credential, and when that credential stops working.
type enrolledWorker struct {
	id                string
	credHash          [32]byte
	enrolled, expires time.Time
	build, arch       string
}

// remoteState is the model's remote job workers' state: remote.json as loaded
// and changed, and what the model keeps in memory only (the clock tests
// set). The zero value holds nothing.
// Loop-goroutine only, like the rest of the model.
type remoteState struct {
	// path is <global dir>/remote.json; "" on a model that never ran
	// initRemote or when the global dir can't be found, and saveRemote then
	// looks the dir up itself.
	path string
	// loadErr is why remote.json was left alone (a newer version, or a value
	// this build would never have written); it keeps saveRemote refusing.
	loadErr string
	// newer is set when the file named a newer version: remote placement
	// then says so (Story 5's warning) and every job runs locally.
	newer bool
	// workspaces is each opted-in or configured workspace's setting, by
	// canonical path.
	workspaces map[string]WorkspaceRemote
	// enrollments are the tokens waiting to be redeemed, oldest first, at
	// most MaxPendingEnrollments.
	enrollments []*enrollment
	// workers are the enrolled workers, at most MaxWorkers.
	workers []*enrolledWorker
	// now is the clock; nil means time.Now, and tests set it.
	now func() time.Time
}

// newRemoteState is an empty state for the file at path.
func newRemoteState(path string, now func() time.Time) remoteState {
	return remoteState{path: path, workspaces: map[string]WorkspaceRemote{}, now: now}
}

// clock is the state's time: r.now, or time.Now when nil.
func (r *remoteState) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// ErrRemoteLeftAlone is the refusal while remote.json is left alone (a newer
// version, or a value this build would never write). leftAlone wraps it with
// why, and that text can name the file's absolute path, so a caller outside
// the TUI matches it with errors.Is and answers its own text.
var ErrRemoteLeftAlone = errors.New("remote.json is left alone")

// leftAlone is why a change is refused while remote.json is left alone: the
// sentinel, then why.
func (r *remoteState) leftAlone() error {
	return fmt.Errorf("%w: %s", ErrRemoteLeftAlone, r.loadErr)
}

// prune drops the enrollments that expired: one is good until its expiry, not
// at it.
func (r *remoteState) prune() {
	now := r.clock()
	r.enrollments = slices.DeleteFunc(r.enrollments, func(e *enrollment) bool { return !now.Before(e.expires) })
}

// worker is the enrolled worker called id, nil when there is none.
func (r *remoteState) worker(id string) *enrolledWorker {
	for _, w := range r.workers {
		if w.id == id {
			return w
		}
	}
	return nil
}

// setWorkspace keeps w as the setting of the workspace at path, a canonical
// path. It makes the map when the state never ran initRemote.
func (r *remoteState) setWorkspace(path string, w WorkspaceRemote) {
	if r.workspaces == nil {
		r.workspaces = map[string]WorkspaceRemote{}
	}
	r.workspaces[path] = w
}

// remoteFile is remote.json, version 1.
type remoteFile struct {
	Version     int                            `json:"version"`
	Workspaces  map[string]remoteFileWorkspace `json:"workspaces"`
	Enrollments []remoteFileEnrollment         `json:"enrollments"`
	Workers     []remoteFileWorker             `json:"workers"`
}

type remoteFileWorkspace struct {
	RemoteJobs     bool     `json:"remote_jobs"`
	RemoteEnv      []string `json:"remote_env,omitempty"`
	SecretPatterns []string `json:"secret_patterns,omitempty"`
}

type remoteFileEnrollment struct {
	ID          string    `json:"id"`
	TokenSHA256 string    `json:"token_sha256"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
}

type remoteFileWorker struct {
	ID               string    `json:"id"`
	CredentialSHA256 string    `json:"credential_sha256"`
	Enrolled         time.Time `json:"enrolled"`
	Expires          time.Time `json:"expires"`
	Build            string    `json:"build"`
	Arch             string    `json:"arch"`
}

// initRemote loads remote.json from the global config dir, as Boot does. A
// missing file is no settings, no enrollments and no workers. A file that is
// not JSON of the shape this build writes is moved aside and the state
// starts empty. A file that names a newer version, or holds a value that
// fails validation, is left exactly as it is: loadErr says why, saveRemote
// refuses, and a notice tells the next TUI (Boot returns it).
func (m *Model) initRemote() {
	now := m.remote.now
	m.remote = newRemoteState("", now)
	dir, err := config.GetGlobalConfigDir()
	if err != nil {
		log.For("remote").Warn("remote.no_global_dir", "err", err.Error())
		return
	}
	path := filepath.Join(dir, RemoteFile)
	r, err := loadRemote(path)
	if err == nil {
		r.now = now
		m.remote = r
		return
	}
	if errors.As(err, new(*remoteParseError)) {
		if quarantined := config.QuarantineCorruptFile(path); quarantined != "" {
			log.For("remote").Error("remote.corrupt", "path", path, "quarantine_path", quarantined, "err", err.Error())
			m.remote = newRemoteState(path, now)
			m.notifyErr(fmt.Errorf("remote: %s; it was moved to %s and remote.json starts empty", err, quarantined))
			return
		}
		// The file could not be moved: leave it alone like any other
		// refusal, so nothing writes over what could not be read.
	}
	log.For("remote").Error("remote.load_failed", "path", path, "err", err.Error())
	m.remote = newRemoteState(path, now)
	m.remote.loadErr = err.Error()
	m.remote.newer = errors.Is(err, errRemoteNewer)
	m.notifyErr(fmt.Errorf("remote: %s; remote jobs run locally and remote.json is left as it is", err))
}

// loadRemote reads the remote.json at path into a fresh state. An error that
// wraps *remoteParseError is a file to quarantine; any other is one to leave
// alone.
func loadRemote(path string) (remoteState, error) {
	r := newRemoteState(path, nil)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return remoteState{}, fmt.Errorf("read %s: %w", path, err)
	}
	// The version first, on its own: a newer build may have reshaped the rest,
	// and a file this build can't read the shape of is still not its to move.
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return remoteState{}, &remoteParseError{fmt.Errorf("parse %s: %w", path, err)}
	}
	switch {
	case head.Version > remoteFileVersion:
		return remoteState{}, fmt.Errorf("%w: %s is version %d, and this build reads version %d", errRemoteNewer, path, head.Version, remoteFileVersion)
	case head.Version < 1:
		return remoteState{}, fmt.Errorf("%s names version %d, which no build wrote", path, head.Version)
	}
	var f remoteFile
	if err := json.Unmarshal(data, &f); err != nil {
		return remoteState{}, &remoteParseError{fmt.Errorf("parse %s: %w", path, err)}
	}
	if err := r.adopt(f); err != nil {
		return remoteState{}, fmt.Errorf("validate %s: %w", path, err)
	}
	return r, nil
}

// adopt takes the settings, enrollments and workers of f into r, refusing a
// value this build would never have written itself.
func (r *remoteState) adopt(f remoteFile) error {
	if len(f.Enrollments) > MaxPendingEnrollments {
		return fmt.Errorf("%d enrollments; at most %d", len(f.Enrollments), MaxPendingEnrollments)
	}
	if len(f.Workers) > MaxWorkers {
		return fmt.Errorf("%d workers; at most %d", len(f.Workers), MaxWorkers)
	}
	for path, w := range f.Workspaces {
		if path == "" {
			return errors.New("a workspace is keyed by no path")
		}
		if err := checkRemoteWorkspace(path, w); err != nil {
			return err
		}
		r.setWorkspace(path, WorkspaceRemote{On: w.RemoteJobs, Env: slices.Clone(w.RemoteEnv), SecretPatterns: slices.Clone(w.SecretPatterns)})
	}
	ids := map[string]bool{}
	hashes := map[[32]byte]bool{}
	for _, fe := range f.Enrollments {
		hash, err := claimRemoteRecord("enrollment", fe.ID, fe.TokenSHA256, ids, hashes)
		if err != nil {
			return err
		}
		r.enrollments = append(r.enrollments, &enrollment{id: fe.ID, tokenHash: hash, created: fe.Created, expires: fe.Expires})
	}
	for _, fw := range f.Workers {
		hash, err := claimRemoteRecord("worker", fw.ID, fw.CredentialSHA256, ids, hashes)
		if err != nil {
			return err
		}
		r.workers = append(r.workers, &enrolledWorker{id: fw.ID, credHash: hash, enrolled: fw.Enrolled, expires: fw.Expires, build: fw.Build, arch: fw.Arch})
	}
	return nil
}

// checkRemoteWorkspace refuses a workspace entry that Story 5's
// SetWorkspaceRemote would never have stored, so a hand-edited file can't hold
// a pattern that never matches or an env name no job could pass on: at most
// sched.MaxRemoteEnv names, each one sched.ValidEnvName accepts, and at most
// remote.MaxPatterns patterns, each one remote.ValidPattern accepts. The error
// names the workspace and the entry.
func checkRemoteWorkspace(path string, w remoteFileWorkspace) error {
	if len(w.RemoteEnv) > sched.MaxRemoteEnv {
		return fmt.Errorf("workspace %q: %d remote_env names; at most %d", path, len(w.RemoteEnv), sched.MaxRemoteEnv)
	}
	for _, name := range w.RemoteEnv {
		if err := sched.ValidEnvName(name); err != nil {
			return fmt.Errorf("workspace %q: remote_env %q: %w", path, name, err)
		}
	}
	if len(w.SecretPatterns) > remote.MaxPatterns {
		return fmt.Errorf("workspace %q: %d secret_patterns; at most %d", path, len(w.SecretPatterns), remote.MaxPatterns)
	}
	for _, pattern := range w.SecretPatterns {
		if err := remote.ValidPattern(pattern); err != nil {
			return fmt.Errorf("workspace %q: secret_patterns %q: %w", path, pattern, err)
		}
	}
	return nil
}

// claimRemoteRecord checks one stored record against those already seen: it
// has an ID nobody else has, and a hash of 64 hex digits nobody else has. It
// returns the hash, and records both as seen.
func claimRemoteRecord(kind, id, hexHash string, ids map[string]bool, hashes map[[32]byte]bool) ([32]byte, error) {
	var hash [32]byte
	if id == "" {
		return hash, fmt.Errorf("a %s has no id", kind)
	}
	if ids[id] {
		return hash, fmt.Errorf("%s %q is listed twice", kind, id)
	}
	raw, err := hex.DecodeString(hexHash)
	if err != nil || len(raw) != sha256.Size {
		return hash, fmt.Errorf("%s %q: the hash is not 64 hex digits", kind, id)
	}
	copy(hash[:], raw)
	if hashes[hash] {
		return hash, fmt.Errorf("%s %q shares a hash with another record", kind, id)
	}
	ids[id], hashes[hash] = true, true
	return hash, nil
}

// saveRemote writes remote.json from the state through config.AtomicWriteFile,
// at mode 0600. It writes where initRemote found the file, or under the
// global config dir when the model never ran it, and fails with errRemoteNoDir
// only when neither is known. It refuses while the file is left alone
// (loadErr), so nothing overwrites what the model could not read. A caller
// changes the state first and puts it back when saveRemote fails.
func (m *Model) saveRemote() error {
	r := &m.remote
	if r.loadErr != "" {
		return r.leftAlone()
	}
	path := r.path
	if path == "" {
		dir, err := config.GetGlobalConfigDir()
		if err != nil {
			return fmt.Errorf("%w: %s", errRemoteNoDir, err)
		}
		path = filepath.Join(dir, RemoteFile)
	}
	f := remoteFile{
		Version:     remoteFileVersion,
		Workspaces:  map[string]remoteFileWorkspace{},
		Enrollments: []remoteFileEnrollment{},
		Workers:     []remoteFileWorker{},
	}
	for p, w := range r.workspaces {
		f.Workspaces[p] = remoteFileWorkspace{RemoteJobs: w.On, RemoteEnv: w.Env, SecretPatterns: w.SecretPatterns}
	}
	for _, e := range r.enrollments {
		f.Enrollments = append(f.Enrollments, remoteFileEnrollment{ID: e.id, TokenSHA256: hex.EncodeToString(e.tokenHash[:]), Created: e.created.UTC(), Expires: e.expires.UTC()})
	}
	for _, w := range r.workers {
		f.Workers = append(f.Workers, remoteFileWorker{ID: w.id, CredentialSHA256: hex.EncodeToString(w.credHash[:]), Enrolled: w.enrolled.UTC(), Expires: w.expires.UTC(), Build: w.build, Arch: w.arch})
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := config.AtomicWriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
