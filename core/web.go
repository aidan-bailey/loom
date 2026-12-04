package core

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The web layer's settings and devices (internal/web). The model keeps them
// in web.json (web_store.go) and publishes them in ModelView.Web, so every
// client reads them from its replica (Core.Web); the requests that change
// them are ConfigureWeb, PairDevice and RevokeDevice.

// WebView is the web settings as a client sees them, and who is paired.
type WebView struct {
	Listen  string      // "127.0.0.1:7420"; "" when off
	Origin  string      // "https://loom.example.com"
	Serving bool        // the listener is up
	Addr    string      // what it listens on, while Serving
	Error   string      // why it is not serving, or why web.json was left alone
	Devices []WebDevice // sorted by Name; no token hashes
	Rev     uint64      // bumped by every ConfigureWeb; the layer rebinds when it changes
	// QuickReplies are the user's quick replies, nil while unset: the app
	// then offers DefaultQuickReplies. An empty list is a list.
	QuickReplies []string
	// Terminal is true while the web terminal is on: a paired device may
	// open a session's worktree shell (Core.SetWebTerminal). It is not part
	// of Rev: changing it never rebinds the listener.
	Terminal bool
	// Integration is the integration listener's settings and tokens: independent
	// of the phone web's Rev, Serving and Error.
	Integration IntegrationView
}

// IntegrationToken is a token of the integration API as a client sees it: its
// hash stays in the model.
type IntegrationToken struct {
	Name     string
	Created  time.Time
	LastUsed time.Time // zero: never used
}

// IntegrationView is the integration listener as a client sees it.
type IntegrationView struct {
	Listen  string             // "172.17.0.1:7421"; "" when off
	Serving bool               // the listener is up
	Addr    string             // what it listens on, while Serving
	Error   string             // why it is not serving, or why web.json was left alone
	Tokens  []IntegrationToken // sorted by Name; no hashes
	Rev     uint64             // bumped by every ConfigureIntegration; the layer rebinds when it changes

	// The Weaver connection memory sync uses (weaver.json): the URL and when
	// it was connected, both zero when none is, and why weaver.json was left
	// alone. Never the API key.
	WeaverURL         string
	WeaverConnectedAt time.Time
	WeaverError       string
}

// WebDevice is a paired device as a client sees it: its token hash and its
// push subscription stay in the model.
type WebDevice struct {
	Name     string
	Paired   time.Time
	LastSeen time.Time
	Notify   NotifySettings
	Push     PushState
}

// NotifySettings are the kinds of push a device takes, and until when it
// takes none.
type NotifySettings struct {
	Waiting     bool
	Finished    bool
	PausedUntil time.Time // zero: not paused
}

// Pairing is the one-time code PairDevice makes, and when it stops working.
type Pairing struct {
	Code    string // PairingCodeLen characters of PairingAlphabet, no dash
	Expires time.Time
}

// PushSubscription is the browser's push subscription, as the app posts it.
type PushSubscription struct {
	Endpoint string
	P256DH   string // unpadded base64url of a 65-byte uncompressed P-256 point
	Auth     string // unpadded base64url of 16 bytes
}

// PushTarget is a device the web layer may push to, with what it takes.
type PushTarget struct {
	Device       string
	Notify       NotifySettings
	Subscription PushSubscription
}

// PushState is how a device's push subscription stands: none, ok, expired
// or failing (PushFailing).
type PushState string

// The states of a push subscription besides failing (PushFailing).
const (
	PushNone    PushState = ""
	PushOK      PushState = "ok"
	PushExpired PushState = "expired"
)

// PushFailing is the state of a subscription whose last push the push
// service answered with status: "failing: <status>". Status 0 means the
// stored subscription failed ValidatePushSubscription on load and no push
// service was asked.
func PushFailing(status int) PushState { return PushState("failing: " + strconv.Itoa(status)) }

// VAPIDKey is the P-256 key pair the web layer signs its pushes with, made
// when the web is first enabled.
type VAPIDKey struct {
	Private []byte // the 32-byte P-256 scalar
	Public  []byte // the 65-byte uncompressed point
}

// The pairing code's alphabet (no 0, 1, I, L or O) and length, how long a
// code lives, how many wait at once and how many wrong ones lock redeeming,
// the most devices that can be paired, and web.json's name in the global dir.
const (
	PairingAlphabet   = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	PairingCodeLen    = 8
	PairingTTL        = 10 * time.Minute
	PairingMaxPending = 4
	PairingMaxMisses  = 5
	MaxWebDevices     = 16
	// MaxIntegrationTokens is the most tokens the integration API keeps.
	MaxIntegrationTokens = 16
	WebFile              = "web.json" // in the global dir
)

const (
	maxWebOrigin     = 255 // bytes
	maxDeviceNameLen = 32  // characters

	maxIntegrationTokenNameLen = 32 // characters
)

// The errors the web requests answer with; those that name a device wrap
// the sentinel (fmt.Errorf("%w: %q", ErrDeviceExists, name)).
var (
	ErrWebOff         = errors.New("web: not enabled; run loom web enable first")
	ErrPairingCode    = errors.New("pairing: the code is wrong, used or expired")
	ErrPairingLocked  = errors.New("pairing: too many wrong codes; run loom web pair again")
	ErrDeviceExists   = errors.New("pairing: a device has that name already")
	ErrTooManyDevices = errors.New("pairing: 16 devices are paired; revoke one first")
	ErrNoDevice       = errors.New("no device has that name")
)

// The errors the integration token requests answer with; the model wraps
// ErrIntegrationTokenExists and ErrNoIntegrationToken with the quoted name.
var (
	ErrIntegrationTokenExists   = errors.New("integration: a token has that name already")
	ErrTooManyIntegrationTokens = errors.New("integration: 16 tokens exist; revoke one first")
	ErrNoIntegrationToken       = errors.New("integration: no token has that name")
)

// The bounds on the quick replies a user sets (NormalizeQuickReplies).
const (
	MaxQuickReplies  = 12
	maxQuickReplyLen = 100 // characters
)

// ErrQuickReplies is what a refused quick-reply list wraps.
var ErrQuickReplies = errors.New("quick replies")

// DefaultQuickReplies are the quick replies the app offers while the user has
// set none: a fresh slice each call, so no caller's edit reaches another.
func DefaultQuickReplies() []string {
	return []string{"yes", "continue", "/compact", "/clear"}
}

// NormalizeQuickReplies checks a quick-reply list and returns it as the model
// keeps it: each reply trimmed, a duplicate after its first dropped. It
// refuses, wrapping ErrQuickReplies, a reply that is empty, not valid UTF-8,
// longer than maxQuickReplyLen characters or holding a control character (a
// newline among them), and a list of more than MaxQuickReplies. An empty list
// is a list: the app shows no chips.
func NormalizeQuickReplies(replies []string) ([]string, error) {
	out := make([]string, 0, len(replies))
	for i, r := range replies {
		r = strings.TrimSpace(r)
		switch {
		case r == "":
			return nil, fmt.Errorf("%w: reply %d is empty", ErrQuickReplies, i+1)
		case !utf8.ValidString(r):
			return nil, fmt.Errorf("%w: reply %d is not valid UTF-8", ErrQuickReplies, i+1)
		case utf8.RuneCountInString(r) > maxQuickReplyLen:
			return nil, fmt.Errorf("%w: reply %d is longer than %d characters", ErrQuickReplies, i+1, maxQuickReplyLen)
		case strings.IndexFunc(r, unicode.IsControl) >= 0:
			return nil, fmt.Errorf("%w: reply %d holds a newline or another control character", ErrQuickReplies, i+1)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) > MaxQuickReplies {
		return nil, fmt.Errorf("%w: %d replies; at most %d", ErrQuickReplies, len(out), MaxQuickReplies)
	}
	return out, nil
}

// noDeviceError is the error the model gives a name no device has. Both the
// model and IsNoDevice build it, so the text one makes is the text the other
// looks for.
func noDeviceError(name string) error {
	return fmt.Errorf("%w: %q", ErrNoDevice, name)
}

// IsNoDevice reports whether err says no device is called name: ErrNoDevice
// itself, or the text the model gives for that name. A client sees the
// second: the error crossed the rpc wire as text under CodeError, which
// WireError.Is does not map back to ErrNoDevice, so errors.Is cannot see the
// sentinel. It matches any error wrapping ErrNoDevice, whatever name that
// error carries; only the text comparison is exact to name, so over the wire
// another name's error is not this name's.
func IsNoDevice(err error, name string) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrNoDevice) || err.Error() == noDeviceError(name).Error()
}

// IsDeviceExists reports whether err says a device is called name already:
// ErrDeviceExists itself, or the text the model gives for that name
// (fmt.Errorf("%w: %q", ErrDeviceExists, name), what PairDevice and the host's
// redemption answer with). A client sees the second, as IsNoDevice's does:
// the error crossed the rpc wire as text under CodeError, which WireError.Is
// does not map back to ErrDeviceExists, so errors.Is cannot see the sentinel.
// It matches any error wrapping ErrDeviceExists, whatever name that error
// carries; only the text comparison is exact to name, so over the wire
// another name's error is not this name's.
func IsDeviceExists(err error, name string) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrDeviceExists) || err.Error() == fmt.Errorf("%w: %q", ErrDeviceExists, name).Error()
}

// validPort reports whether port is a port number written plainly: digits
// only, 1 to 65535, no sign and no leading zero.
func validPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n >= 1 && strconv.FormatUint(n, 10) == port
}

// ValidateWebListen checks a listen address: exactly 127.0.0.1 or ::1 and a
// port, written as net.JoinHostPort writes them (127.0.0.1:7420 or
// [::1]:7420). A host name such as localhost, any other address (another
// loopback one, 127.0.0.2, and the mapped ::ffff:127.0.0.1 too), a unix
// socket and a port outside 1 to 65535 are refused: only a process on this
// machine, cloudflared through the tunnel, may reach the listener.
func ValidateWebListen(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("listen %q: want a loopback address and a port, like 127.0.0.1:7420 or [::1]:7420", listen)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.String() != host || (addr != netip.AddrFrom4([4]byte{127, 0, 0, 1}) && addr != netip.IPv6Loopback()) {
		return fmt.Errorf("listen %q: the address must be the loopback IP literal 127.0.0.1 or ::1", listen)
	}
	if !validPort(port) {
		return fmt.Errorf("listen %q: the port must be a number from 1 to 65535", listen)
	}
	if want := net.JoinHostPort(host, port); listen != want {
		return fmt.Errorf("listen %q: write it as %s", listen, want)
	}
	return nil
}

// ValidateIntegrationListen checks the integration listener's address: an IP
// literal, any address, written as net.JoinHostPort writes it, with a port from
// 1 to 65535 (172.17.0.1:7421, 0.0.0.0:7421, [::]:7421). A host name could
// resolve to anything at bind time, so it is refused with a unix socket, a zone,
// a bracketed IPv4 address and any non-canonical spelling.
func ValidateIntegrationListen(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("listen %q: want an IP address and a port, like 172.17.0.1:7421 or [::]:7421", listen)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.String() != host || addr.Zone() != "" {
		return fmt.Errorf("listen %q: the address must be an IP literal in its canonical spelling, not a host name", listen)
	}
	if !validPort(port) {
		return fmt.Errorf("listen %q: the port must be a number from 1 to 65535", listen)
	}
	if want := net.JoinHostPort(host, port); listen != want {
		return fmt.Errorf("listen %q: write it as %s", listen, want)
	}
	return nil
}

// LocalOrigin is the origin a browser on the daemon's machine reaches a bound
// listener at: http://loom.localhost:<port> for addr 127.0.0.1:<port> or
// [::1]:<port>, written as net.JoinHostPort writes them (what a listener's
// Addr gives), with a port from 1 to 65535. Browsers resolve every
// *.localhost name to loopback and keep a cookie for one apart from every
// other name (though not from another port on that name). Bare localhost and the IP
// literal are never the local origin: a device cookie set there would reach
// every server the browser reaches on that name, on any port, and the model
// ties a token to no origin. Another loopback IP literal has no local origin
// and the error says to listen on 127.0.0.1 or ::1; any other address is an
// error too.
func LocalOrigin(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("address %q: want a loopback IP literal and a port from 1 to 65535, like 127.0.0.1:7420", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.String() != host || !ip.IsLoopback() || !validPort(port) {
		return "", fmt.Errorf("address %q: want a loopback IP literal and a port from 1 to 65535, like 127.0.0.1:7420", addr)
	}
	if ip != netip.AddrFrom4([4]byte{127, 0, 0, 1}) && ip != netip.IPv6Loopback() {
		return "", fmt.Errorf("address %q has no local origin: listen on 127.0.0.1 or ::1", addr)
	}
	return "http://loom.localhost:" + port, nil
}

// ValidateWebOrigin checks the origin the phone reaches loom at:
// https://<host>[:<port>] in lower case with no user, path, query or
// fragment, or for development http://127.0.0.1:<port> or
// http://localhost:<port>, at most 255 bytes. The web layer compares the
// Host and Origin headers with it, after dropping a default port from the
// header (a browser never sends one), so write the origin the way the
// address bar shows it. A default port written here (https://host:443) is
// not refused by this check.
func ValidateWebOrigin(origin string) error {
	if len(origin) > maxWebOrigin {
		return fmt.Errorf("origin is longer than %d bytes", maxWebOrigin)
	}
	bad := func(why string) error { return fmt.Errorf("origin %q: %s", origin, why) }
	u, err := url.Parse(origin)
	if err != nil || u.String() != origin {
		return bad("write it as https://<host>[:<port>], in lower case")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return bad("the scheme must be https")
	}
	if u.Opaque != "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return bad("it has no user, path, query or fragment")
	}
	host, port := u.Hostname(), u.Port()
	if host == "" || host != strings.ToLower(host) {
		return bad("the host must be named, in lower case")
	}
	if strings.HasSuffix(u.Host, ":") || (port != "" && !validPort(port)) {
		return bad("the port must be a number from 1 to 65535")
	}
	if u.Scheme == "http" && (port == "" || (host != "127.0.0.1" && host != "localhost")) {
		return bad("http is for development only: 127.0.0.1 or localhost, with a port")
	}
	return nil
}

// ValidateDeviceName checks a device name and returns it trimmed: 1 to 32
// characters, none of them a control character. Whether a device has it
// already is for the model to say (ErrDeviceExists).
func ValidateDeviceName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) {
		return "", errors.New("device name: not valid UTF-8")
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > maxDeviceNameLen {
		return "", fmt.Errorf("device name: want 1 to %d characters, got %d", maxDeviceNameLen, n)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("device name: no control characters")
		}
	}
	return name, nil
}

// ValidateIntegrationTokenName checks an integration token name and returns it
// trimmed: ValidateDeviceName's rule, 1 to 32 characters, none of them a control
// character. Whether a token has it already is for the model to say
// (ErrIntegrationTokenExists).
func ValidateIntegrationTokenName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) {
		return "", errors.New("token name: not valid UTF-8")
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > maxIntegrationTokenNameLen {
		return "", fmt.Errorf("token name: want 1 to %d characters, got %d", maxIntegrationTokenNameLen, n)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("token name: no control characters")
		}
	}
	return name, nil
}

// NormalizePairingCode puts a code as typed into the form the model keeps:
// upper case, with dashes and spaces dropped. It reports false unless what
// is left is PairingCodeLen characters of PairingAlphabet.
func NormalizePairingCode(code string) (string, bool) {
	out := make([]byte, 0, PairingCodeLen)
	for i := 0; i < len(code); i++ {
		c := code[i]
		if c == '-' || c == ' ' {
			continue
		}
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if len(out) == PairingCodeLen || strings.IndexByte(PairingAlphabet, c) < 0 {
			return "", false
		}
		out = append(out, c)
	}
	if len(out) != PairingCodeLen {
		return "", false
	}
	return string(out), true
}

// ConfigureWeb sets where the web listens and the origin the phone reaches
// it at, and writes web.json (Core.ConfigureWeb). Both are validated. An
// empty listen turns the web off and keeps the origin (its argument is not
// read), the devices and the key, and voids every pending pairing code, so a
// later enable starts with none (the count of wrong codes is reset by the
// next PairDevice). The first enable makes the VAPID key, which every later
// enable keeps: push subscriptions are bound to it. Every
// call that succeeds, whatever it changed, bumps the revision (WebView.Rev)
// and clears what the web layer reported (WebServing): the layer rebinds
// whenever the revision changes, so running enable again retries a bind that
// failed, and a disable and an enable that one Sync coalesces still differ.
// Settings already in force, with the key made, write nothing. It is refused
// while web.json is left alone, and when the write fails (errWebNoDir when
// the model has no path and the global dir is unknown) nothing has changed,
// the revision included.
func (m *Model) ConfigureWeb(listen, origin string) error {
	w := &m.web
	if w.loadErr != "" {
		return w.leftAlone()
	}
	if listen == "" {
		origin = w.origin
	} else {
		if err := ValidateWebListen(listen); err != nil {
			return err
		}
		if err := ValidateWebOrigin(origin); err != nil {
			return err
		}
	}
	needKey := listen != "" && len(w.vapid.Private) == 0
	needWrite := listen != w.listen || origin != w.origin || needKey
	prev := *w
	w.rev++
	w.serving, w.addr, w.servingErr = false, "", ""
	w.listen, w.origin = listen, origin
	if needKey {
		key, err := newVAPIDKey()
		if err != nil {
			*w = prev
			return err
		}
		w.vapid = key
	}
	if needWrite {
		if err := m.saveWeb(); err != nil {
			*w = prev
			return err
		}
	}
	if listen == "" {
		w.pending = nil
	}
	return nil
}

// SetWebTerminal turns the web terminal on or off and writes web.json
// (Core.SetWebTerminal): while it is on, a paired device may open a
// session's worktree shell through the web layer. It never touches the
// revision (WebView.Rev) or what the layer reported: the layer rebinds its
// listener and ends every stream when the revision changes, and only
// ConfigureWeb bumps it; the layer follows this switch through the published
// view instead. A value already in force writes nothing. It works while the
// web is off, like RevokeDevice, and is refused while web.json is left alone,
// the value in force included. When the write fails the switch is as it was.
// Loop goroutine only.
func (m *Model) SetWebTerminal(on bool) error {
	w := &m.web
	if w.loadErr != "" {
		return w.leftAlone()
	}
	if on == w.terminal {
		return nil
	}
	prev := w.terminal
	w.terminal = on
	if err := m.saveWeb(); err != nil {
		w.terminal = prev
		return fmt.Errorf("save web terminal: %w", err)
	}
	return nil
}

// PairDevice makes the one-time code that pairs a device under name
// (Core.PairDevice): PairingCodeLen characters of PairingAlphabet, good for
// PairingTTL. The code lives in memory only, so a daemon restart voids it,
// and is not in the view. A second code for the same name replaces the
// first, and at most PairingMaxPending wait: one more voids the oldest.
// Starting a pairing also resets the count of wrong codes, which locks
// redeeming at PairingMaxMisses. The web must be on (ErrWebOff, which is
// also what a web.json left alone answers), the name valid and not a
// paired device's (ErrDeviceExists), and fewer than MaxWebDevices paired
// (ErrTooManyDevices): the codes waiting are not devices and don't count,
// and redeeming a code checks the limit again.
func (m *Model) PairDevice(name string) (Pairing, error) {
	w := &m.web
	if w.loadErr != "" || w.listen == "" {
		return Pairing{}, ErrWebOff
	}
	name, err := ValidateDeviceName(name)
	if err != nil {
		return Pairing{}, err
	}
	if w.find(name) != nil {
		return Pairing{}, fmt.Errorf("%w: %q", ErrDeviceExists, name)
	}
	if len(w.devices) >= MaxWebDevices {
		return Pairing{}, ErrTooManyDevices
	}
	code, err := newPairingCode()
	if err != nil {
		return Pairing{}, err
	}
	w.prune()
	p := pendingPairing{code: code, name: name, expires: w.clock().Add(PairingTTL)}
	w.pending = slices.DeleteFunc(w.pending, func(q pendingPairing) bool { return q.name == name })
	w.pending = append(w.pending, p)
	if n := len(w.pending) - PairingMaxPending; n > 0 {
		w.pending = slices.Delete(w.pending, 0, n)
	}
	w.misses = 0
	return Pairing{Code: p.code, Expires: p.expires}, nil
}

// RevokeDevice unpairs the device called name (Core.RevokeDevice): its
// record, token hash and push subscription go from web.json, and its
// cookie stops working. The next publish tells the web layer, which ends
// the device's streams. It works while the web is off. ErrNoDevice for a
// name no device has; refused while web.json is left alone; when the write
// fails the device stays paired.
func (m *Model) RevokeDevice(name string) error {
	w := &m.web
	if w.loadErr != "" {
		return w.leftAlone()
	}
	i := slices.IndexFunc(w.devices, func(d *webDevice) bool { return d.name == name })
	if i < 0 {
		return noDeviceError(name)
	}
	prev := w.devices
	w.devices = slices.Delete(slices.Clone(prev), i, i+1)
	if err := m.saveWeb(); err != nil {
		w.devices = prev
		return err
	}
	return nil
}
