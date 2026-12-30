package managedbridge

import (
	"bytes"
	"context"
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
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const AccioCallbackPath = "/api/v1/managed-providers/accio/callback"
const accioOrigin = "https://phoenix-gw.alibaba.com"

var errAccio = errors.New("accio: team authorization or provider response unavailable")
var slugDelimiter = regexp.MustCompile(`[^a-z0-9]+`)

// A public client must be authorized for this deployment and exact callback.
// No fallback to a desktop application's identity, cookies or local sign-in.
type Accio struct {
	clientID, callback, team, loginURL, dir string
	client                                  *http.Client
	mu                                      sync.Mutex
	flows                                   map[string]*accioFlow
}

type accioGrant struct {
	choices []string
	Access  string            `json:"accessToken"`
	Refresh string            `json:"refreshToken"`
	Expiry  int64             `json:"expiresAt"`
	Team    string            `json:"team"`
	Models  map[string]string `json:"models"`
}

type accioFlow struct {
	deadline        time.Time
	state, verifier string
	status          Status
	grant           *accioGrant
	binding         Binding
}

var accioTeamPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,80}$")

func ValidAccioTeam(team string) bool { return accioTeamPattern.MatchString(team) }

func ValidAccioClientID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsAny(id, " \t\n\r\x00")
}

func ValidAccioCallback(callback string) bool {
	u, err := url.Parse(callback)
	return err == nil && len(callback) <= 2048 && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && callback == "https://"+u.Host+AccioCallbackPath
}

func NewAccio(clientID, callback, team, region, dir string) (*Accio, error) {
	return newAccio(clientID, callback, team, region, dir, false)
}
func newAccio(clientID, callback, team, region, dir string, discover bool) (*Accio, error) {
	if !ValidAccioCallback(callback) || !ValidAccioClientID(clientID) || dir == "" || (!ValidAccioTeam(team) && (team != "" || !discover)) {
		return nil, errAccio
	}
	login := map[string]string{"cn": "https://www.accio-ai.com/login", "global": "https://zh.accio.com/login"}[region]
	if login == "" {
		return nil, errAccio
	}
	return &Accio{clientID: clientID, callback: callback, team: team, loginURL: login, dir: dir, flows: map[string]*accioFlow{}, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{ResponseHeaderTimeout: 5 * time.Minute, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 60 * time.Second},
	}}, nil
}

func randomID() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (a *Accio) Start(context.Context) (Flow, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, f := range a.flows {
		if time.Now().After(f.deadline) {
			delete(a.flows, id)
		}
	}
	if len(a.flows) >= 32 {
		return Flow{}, errAccio
	}
	id := randomID()
	f := &accioFlow{deadline: time.Now().Add(10 * time.Minute), state: randomID(), verifier: randomID(), status: Status{State: "pending"}}
	a.flows[id] = f
	time.AfterFunc(10*time.Minute, func() { a.mu.Lock(); delete(a.flows, id); a.mu.Unlock() })
	challenge := sha256.Sum256([]byte(f.verifier))
	params := url.Values{"client_id": {a.clientID}, "return_url": {a.callback}, "state": {f.state}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "language": {"zh"}}
	return Flow{ID: id, URL: a.loginURL + "?" + params.Encode(), ExpiresIn: 600}, nil
}

func (a *Accio) post(ctx context.Context, path, team string, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, errAccio
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, accioOrigin+path, bytes.NewReader(data))
	if err != nil {
		return nil, errAccio
	}
	req.Header.Set("Content-Type", "application/json")
	if team != "" {
		req.Header.Set("X-Team-Id", team)
	}
	if path == "/api/adk/llm/generateContent" {
		req.Header.Set("Accept", "text/event-stream")
	}
	res, err := a.client.Do(req)
	if err != nil {
		return nil, errAccio
	}
	return res, nil
}

func (a *Accio) query(ctx context.Context, path, team string, body, dest any) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := a.post(ctx, path, team, body)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	var env struct {
		Success bool
		Data    json.RawMessage
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&env) != nil || !env.Success || json.Unmarshal(env.Data, dest) != nil {
		return errAccio
	}
	return nil
}

func (a *Accio) token(ctx context.Context, path string, body any) (*accioGrant, error) {
	var g accioGrant
	if a.query(ctx, path, "", body, &g) != nil || g.Access == "" || g.Refresh == "" {
		return nil, errAccio
	}
	if g.Expiry > 1e12 {
		g.Expiry /= 1000
	}
	if g.Expiry <= time.Now().Unix() {
		return nil, errAccio
	}
	g.Team = a.team
	g.Models = nil
	return &g, nil
}

func (a *Accio) authorize(ctx context.Context, code, verifier string) (*accioGrant, error) {
	g, err := a.token(ctx, "/api/oauth/token", map[string]string{"code": code, "codeVerifier": verifier, "redirectUri": a.callback, "clientId": a.clientID})
	if err != nil {
		return nil, err
	}
	type team struct {
		TeamID json.RawMessage
		Status string
	}
	var teams []team
	if a.query(ctx, "/api/team/queryUserTeams", "", map[string]string{"accessToken": g.Access}, &teams) != nil {
		return nil, errAccio
	}
	for _, t := range teams {
		id := strings.Trim(string(t.TeamID), `"`)
		if t.Status == "ACTIVE" && id != "null" && ValidAccioTeam(id) && (a.team == "" || a.team == id) && !slices.Contains(g.choices, id) {
			g.choices = append(g.choices, id)
		}
	}
	if len(g.choices) == 0 {
		return nil, errAccio
	}
	if len(g.choices) > 1 {
		return g, nil
	}
	g.Team = g.choices[0]
	return a.catalog(ctx, g)
}

func (a *Accio) catalog(ctx context.Context, g *accioGrant) (*accioGrant, error) {
	var catalog []struct {
		ModelList []struct {
			ModelCode, ModelDisplayName string
			Visible                     bool
		}
	}
	if a.query(ctx, "/api/llm/config/v2", g.Team, map[string]string{"token": g.Access}, &catalog) != nil {
		return nil, errAccio
	}
	g.Models = map[string]string{}
	seen := map[string]bool{}
	for _, group := range catalog {
		for _, m := range group.ModelList {
			if !m.Visible || m.ModelCode == "" || seen[m.ModelCode] || strings.HasPrefix(strings.ToLower(m.ModelCode), "auto:") {
				continue
			}
			name := strings.ToLower(strings.TrimSpace(m.ModelDisplayName))
			if slices.Contains([]string{"auto", "standard", "professional", "ultimate", "自动", "标准", "专业", "极致"}, name) || strings.EqualFold(m.ModelCode, "auto") {
				continue
			}
			if name == "" {
				name = m.ModelCode
			}
			base := strings.Trim(slugDelimiter.ReplaceAllString(strings.ToLower(name), "-"), "-")
			if base == "" || len(base) > 245 {
				continue
			}
			slug := base
			for i := 2; g.Models[slug] != ""; i++ {
				slug = fmt.Sprintf("%s-%d", base, i)
			}
			g.Models[slug] = m.ModelCode
			seen[m.ModelCode] = true
		}
	}
	if len(g.Models) == 0 {
		return nil, errAccio
	}
	return g, nil
}

// Callback consumes state before exchange; the browser never receives the grant.
func (a *Accio) Callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	var f *accioFlow
	var verifier string
	a.mu.Lock()
	for _, candidate := range a.flows {
		if state != "" && state == candidate.state && time.Now().Before(candidate.deadline) {
			f = candidate
			verifier = f.verifier
			f.state = ""
			f.verifier = ""
			break
		}
	}
	a.mu.Unlock()
	if f == nil {
		http.Error(w, "授权无效或已过期，请回到 Sub2API 重试。", 400)
		return
	}
	var g *accioGrant
	if code != "" && len(code) <= 4096 {
		g, _ = a.authorize(r.Context(), code, verifier)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if g == nil || !time.Now().Before(f.deadline) {
		f.status = Status{State: "failed"}
		http.Error(w, "未能确认授权、团队或模型权限。请回到 Sub2API 重试。", 400)
		return
	}
	f.grant = g
	if g.Team == "" {
		f.status = Status{State: "select_team", Teams: g.choices}
		_, _ = io.WriteString(w, "请返回 Sub2API 选择已授权的团队。")
		return
	}
	f.status = readyStatus(g)
	_, _ = io.WriteString(w, "团队授权成功，请返回 Sub2API 确认添加账号。")
}

func readyStatus(g *accioGrant) Status {
	s := Status{State: "ready", Label: "Accio Team · " + g.Team}
	for id := range g.Models {
		s.Models = append(s.Models, id)
	}
	slices.Sort(s.Models)
	return s
}
func (a *Accio) selectTeam(ctx context.Context, id, team string) error {
	a.mu.Lock()
	f := a.flows[id]
	if f == nil || f.status.State != "select_team" || !time.Now().Before(f.deadline) || !slices.Contains(f.status.Teams, team) {
		a.mu.Unlock()
		return errAccio
	}
	g := *f.grant
	a.mu.Unlock()
	g.Team = team
	if _, err := a.catalog(ctx, &g); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if f.status.State != "select_team" || !time.Now().Before(f.deadline) {
		return errAccio
	}
	f.grant = &g
	f.status = readyStatus(&g)
	return nil
}

func (a *Accio) Poll(_ context.Context, id string) (Status, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.flows[id]
	if f == nil || !time.Now().Before(f.deadline) {
		return Status{State: "failed"}, nil
	}
	return f.status, nil
}

func (a *Accio) Complete(_ context.Context, id string) (Binding, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.flows[id]
	if f == nil || f.status.State != "ready" || !time.Now().Before(f.deadline) {
		return Binding{}, errAccio
	}
	if f.binding.Key == "" {
		key := randomID()
		if err := a.save(key, f.grant); err != nil {
			return Binding{}, err
		}
		f.binding.Key = key
		for model := range f.grant.Models {
			f.binding.Models = append(f.binding.Models, model)
		}
		slices.Sort(f.binding.Models)
		f.grant = nil
	}
	return f.binding, nil
}

func (a *Accio) Forward(ctx context.Context, key, path string, body []byte) (*http.Response, error) {
	g, err := a.load(ctx, key)
	if err != nil {
		return nil, errAccio
	}
	if path == "/v1/models" {
		list := make([]map[string]string, 0, len(g.Models))
		for id := range g.Models {
			list = append(list, map[string]string{"id": id, "object": "model", "owned_by": "accio-team"})
		}
		data, _ := json.Marshal(map[string]any{"object": "list", "data": list})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
	}
	var input struct {
		Model  string
		Stream bool
	}
	if path != "/v1/chat/completions" || json.Unmarshal(body, &input) != nil || g.Models[input.Model] == "" {
		return nil, errAccio
	}
	payload, err := accioRequest(body, g.Models[input.Model], g.Team)
	if err != nil {
		return nil, errAccio
	}
	payload["token"] = g.Access
	payload["team_id"] = g.Team
	res, err := a.post(ctx, "/api/adk/llm/generateContent", g.Team, payload)
	if err != nil {
		return nil, err
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != 200 || media != "text/event-stream" {
		_ = res.Body.Close()
		status := res.StatusCode
		if status < 400 || status > 599 {
			status = 502
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Accio request failed","type":"upstream_error"}}`))}, nil
	}
	return accioResponse(ctx, res.Body, input.Model, input.Stream)
}
