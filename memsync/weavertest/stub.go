// Package weavertest is a stub Weaver for tests: an httptest server that
// implements the repository list and the memory routes with Weaver's reply
// shapes, records each request and has switches for the failures the syncer
// must survive. Tests that use it live in an external test package, since
// it imports memsync.
package weavertest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aidan-bailey/loom/memsync"
)

// Key is the API key the stub accepts.
const Key = "wvk_test"

// Request is one request the stub saw.
type Request struct {
	Method string
	// Route is "GET repositories", "GET memories", "PUT file" or "DELETE file".
	Route string
	// Path is the ?path= of a file route.
	Path string
	// Meta is what the request body said about the writer.
	Meta memsync.Meta
}

// Stub is a running stub Weaver.
type Stub struct {
	srv *httptest.Server

	mu           sync.Mutex
	repos        []memsync.Repository
	files        map[string]map[string]string // repo ID -> path -> content
	everWritten  map[string]bool
	refused      map[string]map[string]string // repo ID -> path -> error_key
	requests     []Request
	pageSize     int
	down         bool
	unauthorized bool
	hang         time.Duration
	omitEver     bool
}

// New starts a stub, closed when the test ends.
func New(t testing.TB) *Stub {
	s := &Stub{
		files:       map[string]map[string]string{},
		everWritten: map[string]bool{},
		refused:     map[string]map[string]string{},
		pageSize:    100,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/repositories", s.handleRepositories)
	mux.HandleFunc("GET /api/v1/repositories/{id}/memories", s.handleMemories)
	mux.HandleFunc("PUT /api/v1/repositories/{id}/memories/file", s.handlePut)
	mux.HandleFunc("DELETE /api/v1/repositories/{id}/memories/file", s.handleDelete)
	s.srv = httptest.NewServer(s.guard(mux))
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the stub's base URL.
func (s *Stub) URL() string { return s.srv.URL }

// AddRepo adds a repository to the list, replacing one with the same ID.
func (s *Stub) AddRepo(r memsync.Repository) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.repos {
		if s.repos[i].ID == r.ID {
			s.repos[i] = r
			return
		}
	}
	s.repos = append(s.repos, r)
}

// RemoveRepo drops a repository from the list; its memory routes then
// answer a bare 404, as for a repository the key cannot see.
func (s *Stub) RemoveRepo(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.repos {
		if s.repos[i].ID == id {
			s.repos = append(s.repos[:i], s.repos[i+1:]...)
			break
		}
	}
}

// SetFile stores a file as a write would, marking the repository as having
// held one.
func (s *Stub) SetFile(repoID, path, content string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store(repoID, path, content)
}

func (s *Stub) store(repoID, path, content string) {
	if s.files[repoID] == nil {
		s.files[repoID] = map[string]string{}
	}
	s.files[repoID][path] = content
	s.everWritten[repoID] = true
}

// Files is a copy of a repository's live files, path to content.
func (s *Stub) Files(repoID string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for p, c := range s.files[repoID] {
		out[p] = c
	}
	return out
}

// Requests is every request so far, in order, those answered with a failure
// switch's status included.
func (s *Stub) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// SetPageSize sets how many repositories one list page holds (default 100).
func (s *Stub) SetPageSize(n int) { s.set(func() { s.pageSize = n }) }

// SetDown makes every route answer 503.
func (s *Stub) SetDown(v bool) { s.set(func() { s.down = v }) }

// SetHang makes every route sleep d before it answers (or until the client
// gives up).
func (s *Stub) SetHang(d time.Duration) { s.set(func() { s.hang = d }) }

// SetUnauthorized makes every route answer 401, whatever the key.
func (s *Stub) SetUnauthorized(v bool) { s.set(func() { s.unauthorized = v }) }

// OmitEverWritten leaves "ever_written" out of the memory list, as an older
// Weaver does.
func (s *Stub) OmitEverWritten(v bool) { s.set(func() { s.omitEver = v }) }

// RefusePath makes a PUT of path in a repository answer 400 with errorKey.
func (s *Stub) RefusePath(repoID, path, errorKey string) {
	s.set(func() {
		if s.refused[repoID] == nil {
			s.refused[repoID] = map[string]string{}
		}
		s.refused[repoID][path] = errorKey
	})
}

func (s *Stub) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, key, message string) {
	e := map[string]any{"code": code, "message": message}
	if key != "" {
		e["error_key"] = key
	}
	writeJSON(w, status, map[string]any{"error": e})
}

// guard applies the failure switches and the key check to every route.
func (s *Stub) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		hang, down, unauthorized := s.hang, s.down, s.unauthorized
		s.mu.Unlock()
		if hang > 0 {
			select {
			case <-time.After(hang):
			case <-r.Context().Done():
				return
			}
		}
		switch {
		case down:
			s.record(r, memsync.Meta{})
			writeError(w, http.StatusServiceUnavailable, "unavailable", "", "service unavailable")
		case unauthorized || r.Header.Get("Authorization") != "Bearer "+Key:
			s.record(r, memsync.Meta{})
			writeError(w, http.StatusUnauthorized, "unauthorized", "", "not authenticated")
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func routeOf(r *http.Request) string {
	switch {
	case strings.HasSuffix(r.URL.Path, "/file"):
		return r.Method + " file"
	case strings.HasSuffix(r.URL.Path, "/memories"):
		return r.Method + " memories"
	default:
		return r.Method + " repositories"
	}
}

func (s *Stub) record(r *http.Request, meta memsync.Meta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, Request{Method: r.Method, Route: routeOf(r), Path: r.URL.Query().Get("path"), Meta: meta})
}

// readMeta reads a request body's writer metadata; an empty body is none.
func readMeta(r *http.Request) (memsync.Meta, *string) {
	var body struct {
		Content *string `json:"content"`
		memsync.Meta
	}
	raw, _ := io.ReadAll(r.Body)
	if len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	return body.Meta, body.Content
}

func (s *Stub) handleRepositories(w http.ResponseWriter, r *http.Request) {
	s.record(r, memsync.Meta{})
	offset, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	s.mu.Lock()
	defer s.mu.Unlock()
	if offset > len(s.repos) {
		offset = len(s.repos)
	}
	end := min(offset+s.pageSize, len(s.repos))
	page := append([]memsync.Repository{}, s.repos[offset:end]...)
	meta := map[string]any{"cursor": nil, "has_more": end < len(s.repos)}
	if end < len(s.repos) {
		meta["cursor"] = strconv.Itoa(end)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": page, "meta": meta})
}

// known reports whether the repository is listed; it answers the bare 404
// itself when not. The caller holds no lock.
func (s *Stub) known(w http.ResponseWriter, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.repos {
		if r.ID == id {
			return true
		}
	}
	writeError(w, http.StatusNotFound, "not_found", "", "repository not found")
	return false
}

func (s *Stub) handleMemories(w http.ResponseWriter, r *http.Request) {
	s.record(r, memsync.Meta{})
	id := r.PathValue("id")
	if !s.known(w, id) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := make([]string, 0, len(s.files[id]))
	for p := range s.files[id] {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	files := make([]map[string]any, 0, len(paths))
	var index strings.Builder
	for _, p := range paths {
		c := s.files[id][p]
		sum := sha256.Sum256([]byte(c))
		files = append(files, map[string]any{"path": p, "content": c, "content_hash": hex.EncodeToString(sum[:])})
		fmt.Fprintf(&index, "- [%s](%s)\n", strings.TrimSuffix(p, ".md"), p)
	}
	data := map[string]any{"files": files, "index": index.String(), "index_truncated": false}
	if !s.omitEver {
		data["ever_written"] = s.everWritten[id]
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (s *Stub) handlePut(w http.ResponseWriter, r *http.Request) {
	meta, content := readMeta(r)
	s.record(r, meta)
	id, path := r.PathValue("id"), r.URL.Query().Get("path")
	if !s.known(w, id) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.EqualFold(path, memsync.IndexFile):
		writeError(w, http.StatusBadRequest, "validation_error", "memory_index_not_storable", "MEMORY.md is generated by Weaver and cannot be stored")
	case !memsync.ValidPath(path):
		writeError(w, http.StatusBadRequest, "validation_error", "memory_path_invalid", "memory path is invalid")
	case s.refused[id][path] != "":
		writeError(w, http.StatusBadRequest, "validation_error", s.refused[id][path], "refused")
	case content == nil:
		writeError(w, http.StatusBadRequest, "validation_error", "memory_content_invalid", "content is required")
	default:
		old, had := s.files[id][path]
		s.store(id, path, *content)
		status := http.StatusCreated
		if had && old == *content {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{"data": map[string]any{"path": path, "content": *content}})
	}
}

func (s *Stub) handleDelete(w http.ResponseWriter, r *http.Request) {
	meta, _ := readMeta(r)
	s.record(r, meta)
	id, path := r.PathValue("id"), r.URL.Query().Get("path")
	if !s.known(w, id) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.files[id][path]; !ok {
		writeError(w, http.StatusNotFound, "not_found", "memory_file_not_found", "memory file not found")
		return
	}
	delete(s.files[id], path)
	w.WriteHeader(http.StatusNoContent)
}
