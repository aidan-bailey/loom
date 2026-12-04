package memsync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrBadConnection is returned by ParseConnection. Its text never quotes
// the URL or the key.
var ErrBadConnection = errors.New("invalid Weaver connection")

const (
	keyPrefix = "wvk_"

	requestTimeout  = 5 * time.Second
	pageLimit       = 100
	maxPages        = 50
	maxMemoriesBody = 150 << 20 // 500 files of 256 KiB, plus slack
	maxSmallBody    = 4 << 20
	maxErrorBody    = 64 << 10
	maxMetaBytes    = 200
	maxMessageBytes = 200
)

// Connection is where Weaver is and the key that opens it. The key is a
// secret: it is never logged and never part of an error.
type Connection struct {
	URL    string
	APIKey string
}

// ParseConnection checks a Weaver base URL and API key: an absolute http or
// https URL with a host and no userinfo, path (a trailing "/" is trimmed),
// query or fragment, and a key starting "wvk_". Errors name the problem,
// never the values.
func ParseConnection(rawURL, apiKey string) (Connection, error) {
	rawURL, apiKey = strings.TrimSpace(rawURL), strings.TrimSpace(apiKey)
	if len(apiKey) <= len(keyPrefix) || !strings.HasPrefix(apiKey, keyPrefix) || strings.ContainsAny(apiKey, " \t\r\n") {
		return Connection{}, fmt.Errorf("%w: the API key must be a Weaver API key", ErrBadConnection)
	}
	if strings.ContainsAny(rawURL, "?#") {
		return Connection{}, fmt.Errorf("%w: the URL must have no query or fragment", ErrBadConnection)
	}
	u, err := url.Parse(strings.TrimSuffix(rawURL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Connection{}, fmt.Errorf("%w: the URL must be an absolute http or https URL with a host", ErrBadConnection)
	}
	if u.User != nil {
		return Connection{}, fmt.Errorf("%w: the URL must have no user information", ErrBadConnection)
	}
	if u.Path != "" || u.RawPath != "" {
		return Connection{}, fmt.Errorf("%w: the URL must be the API base, with no path", ErrBadConnection)
	}
	return Connection{URL: u.Scheme + "://" + u.Host, APIKey: apiKey}, nil
}

// Repository is one entry of Weaver's repository list.
type Repository struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	NamespaceSlug string `json:"namespace_slug"`
	LoomWorkspace string `json:"loom_workspace"`
}

// File is one live memory file in Weaver.
type File struct {
	Path, Content, ContentHash string
}

// Set is a repository's memory: its live files, Weaver's generated index
// and whether it ever held a file (nil when Weaver's reply has no
// "ever_written", as an older Weaver's has none).
type Set struct {
	Files       []File
	Index       string
	EverWritten *bool
}

// Meta says who wrote a file; Weaver stores each field (at most 200 bytes,
// which the client enforces) on the version.
type Meta struct {
	Workspace string `json:"loom_workspace,omitempty"`
	Session   string `json:"loom_session,omitempty"`
	Agent     string `json:"agent,omitempty"`
}

func (m Meta) clipped() Meta {
	return Meta{Workspace: clip(m.Workspace, maxMetaBytes), Session: clip(m.Session, maxMetaBytes), Agent: clip(m.Agent, maxMetaBytes)}
}

// clip cuts s to at most n bytes without splitting a UTF-8 sequence.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// APIError is an error reply from Weaver: {"error":{"code","error_key","message"}}.
type APIError struct {
	Status  int
	Code    string
	Key     string
	Message string
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("weaver: status %d", e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Key != "" {
		s += " (" + e.Key + ")"
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// Outcome says what a failed call means for the syncer.
type Outcome int

const (
	// Transient: Weaver could not answer now (network, timeout, 5xx, 429,
	// an undecodable reply). Retry with backoff.
	Transient Outcome = iota
	// Unauthorized: the key was refused (401). Stop until the key changes.
	Unauthorized
	// RepoGone: a bare 404, a repository the key cannot see.
	RepoGone
	// Refused: Weaver understood and said no (another 4xx). Retrying the
	// same content will not help.
	Refused
)

// Classify sorts a non-nil error from Client into an Outcome.
func Classify(err error) Outcome {
	var ae *APIError
	if !errors.As(err, &ae) {
		return Transient
	}
	switch {
	case ae.Status >= 500 || ae.Status == http.StatusTooManyRequests:
		return Transient
	case ae.Status == http.StatusUnauthorized:
		return Unauthorized
	case ae.Status == http.StatusNotFound && ae.Key == "":
		return RepoGone
	default:
		return Refused
	}
}

// Client talks to Weaver's repository and memory routes.
type Client struct {
	conn Connection
	hc   *http.Client
}

// NewClient returns a client for conn; a nil hc gets a 5 s timeout.
func NewClient(conn Connection, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: requestTimeout}
	}
	return &Client{conn: conn, hc: hc}
}

// Repositories lists every repository the key can see, following the
// pages. A list still unfinished after 50 pages is an error, never a
// truncated answer: a repository missing from it would look unmapped.
func (c *Client) Repositories(ctx context.Context) ([]Repository, error) {
	var all []Repository
	cursor := ""
	for range maxPages {
		q := url.Values{"limit": {fmt.Sprint(pageLimit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page struct {
			Data []Repository `json:"data"`
			Meta struct {
				Cursor  *string `json:"cursor"`
				HasMore bool    `json:"has_more"`
			} `json:"meta"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v1/repositories", q, nil, maxSmallBody, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if !page.Meta.HasMore {
			return all, nil
		}
		if page.Meta.Cursor == nil || *page.Meta.Cursor == "" {
			return nil, errors.New("weaver: repository list has more pages but no cursor")
		}
		cursor = *page.Meta.Cursor
	}
	return nil, fmt.Errorf("weaver: repository list longer than %d pages", maxPages)
}

// Memories reads a repository's whole memory set.
func (c *Client) Memories(ctx context.Context, repoID string) (Set, error) {
	var resp struct {
		Data struct {
			Files []struct {
				Path        string `json:"path"`
				Content     string `json:"content"`
				ContentHash string `json:"content_hash"`
			} `json:"files"`
			Index       string `json:"index"`
			EverWritten *bool  `json:"ever_written"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, repoRoute(repoID), nil, nil, maxMemoriesBody, &resp); err != nil {
		return Set{}, err
	}
	set := Set{Index: resp.Data.Index, EverWritten: resp.Data.EverWritten}
	for _, f := range resp.Data.Files {
		set.Files = append(set.Files, File{Path: f.Path, Content: f.Content, ContentHash: f.ContentHash})
	}
	return set, nil
}

// PutFile writes one memory file: 201 (a new version) and 200 (unchanged)
// both succeed.
func (c *Client) PutFile(ctx context.Context, repoID, path, content string, meta Meta) error {
	body := struct {
		Content string `json:"content"`
		Meta
	}{content, meta.clipped()}
	return c.do(ctx, http.MethodPut, repoRoute(repoID)+"/file", url.Values{"path": {path}}, body, maxSmallBody, nil)
}

// DeleteFile removes one memory file; a file already gone (404
// memory_file_not_found) is success. A bare 404 is the repository gone and
// stays an error.
func (c *Client) DeleteFile(ctx context.Context, repoID, path string, meta Meta) error {
	err := c.do(ctx, http.MethodDelete, repoRoute(repoID)+"/file", url.Values{"path": {path}}, meta.clipped(), maxSmallBody, nil)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound && ae.Key == "memory_file_not_found" {
		return nil
	}
	return err
}

func repoRoute(repoID string) string {
	return "/api/v1/repositories/" + url.PathEscape(repoID) + "/memories"
}

// do sends one request. A reply of 2xx is decoded into out (when non-nil),
// reading at most limit bytes; any other is an *APIError. Transport errors
// are unwrapped from net/http's *url.Error, whose text carries the address.
func (c *Client) do(ctx context.Context, method, route string, q url.Values, body any, limit int64, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("weaver: encode request: %w", err)
		}
		rd = bytes.NewReader(data)
	}
	target := c.conn.URL + route
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return errors.New("weaver: build request")
	}
	req.Header.Set("Authorization", "Bearer "+c.conn.APIKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("weaver: %s %s: %w", method, route, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readAPIError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("weaver: %s %s: read reply: %w", method, route, err)
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("weaver: %s %s: reply over %d bytes", method, route, limit)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("weaver: %s %s: decode reply: %w", method, route, err)
	}
	return nil
}

func readAPIError(resp *http.Response) *APIError {
	ae := &APIError{Status: resp.StatusCode}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Key     string `json:"error_key"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &env) == nil {
		ae.Code, ae.Key, ae.Message = env.Error.Code, env.Error.Key, clip(env.Error.Message, maxMessageBytes)
	}
	return ae
}
