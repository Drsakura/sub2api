package managedbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Browser sign-in is separate from the legacy, pool-based panel. Only this
// flow's state is polled. Never open a desktop profile or import its session.
type buddyBrowser struct {
	endpoint, platform, dir string
	client                  *http.Client
	mu                      sync.Mutex
	flows                   map[string]*buddyLogin
}
type buddyLogin struct {
	mu       sync.Mutex
	deadline time.Time
	state    string
	status   Status
	grant    buddyGrant
	key      string
}
type buddyGrant struct {
	Access, Refresh, UID, Domain string
	Expiry                       int64
	Models                       []string
}
type buddyTokens struct {
	AccessToken, RefreshToken, Domain string
	ExpiresIn, ExpiresAt              int64
}

var errBuddy = errors.New("WorkBuddy authorization or request unavailable")

func newBuddyBrowser(region, dir string) *buddyBrowser {
	b := &buddyBrowser{endpoint: "https://copilot.tencent.com", platform: "workbuddy", dir: dir, flows: map[string]*buddyLogin{},
		client: &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if region == "global" {
		b.endpoint = "https://www.workbuddy.ai"
		b.platform = "workbuddy-ai"
	}
	return b
}

func (b *buddyBrowser) request(ctx context.Context, path string, body []byte, g *buddyGrant) (*http.Response, error) {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, b.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return nil, errBuddy
	}
	h := req.Header
	h.Set("User-Agent", "Sub2API/WorkBuddy")
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	if path == "/v2/chat/completions" {
		h.Set("Accept", "text/event-stream")
	}
	if g != nil {
		h.Set("X-Domain", g.Domain)
		if path == "/v2/plugin/auth/token/refresh" {
			h.Set("X-Refresh-Token", g.Refresh)
			h.Set("X-Auth-Refresh-Source", "plugin")
		} else {
			h.Set("Authorization", "Bearer "+g.Access)
			if g.UID != "" {
				h.Set("X-User-Id", g.UID)
			}
		}
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, errBuddy
	}
	return res, nil
}

func (b *buddyBrowser) query(ctx context.Context, path string, body []byte, g *buddyGrant, dst any, pending int) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, err := b.request(ctx, path, body, g)
	if err != nil {
		return false, err
	}
	defer func() { _ = res.Body.Close() }()
	var reply struct {
		Code int
		Data json.RawMessage
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, wbMaxReply+1))
	if err != nil || len(raw) > wbMaxReply || json.Unmarshal(raw, &reply) != nil {
		return false, errBuddy
	}
	if pending != 0 && (reply.Code == pending || (res.StatusCode == 200 && reply.Code == 0 && (len(reply.Data) == 0 || string(reply.Data) == "null" || string(reply.Data) == "{}"))) {
		return false, nil
	}
	if res.StatusCode != 200 || reply.Code != 0 || json.Unmarshal(reply.Data, dst) != nil {
		return false, errBuddy
	}
	return true, nil
}

func (b *buddyBrowser) Start(ctx context.Context) (Flow, error) {
	id := randomID()
	f := &buddyLogin{deadline: time.Now().Add(5 * time.Minute), status: Status{State: "pending"}}
	b.mu.Lock()
	if len(b.flows) >= wbMaxFlows {
		b.mu.Unlock()
		return Flow{}, errBuddy
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b.flows[id] = f
	b.mu.Unlock()
	drop := func() { b.mu.Lock(); delete(b.flows, id); b.mu.Unlock() }
	var reply struct{ State, AuthURL string }
	if _, err := b.query(ctx, "/v2/plugin/auth/state?platform="+b.platform, []byte("{}"), nil, &reply, 0); err != nil || reply.State == "" || len(reply.State) > 1024 || !wbLoginURL(reply.AuthURL) {
		drop()
		return Flow{}, errBuddy
	}
	f.state = reply.State
	time.AfterFunc(5*time.Minute+wbFlowTTL, drop)
	return Flow{ID: id, URL: reply.AuthURL, ExpiresIn: 300}, nil
}

func (b *buddyBrowser) lookup(id string) *buddyLogin {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.flows[id]
}
func (b *buddyBrowser) apply(g *buddyGrant, t buddyTokens) error {
	expiry := t.ExpiresAt
	if expiry > 1e12 {
		expiry /= 1000
	}
	if expiry == 0 && t.ExpiresIn > 0 {
		expiry = time.Now().Unix() + t.ExpiresIn
	}
	if expiry <= time.Now().Unix() || t.AccessToken == "" {
		return errBuddy
	}
	g.Access = t.AccessToken
	g.Expiry = expiry
	if t.RefreshToken != "" {
		g.Refresh = t.RefreshToken
	}
	if t.Domain != "" {
		g.Domain = t.Domain
	}
	if g.Domain == "" {
		g.Domain = strings.TrimPrefix(b.endpoint, "https://")
	}
	return nil
}
func (b *buddyBrowser) catalog(ctx context.Context, g *buddyGrant) error {
	var cfg struct {
		Agents []struct {
			Name   string
			Models []string
		}
	}
	if _, err := b.query(ctx, "/v3/config", nil, g, &cfg, 0); err != nil {
		return err
	}
	for _, a := range cfg.Agents {
		if a.Name != "cli" {
			continue
		}
		for _, id := range a.Models {
			if id == "" || len(id) > 256 || strings.ContainsAny(id, "* \r\n\t") || slices.Contains(g.Models, id) {
				continue
			}
			// China's Claude models require the separate Messages protocol.
			if b.platform == "workbuddy" && strings.HasPrefix(strings.ToLower(id), "claude-") {
				continue
			}
			g.Models = append(g.Models, id)
		}
	}
	if len(g.Models) == 0 {
		return errBuddy
	}
	return nil
}
func (b *buddyBrowser) Poll(ctx context.Context, id string) (Status, error) {
	f := b.lookup(id)
	if f == nil {
		return Status{State: "failed"}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !time.Now().Before(f.deadline) {
		return Status{State: "failed"}, nil
	}
	if f.status.State != "pending" {
		return f.status, nil
	}
	q := "?state=" + url.QueryEscape(f.state)
	g := &f.grant
	if g.Access == "" {
		var t buddyTokens
		ok, err := b.query(ctx, "/v2/plugin/auth/token"+q, nil, nil, &t, 11217)
		if !ok {
			return f.status, err
		}
		if b.apply(g, t) != nil {
			return Status{}, errBuddy
		}
	}
	if g.UID == "" {
		var who struct{ UID json.RawMessage }
		ok, err := b.query(ctx, "/v2/plugin/login/account"+q, nil, g, &who, 12151)
		if !ok {
			return f.status, err
		}
		var uid string
		if json.Unmarshal(who.UID, &uid) != nil {
			var number json.Number
			if json.Unmarshal(who.UID, &number) != nil {
				return Status{}, errBuddy
			}
			uid = number.String()
		}
		if uid == "" || strings.ContainsAny(uid, "\r\n\t ") || len(uid) > 128 {
			return Status{}, errBuddy
		}
		g.UID = uid
	}
	if b.catalog(ctx, g) != nil || !time.Now().Before(f.deadline) {
		return Status{}, errBuddy
	}
	f.state = ""
	f.deadline = time.Now().Add(wbFlowTTL)
	f.status = Status{State: "ready", ExpiresAt: f.deadline.Unix(), Label: "WorkBuddy · " + g.UID, Models: g.Models}
	return f.status, nil
}

func (b *buddyBrowser) store() grantStore[buddyGrant] {
	return grantStore[buddyGrant]{dir: b.dir, aad: []byte("workbuddy:v1:" + b.platform),
		valid:   func(g *buddyGrant) bool { return g.UID != "" && g.Access != "" && len(g.Models) > 0 },
		expires: func(g *buddyGrant) int64 { return g.Expiry },
		refresh: func(ctx context.Context, g *buddyGrant) (*buddyGrant, error) {
			if g.Refresh == "" {
				return nil, errBuddy
			}
			var t buddyTokens
			if _, err := b.query(ctx, "/v2/plugin/auth/token/refresh", []byte("{}"), g, &t, 0); err != nil {
				return nil, errBuddy
			}
			return g, b.apply(g, t)
		}}
}
func (b *buddyBrowser) Complete(_ context.Context, id string) (Binding, error) {
	f := b.lookup(id)
	if f == nil {
		return Binding{}, errBuddy
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status.State != "ready" || !time.Now().Before(f.deadline) {
		return Binding{}, errBuddy
	}
	if f.key == "" {
		key := randomID()
		if err := b.store().save(key, &f.grant); err != nil {
			return Binding{}, errBuddy
		}
		f.key = key
		f.grant = buddyGrant{}
	}
	return Binding{Key: "wbd_" + f.key, Models: f.status.Models}, nil
}
func (b *buddyBrowser) Forward(ctx context.Context, key, path string, body []byte) (*http.Response, error) {
	k, ok := strings.CutPrefix(key, "wbd_")
	if !ok {
		return nil, errBuddy
	}
	g, err := b.store().load(ctx, k)
	if err != nil {
		return nil, errBuddy
	}
	if path == "/v1/models" {
		list := make([]map[string]string, 0, len(g.Models))
		for _, id := range g.Models {
			list = append(list, map[string]string{"id": id, "object": "model", "owned_by": "workbuddy"})
		}
		return buddyJSON(map[string]any{"object": "list", "data": list})
	}
	var req map[string]json.RawMessage
	var model string
	var stream bool
	if path != "/v1/chat/completions" || json.Unmarshal(body, &req) != nil || json.Unmarshal(req["model"], &model) != nil || !slices.Contains(g.Models, model) {
		return nil, errBuddy
	}
	if v, ok := req["stream"]; ok && json.Unmarshal(v, &stream) != nil {
		return nil, errBuddy
	}
	req["stream"] = json.RawMessage("true")
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, errBuddy
	}
	res, err := b.request(ctx, "/v2/chat/completions", payload, g)
	if err != nil {
		return nil, err
	}
	out := workBuddyResponse(res, true)
	if stream || out.StatusCode != 200 || !strings.HasPrefix(out.Header.Get("Content-Type"), "text/event-stream") {
		return out, nil
	}
	defer func() { _ = out.Body.Close() }()
	return collectBuddy(out.Body)
}
