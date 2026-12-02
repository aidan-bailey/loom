package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/aidan-bailey/loom/log"
)

// The integration API's settings and tokens (Core.ConfigureIntegration,
// AddIntegrationToken, RevokeIntegrationToken): web.json's integration block,
// published in WebView.Integration. Loop goroutine only, like the rest of the
// web state.

// ConfigureIntegration sets where the integration API listens and writes
// web.json (Core.ConfigureIntegration). A non-empty listen must pass
// ValidateIntegrationListen; an empty one turns the listener off and keeps the
// tokens. It works while the phone web is off. Every call that succeeds bumps
// the revision (IntegrationView.Rev) and clears what the layer reported, so the
// layer rebinds and a retry of a failed bind starts clean; it writes only when
// the listen changed. It is refused while web.json is left alone, and when the
// write fails nothing has changed, the revision included.
func (m *Model) ConfigureIntegration(listen string) error {
	w := &m.web
	if w.loadErr != "" {
		return w.leftAlone()
	}
	if listen != "" {
		if err := ValidateIntegrationListen(listen); err != nil {
			return err
		}
	}
	prev := *w
	w.integration.rev++
	w.integration.serving, w.integration.addr, w.integration.servingErr = false, "", ""
	w.integration.listen = listen
	if listen != prev.integration.listen {
		if err := m.saveWeb(); err != nil {
			*w = prev
			return err
		}
	}
	return nil
}

// AddIntegrationToken mints a token under name (Core.AddIntegrationToken): 32
// bytes from crypto/rand, of which the model keeps the SHA-256, and returns the
// unpadded base64url of them once. The name goes through
// ValidateIntegrationTokenName and must be free (ErrIntegrationTokenExists, with
// the name), and at most MaxIntegrationTokens may exist
// (ErrTooManyIntegrationTokens). Refused while web.json is left alone; when the
// write fails the token is dropped and not returned. Neither the token nor its
// hash is logged.
func (m *Model) AddIntegrationToken(name string) (string, error) {
	w := &m.web
	if w.loadErr != "" {
		return "", w.leftAlone()
	}
	name, err := ValidateIntegrationTokenName(name)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(w.integration.tokens, func(t *integrationToken) bool { return t.name == name }) {
		return "", fmt.Errorf("%w: %q", ErrIntegrationTokenExists, name)
	}
	if len(w.integration.tokens) >= MaxIntegrationTokens {
		return "", ErrTooManyIntegrationTokens
	}
	raw := make([]byte, webTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("integration: make a token: %w", err)
	}
	t := &integrationToken{name: name, hash: sha256.Sum256(raw), created: w.clock()}
	prev := w.integration.tokens
	next := append(slices.Clone(prev), t)
	slices.SortFunc(next, func(a, b *integrationToken) int { return strings.Compare(a.name, b.name) })
	w.integration.tokens = next
	if err := m.saveWeb(); err != nil {
		w.integration.tokens = prev
		return "", fmt.Errorf("integration: %w", err)
	}
	log.For("core").Info("web.integration_token_added", "name", name)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// RevokeIntegrationToken drops the token called name (Core.RevokeIntegrationToken).
// ErrNoIntegrationToken, with the name, for one that does not exist; refused
// while web.json is left alone; when the write fails the token stays. It never
// touches the listener or the revision: the sessions the token created stay
// recorded under its name.
func (m *Model) RevokeIntegrationToken(name string) error {
	w := &m.web
	if w.loadErr != "" {
		return w.leftAlone()
	}
	i := slices.IndexFunc(w.integration.tokens, func(t *integrationToken) bool { return t.name == name })
	if i < 0 {
		return fmt.Errorf("%w: %q", ErrNoIntegrationToken, name)
	}
	prev := w.integration.tokens
	w.integration.tokens = slices.Delete(slices.Clone(prev), i, i+1)
	if err := m.saveWeb(); err != nil {
		w.integration.tokens = prev
		return fmt.Errorf("integration: %w", err)
	}
	log.For("core").Info("web.integration_token_revoked", "name", name)
	return nil
}
