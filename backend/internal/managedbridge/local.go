package managedbridge

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Local provides an opt-in, per-installation setup when no adapter was
// configured by the operator. The internal control key never leaves the process.
type Local struct {
	mu                        sync.RWMutex
	dir, name, secret, origin string
	key                       string
	active                    *localAdapter
	broken                    bool
	pending                   *Setup
}
type localAdapter struct {
	provider Provider
	handler  http.Handler
	accio    *Accio
	host     string
}
type Setup struct {
	Direct   bool   `json:"direct,omitempty"`
	Region   string `json:"region"`
	ClientID string `json:"client_id,omitempty"`
	TeamID   string `json:"team_id,omitempty"`
	Callback string `json:"callback,omitempty"`
	PanelURL string `json:"panel_url,omitempty"`
	PanelKey string `json:"api_key,omitempty"`
	Consent  bool   `json:"consent,omitempty"`
}

var errSetup = errors.New("invalid provider settings")

func NewLocal(name, dir, secret string, port int) *Local {
	if (name != "accio" && name != "workbuddy") || port < 1 || port > 65535 || len(secret) < 16 || dir == "" {
		return nil
	}
	l := &Local{name: name, dir: dir, secret: secret, key: randomID(), origin: "http://127.0.0.1:" + strconv.Itoa(port) + "/api/v1/internal/managed/" + name}
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return l
	}
	if err != nil {
		l.broken = true
		return l
	}
	defer func() { _ = root.Close() }()
	ct, err := root.ReadFile(l.filename())
	if os.IsNotExist(err) {
		return l
	}
	l.broken = true
	if err != nil {
		return l
	}
	box, err := l.box()
	if err != nil {
		return l
	}
	data, err := box.Open(nil, nil, ct, []byte(name))
	var s Setup
	if err != nil || json.Unmarshal(data, &s) != nil {
		return l
	}
	l.active, err = l.build(s)
	l.broken = err != nil
	return l
}
func (l *Local) filename() string { return "managed-" + l.name + "-settings.enc" }
func (l *Local) box() (cipher.AEAD, error) {
	k := sha256.Sum256([]byte("sub2api/managed-settings/v1\x00" + l.secret))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
func (l *Local) build(s Setup) (*localAdapter, error) {
	if s.Region != "cn" && s.Region != "global" {
		return nil, errSetup
	}
	if l.name == "accio" {
		if s.Direct || s.Consent || s.PanelKey != "" || s.PanelURL != "" {
			return nil, errSetup
		}
		a, err := newAccio(s.ClientID, s.Callback, s.TeamID, s.Region, filepath.Join(l.dir, "managed-accio"), true)
		if err != nil {
			return nil, errSetup
		}
		host := "www.accio-ai.com"
		if s.Region == "global" {
			host = "zh.accio.com"
		}
		return &localAdapter{provider: a, handler: Handler(l.key, a), accio: a, host: host}, nil
	}
	if s.Direct {
		if !s.Consent || s.PanelKey != "" || s.PanelURL != "" || s.ClientID != "" || s.Callback != "" {
			return nil, errSetup
		}
		w := newBuddyBrowser(s.Region, filepath.Join(l.dir, "managed-workbuddy"))
		return &localAdapter{provider: w, handler: Handler(l.key, w)}, nil
	}
	if !s.Consent || len(s.PanelKey) < 16 || len(s.PanelKey) > 512 || len(s.PanelURL) > 2048 || s.ClientID != "" || s.Callback != "" {
		return nil, errSetup
	}
	p, err := NewWorkBuddy(s.PanelURL, s.PanelKey, s.Region)
	if err != nil {
		return nil, errSetup
	}
	w, ok := p.(*workBuddy)
	if !ok {
		return nil, errSetup
	}
	transport, ok := w.client.Transport.(*http.Transport)
	if !ok {
		return nil, errSetup
	}
	transport.DialContext = dialPrivatePanel
	return &localAdapter{provider: p, handler: Handler(l.key, p)}, nil
}

// Restrict browser-configured panels at connection time, including every DNS
// lookup. Do not forward a panel secret to public, link-local or loopback IPs.
func dialPrivatePanel(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errSetup
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, errSetup
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsPrivate() {
			continue
		}
		c, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
	}
	return nil, errSetup
}

func (l *Local) Configure(s Setup) error {
	a, err := l.build(s)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if (l.active != nil && l.pending == nil) || l.broken {
		return errSetup
	}
	l.active = a
	l.pending = &s
	return nil
}

func (l *Local) Direct() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.active == nil {
		return false
	}
	_, ok := l.active.provider.(*buddyBrowser)
	return ok
}

func (l *Local) Pending() bool { l.mu.RLock(); defer l.mu.RUnlock(); return l.pending != nil }

// Persist only after the same provider instance has confirmed authorization.
func (l *Local) Commit(ctx context.Context, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		return nil
	}
	status, err := l.active.provider.Poll(ctx, id)
	if err != nil || status.State != "ready" {
		return errSetup
	}
	data, err := json.Marshal(l.pending)
	if err != nil {
		return err
	}
	box, err := l.box()
	if err != nil {
		return err
	}
	// NewGCMWithRandomNonce requires nil here and prepends a fresh nonce to the ciphertext.
	ct := box.Seal(nil, nil, data, []byte(l.name)) //nolint:gosec // G407: the standard library generates the nonce internally.
	if err = os.MkdirAll(l.dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(l.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tmp := ".managed-" + randomID()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	_, err = f.Write(ct)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = root.Link(tmp, l.filename()); err != nil {
		return err
	}
	l.pending = nil
	return nil
}
func (l *Local) Connection() (origin, key, host string, ready, broken bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.active == nil {
		return l.origin, "", "", false, l.broken
	}
	return l.origin, l.key, l.active.host, true, false
}
func (l *Local) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.RLock()
	a := l.active
	l.mu.RUnlock()
	if a == nil {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == AccioCallbackPath && a.accio != nil {
		a.accio.Callback(w, r)
		return
	}
	a.handler.ServeHTTP(w, r)
}
func (l *Local) SelectTeam(ctx context.Context, id, team string) error {
	l.mu.RLock()
	a := l.active
	l.mu.RUnlock()
	if a == nil || a.accio == nil {
		return errAccio
	}
	return a.accio.selectTeam(ctx, id, team)
}
func ValidPanelLogin(raw string) bool { return wbLoginURL(raw) }

func (l *Local) PanelModels(ctx context.Context, id string) ([]string, error) {
	l.mu.RLock()
	a := l.active
	l.mu.RUnlock()
	if a == nil || l.name != "workbuddy" {
		return nil, errSetup
	}
	if w, ok := a.provider.(*buddyBrowser); ok {
		state, err := w.Poll(ctx, id)
		return state.Models, err
	}
	b, err := a.provider.Complete(ctx, id)
	return b.Models, err
}
