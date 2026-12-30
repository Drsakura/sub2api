package managedbridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wbFlowTTL  = 10 * time.Minute
	wbMaxFlows = 32
	wbMaxReply = 4 << 20
)

// WorkBuddy's chat API schedules a pool, not a single OAuth identity. One
// dedicated panel = one Sub2API binding, even if the panel contains many UIDs.
type workBuddy struct {
	base, panelKey, realm string
	client                *http.Client
	mu                    sync.Mutex
	flows                 map[string]*wbFlow
}

type wbFlow struct {
	mu      sync.Mutex
	state   string // panel-side OAuth state, never used as our own flow ID
	status  Status
	binding Binding
	expires time.Time
}

func ValidWorkBuddyOrigin(raw string) bool {
	_, ok := parseWorkBuddyOrigin(raw)
	return ok
}

func parseWorkBuddyOrigin(baseURL string) (*url.URL, bool) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") || strings.Contains(baseURL, "#") {
		return nil, false
	}
	return u, true
}

// NewWorkBuddy expects a trusted, server-configured panel origin (not /v1).
// The caller must opt in to the panel's login side effects before enabling it:
// the panel can revive an account, check in, or activate a global trial.
func NewWorkBuddy(baseURL, panelKey, realm string) (Provider, error) {
	u, ok := parseWorkBuddyOrigin(baseURL)
	if !ok {
		return nil, errors.New("workbuddy: expected a panel origin")
	}
	if strings.TrimSpace(panelKey) == "" || strings.ContainsAny(panelKey, " \t\r\n") || (realm != "cn" && realm != "global") {
		return nil, errors.New("workbuddy: invalid panel key or realm")
	}
	return &workBuddy{
		base: u.Scheme + "://" + u.Host, panelKey: panelKey, realm: realm,
		flows: make(map[string]*wbFlow),
		client: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{ResponseHeaderTimeout: 5 * time.Minute, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second},
		},
	}, nil
}

func (w *workBuddy) gatewayKey() string {
	mac := hmac.New(sha256.New, []byte(w.panelKey))
	fmt.Fprintf(mac, "sub2api/workbuddy/pool/v1\x00%s\x00%s", w.base, w.realm)
	return "wb_" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (w *workBuddy) request(ctx context.Context, path string, body []byte) (*http.Response, error) {
	method := http.MethodGet
	if len(body) > 0 {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, w.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("workbuddy: invalid panel request")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+w.panelKey)
	res, err := w.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// net/url.Error includes the full poll URL, including its OAuth state.
		return nil, errors.New("workbuddy: panel unavailable")
	}
	return res, nil
}

func (w *workBuddy) readJSON(ctx context.Context, path string, body []byte, result any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	res, err := w.request(ctx, path, body)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, fmt.Errorf("workbuddy: panel returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, wbMaxReply+1))
	if err != nil || len(data) > wbMaxReply || json.Unmarshal(data, result) != nil {
		return res.StatusCode, errors.New("workbuddy: invalid panel response")
	}
	return res.StatusCode, nil
}

func wbLoginURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range []string{"codebuddy.cn", "codebuddy.ai", "workbuddy.cn", "workbuddy.ai", "copilot.tencent.com"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func (w *workBuddy) Start(ctx context.Context) (Flow, error) {
	// Reserve a slot before contacting the panel. No network call holds the
	// map lock. A successful poll gets its own 10-minute window to complete.
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Flow{}, err
	}
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	f := &wbFlow{expires: time.Now().Add(wbFlowTTL), status: Status{State: "pending"}}
	w.mu.Lock()
	for k, old := range w.flows {
		if old.mu.TryLock() {
			if time.Now().After(old.expires) {
				delete(w.flows, k)
			}
			old.mu.Unlock()
		}
	}
	if len(w.flows) >= wbMaxFlows {
		w.mu.Unlock()
		return Flow{}, errors.New("workbuddy: too many pending logins")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	w.flows[id] = f
	w.mu.Unlock()
	body, _ := json.Marshal(map[string]string{"realm": w.realm})
	var reply struct {
		OK                bool
		URL, State, Realm string
	}
	_, err := w.readJSON(ctx, "/panel/api/login/start", body, &reply)
	if err != nil || !reply.OK || reply.State == "" || reply.Realm != w.realm || !wbLoginURL(reply.URL) {
		w.mu.Lock()
		delete(w.flows, id)
		w.mu.Unlock()
		if err != nil {
			return Flow{}, err
		}
		return Flow{}, errors.New("workbuddy: invalid authorization response")
	}
	f.state = reply.State
	f.expires = time.Now().Add(wbFlowTTL)
	return Flow{ID: id, URL: reply.URL, ExpiresIn: int(wbFlowTTL / time.Second)}, nil
}

func (w *workBuddy) lookup(id string) *wbFlow {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flows[id]
}

func (w *workBuddy) Poll(ctx context.Context, id string) (Status, error) {
	f := w.lookup(id)
	if f == nil {
		return Status{State: "failed"}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !time.Now().Before(f.expires) {
		return Status{State: "failed"}, nil
	}
	if f.status.State != "pending" {
		return f.status, nil
	}
	var reply struct {
		Done       *bool
		UID, Realm string
	}
	code, err := w.readJSON(ctx, "/panel/api/login/poll?state="+url.QueryEscape(f.state), nil, &reply)
	if err != nil && code != http.StatusNotFound {
		return Status{}, err
	}
	if code == http.StatusNotFound || reply.Done == nil || !time.Now().Before(f.expires) {
		f.status = Status{State: "failed"}
	} else if !*reply.Done {
		return f.status, nil
	} else if reply.Realm != w.realm || strings.TrimSpace(reply.UID) == "" {
		f.status = Status{State: "failed"}
	} else {
		f.status = Status{State: "ready", Label: "WorkBuddy (" + w.realm + " pool)"}
		f.expires = time.Now().Add(wbFlowTTL)
		f.status.ExpiresAt = f.expires.Unix()
	}
	f.state = ""
	return f.status, nil
}

func (w *workBuddy) Complete(ctx context.Context, id string) (Binding, error) {
	f := w.lookup(id)
	if f == nil {
		return Binding{}, errors.New("workbuddy: login required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status.State != "ready" || !time.Now().Before(f.expires) {
		return Binding{}, errors.New("workbuddy: login not ready or expired")
	}
	if f.binding.Key == "" {
		var catalog struct{ Data []struct{ ID string } }
		if _, err := w.readJSON(ctx, "/v1/models", nil, &catalog); err != nil {
			return Binding{}, err
		}
		seen := make(map[string]bool)
		var ids []string
		for _, m := range catalog.Data {
			if id := strings.TrimSpace(m.ID); id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 || !time.Now().Before(f.expires) {
			return Binding{}, errors.New("workbuddy: empty catalog or expired login")
		}
		f.binding = Binding{Key: w.gatewayKey(), Models: ids}
	}
	return Binding{Key: f.binding.Key, Models: append([]string(nil), f.binding.Models...)}, nil
}

func (w *workBuddy) Forward(ctx context.Context, key, path string, body []byte) (*http.Response, error) {
	if !hmac.Equal([]byte(w.gatewayKey()), []byte(key)) {
		return nil, errors.New("workbuddy: invalid gateway key")
	}
	models := path == "/v1/models" && len(body) == 0
	chat := path == "/v1/chat/completions" && len(body) > 0
	if !models && !chat {
		return nil, errors.New("workbuddy: unsupported route")
	}
	res, err := w.request(ctx, path, body)
	if err != nil {
		return nil, err
	}
	return workBuddyResponse(res, chat), nil
}

func workBuddyResponse(res *http.Response, chat bool) *http.Response {
	// Return a fresh response so a caller cannot access the original request,
	// headers, redirects, trailers or underlying contextual OAuth details.
	out := &http.Response{StatusCode: res.StatusCode, Header: make(http.Header), ContentLength: -1}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	validMedia := media == "application/json" || chat && media == "text/event-stream"
	if res.StatusCode != http.StatusOK || !validMedia {
		_ = res.Body.Close()
		if out.StatusCode < 400 || out.StatusCode > 599 {
			out.StatusCode = http.StatusBadGateway
		}
		out.Header.Set("Content-Type", "application/json")
		out.Body = io.NopCloser(strings.NewReader(`{"error":{"message":"WorkBuddy request failed","type":"upstream_error"}}`))
	} else {
		out.Header.Set("Content-Type", media)
		out.Body = res.Body
	}
	out.Status = fmt.Sprintf("%d %s", out.StatusCode, http.StatusText(out.StatusCode))
	return out
}
