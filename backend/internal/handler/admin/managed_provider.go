package admin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/managedbridge"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/gin-gonic/gin"
)

// The browser sees only a random, short-lived local handle. The adapter owns
// OAuth state, callback verification, and the upstream provider credentials.
type managedFlow struct {
	provider, session, remoteID string
	adminID                     int64
	deadline                    time.Time
	busy                        bool
}

type managedFlows struct {
	locals  map[string]*managedbridge.Local
	mu      sync.Mutex
	entries map[string]*managedFlow
}

type managedAdapter struct {
	local                      *managedbridge.Local
	provider, origin, adminKey string
	authHosts                  []string
}

var managedRemoteID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
var managedSecret = regexp.MustCompile(`^[!-~]{16,512}$`)

// Control-plane calls always go directly to the configured private bridge.
// Resolve once per connection and dial the checked IP, not the hostname.
func dialManagedAdapter(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.IsPrivate() && !ip.IsLoopback() {
			continue
		}
		conn, err := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("private adapter unavailable")
}

var managedClient = &http.Client{
	Transport:     &http.Transport{DialContext: dialManagedAdapter, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 5 * time.Second},
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func validManagedBase(base *url.URL, name string) bool {
	if base == nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.ForceQuery {
		return false
	}
	path := base.EscapedPath()
	if path == "" || path == "/" {
		return true
	}
	return net.ParseIP(base.Hostname()).IsLoopback() && path == "/api/v1/internal/managed/"+name
}

// UseLocalProvider is called once during router construction.
func (h *AccountHandler) UseLocalProvider(name string, l *managedbridge.Local) {
	if h.managedFlows.locals == nil {
		h.managedFlows.locals = map[string]*managedbridge.Local{}
	}
	h.managedFlows.locals[name] = l
}

// Only trust the HTTPS management origin for this request, not a forwarded
// host or a browser-supplied redirect URI. A configured callback stays pinned.
func (h *AccountHandler) managedSetupOrigin(c *gin.Context) string {
	origin := c.GetHeader("Origin")
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host {
		return ""
	}
	if h.cfg != nil && (h.cfg.Server.FrontendURL != "" || len(h.cfg.Server.FrontendURLAllowlist) > 0) {
		allowed := append(slices.Clone(h.cfg.Server.FrontendURLAllowlist), h.cfg.Server.FrontendURL)
		if service.ResolveFrontendBaseURL(origin, "", allowed) == "" {
			return ""
		}
	} else if !strings.EqualFold(u.Host, c.Request.Host) {
		return ""
	}
	return origin
}

func accioSetupDefaults() managedbridge.Setup {
	get := func(field string) string { return strings.TrimSpace(os.Getenv("SUB2API_MANAGED_ACCIO_" + field)) }
	return managedbridge.Setup{ClientID: get("CLIENT_ID"), Callback: get("CALLBACK"), Region: get("REGION"), TeamID: get("TEAM_ID")}
}

func (h *AccountHandler) ConfigureManagedProvider(c *gin.Context) {
	user, ok := middleware.GetAuthSubjectFromContext(c)
	l := h.managedFlows.locals[c.Param("provider")]
	if !ok || user.UserID <= 0 || c.GetString("auth_method") != "jwt" || l == nil {
		response.Forbidden(c, "Only administrators may configure an unbound built-in provider")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
	var s managedbridge.Setup
	origin := h.managedSetupOrigin(c)
	if origin == "" {
		response.BadRequest(c, "请使用本站 HTTPS 管理后台，检查反向代理 Host 和前端域名配置。")
		return
	}
	if c.ShouldBindJSON(&s) != nil || s.TeamID != "" {
		response.BadRequest(c, "接入设置格式无效。")
		return
	}
	if c.Param("provider") == "accio" {
		defaults := accioSetupDefaults()
		callback := origin + managedbridge.AccioCallbackPath
		if (s.Callback != "" && s.Callback != callback) || (defaults.Callback != "" && defaults.Callback != callback) {
			response.BadRequest(c, "Accio 回调地址与本站不一致，请核对已登记的 HTTPS 地址。")
			return
		}
		s.Callback, s.TeamID = callback, defaults.TeamID
		if defaults.ClientID != "" {
			if s.ClientID != "" && s.ClientID != defaults.ClientID {
				response.BadRequest(c, "客户端 ID 已由服务器指定。")
				return
			}
			s.ClientID = defaults.ClientID
		}
		if s.Region == "" {
			s.Region = defaults.Region
			if s.Region == "" {
				s.Region = "cn"
			}
		}
	}
	if l.Configure(s) != nil {
		response.BadRequest(c, "设置无效或已绑定。请检查 HTTPS 回调、客户端 ID 或私网面板配置。")
		return
	}
	response.Success(c, gin.H{"configured": true})
}

func (h *AccountHandler) ManagedProviderTeam(c *gin.Context) {
	a := h.managedAdapterFor(c)
	if a == nil {
		return
	}
	var in struct {
		ID   string `json:"flow_id"`
		Team string `json:"team_id"`
	}
	if a.local == nil || a.provider != "accio" || c.ShouldBindJSON(&in) != nil || !managedbridge.ValidAccioTeam(in.Team) {
		response.BadRequest(c, "Invalid team")
		return
	}
	f, err := h.managedFlows.lookup(c, in.ID, true)
	if response.ErrorFrom(c, err) {
		return
	}
	defer func() { h.managedFlows.mu.Lock(); f.busy = false; h.managedFlows.mu.Unlock() }()
	if a.local.SelectTeam(c.Request.Context(), f.remoteID, in.Team) != nil {
		response.BadRequest(c, "无法获取该团队的模型，请检查团队权限或选择其他团队。")
		return
	}
	response.Success(c, gin.H{"selected": true})
}

func (h *AccountHandler) managedAdapterFor(c *gin.Context) *managedAdapter {
	return h.checkManagedAdapter(c, false)
}

// ManagedProviderConfiguration checks local settings only. It never starts a
// login or returns credentials, upstream addresses or account identifiers.
func (h *AccountHandler) ManagedProviderConfiguration(c *gin.Context) {
	if adapter := h.checkManagedAdapter(c, true); adapter != nil {
		info := gin.H{"issues": []string{}, "editable": adapter.local != nil && adapter.local.Pending(), "direct": adapter.local != nil && adapter.local.Direct()}
		if adapter.local != nil && adapter.provider == "accio" && adapter.local.Pending() {
			addAccioDefaults(info)
		}
		response.Success(c, info)
	}
}

func addAccioDefaults(info gin.H) {
	d := accioSetupDefaults()
	info["client_id_configured"] = d.ClientID != ""
	if d.Region == "global" {
		info["region"] = "global"
	}
	var issues []string
	if d.ClientID != "" && !managedbridge.ValidAccioClientID(d.ClientID) {
		issues = append(issues, "SUB2API_MANAGED_ACCIO_CLIENT_ID")
	}
	if d.TeamID != "" && !managedbridge.ValidAccioTeam(d.TeamID) {
		issues = append(issues, "SUB2API_MANAGED_ACCIO_TEAM_ID")
	}
	if d.Callback != "" && !managedbridge.ValidAccioCallback(d.Callback) {
		issues = append(issues, "SUB2API_MANAGED_ACCIO_CALLBACK")
	}
	if d.Region != "" && d.Region != "cn" && d.Region != "global" {
		issues = append(issues, "SUB2API_MANAGED_ACCIO_REGION")
	}
	if len(issues) > 0 {
		info["issues"] = issues
	}
}

func (h *AccountHandler) checkManagedAdapter(c *gin.Context, inspect bool) *managedAdapter {
	c.Header("Cache-Control", "no-store")
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 || c.GetString("auth_method") != "jwt" {
		response.Forbidden(c, "Sign in as an administrator to authorize a provider")
		return nil
	}
	name := c.Param("provider")
	if name != "accio" && name != "workbuddy" {
		response.NotFound(c, "Unknown managed provider")
		return nil
	}
	prefix := "SUB2API_MANAGED_" + strings.ToUpper(name) + "_"
	get := func(key string) string { return strings.TrimSpace(os.Getenv(prefix + key)) }
	base, err := url.Parse(get("URL"))
	key, hosts := get("ADMIN_KEY"), get("AUTH_HOSTS")
	local := h.managedFlows.locals[name]
	if local != nil {
		origin, k, host, ready, broken := local.Connection()
		if broken {
			response.Error(c, 503, "无法读取已保存的接入配置，请核对数据卷和 JWT_SECRET。")
			return nil
		}
		if !ready {
			if inspect {
				info := gin.H{"issues": []string{}, "setup": true}
				if name == "accio" {
					addAccioDefaults(info)
				}
				response.Success(c, info)
			} else {
				response.BadRequest(c, "请先在添加账号页面完成首次设置。")
			}
			return nil
		}
		base, err = url.Parse(origin)
		key, hosts = k, host
		if name == "workbuddy" {
			hosts = "provider-validated"
		}
	}
	if inspect && local == nil {
		issues := []string{}
		check := func(field string, valid bool) {
			if !valid {
				issues = append(issues, prefix+field)
			}
		}
		check("URL", err == nil && validManagedBase(base, name))
		check("ADMIN_KEY", managedSecret.MatchString(key))
		check("AUTH_HOSTS", strings.Trim(hosts, ", ") != "")
		if get("URL") == "" || (base != nil && base.Path == "/api/v1/internal/managed/"+name) {
			if name == "accio" {
				check("CLIENT_ID", managedbridge.ValidAccioClientID(get("CLIENT_ID")))
				check("TEAM_ID", managedbridge.ValidAccioTeam(get("TEAM_ID")))
				check("CALLBACK", managedbridge.ValidAccioCallback(get("CALLBACK")))
				check("REGION", get("REGION") == "cn" || get("REGION") == "global")
			} else {
				check("ALLOW_PANEL_LOGIN", get("ALLOW_PANEL_LOGIN") == "true")
				check("PANEL_KEY", len(get("PANEL_KEY")) >= 16 && get("PANEL_KEY") != key && !strings.ContainsAny(get("PANEL_KEY"), " \r\n\t"))
				check("REALM", get("REALM") == "cn" || get("REALM") == "global")
				check("PANEL_URL", managedbridge.ValidWorkBuddyOrigin(get("PANEL_URL")))
			}
		}
		if len(issues) > 0 {
			response.Success(c, gin.H{"issues": issues})
			return nil
		}
	}
	if err != nil || !validManagedBase(base, name) || !managedSecret.MatchString(key) || hosts == "" {
		response.ErrorWithDetails(c, 503, "Provider adapter not configured: check "+prefix+"URL, ADMIN_KEY and AUTH_HOSTS", "MANAGED_PROVIDER_NOT_CONFIGURED", nil)
		return nil
	}
	origin := strings.TrimSuffix(base.String(), "/")
	if h.cfg == nil {
		response.Error(c, 503, "Upstream security configuration unavailable")
		return nil
	}
	policy := h.cfg.Security.URLAllowlist
	if policy.Enabled {
		_, err = urlvalidator.ValidateHTTPSURL(origin+"/v1", urlvalidator.ValidationOptions{AllowedHosts: policy.UpstreamHosts, RequireAllowlist: true, AllowPrivate: policy.AllowPrivateHosts})
	} else {
		_, err = urlvalidator.ValidateURLFormat(origin+"/v1", policy.AllowInsecureHTTP)
	}
	if err != nil || !policy.AllowPrivateHosts {
		response.ErrorWithDetails(c, 503, "Adapter URL conflicts with the upstream HTTP, private host or allowlist policy", "MANAGED_PROVIDER_URL_REJECTED", nil)
		return nil
	}
	return &managedAdapter{local: local, provider: name, origin: origin, adminKey: key, authHosts: strings.Split(hosts, ",")}
}

func (a *managedAdapter) allowedLogin(raw string) bool {
	if a.local != nil && a.provider == "workbuddy" {
		return !strings.ContainsAny(raw, "\\\r\n\t") && managedbridge.ValidPanelLogin(raw)
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(raw, "\\\r\n\t") && slices.ContainsFunc(a.authHosts, func(host string) bool {
		return strings.EqualFold(strings.TrimSpace(host), u.Host)
	})
}

var errManagedBridge = infraerrors.New(502, "MANAGED_PROVIDER_UNAVAILABLE", "Provider adapter unavailable or returned an invalid response")

func (a *managedAdapter) call(ctx context.Context, endpoint string, payload any, dest any) error {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		method = http.MethodPost
		data, err := json.Marshal(payload)
		if err != nil {
			return errManagedBridge
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.origin+"/managed/"+endpoint, body)
	if err != nil {
		return errManagedBridge
	}
	req.Header.Set("Authorization", "Bearer "+a.adminKey)
	req.Header.Set("Content-Type", "application/json")
	r, err := managedClient.Do(req)
	if err != nil {
		return errManagedBridge
	}
	defer func() { _ = r.Body.Close() }()
	// Do not propagate URLs, error bodies, or adapter diagnostics to the browser.
	if r.StatusCode == 409 {
		return infraerrors.Conflict("MANAGED_PROVIDER_NOT_READY", "Provider authorization not ready or already bound")
	}
	if r.StatusCode == 410 {
		return infraerrors.New(410, "MANAGED_PROVIDER_EXPIRED", "Restart provider authorization")
	}
	if r.StatusCode == 503 {
		return infraerrors.New(503, "MANAGED_PROVIDER_DISABLED", "Provider authorization is not configured on the adapter")
	}
	if r.StatusCode != 200 {
		return errManagedBridge
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, dest) != nil {
		return errManagedBridge
	}
	return nil
}

func (h *AccountHandler) ManagedProviderStart(c *gin.Context) {
	a := h.managedAdapterFor(c)
	if a == nil {
		return
	}
	var result struct {
		ID      string `json:"flow_id"`
		URL     string `json:"authorization_url"`
		Seconds int    `json:"expires_in"`
	}
	if response.ErrorFrom(c, a.call(c.Request.Context(), "start", struct{}{}, &result)) {
		return
	}
	if !managedRemoteID.MatchString(result.ID) || !a.allowedLogin(result.URL) || result.Seconds <= 0 {
		response.ErrorFrom(c, errManagedBridge)
		return
	}
	result.Seconds = min(result.Seconds, 900)
	user, _ := middleware.GetAuthSubjectFromContext(c)
	entry := &managedFlow{provider: a.provider, remoteID: result.ID, adminID: user.UserID, session: c.GetString(middleware.ContextKeySessionID), deadline: time.Now().Add(time.Duration(result.Seconds) * time.Second)}
	var buf [32]byte
	_, _ = rand.Read(buf[:])
	id := base64.RawURLEncoding.EncodeToString(buf[:])
	flows := &h.managedFlows
	flows.mu.Lock()
	if flows.entries == nil {
		flows.entries = make(map[string]*managedFlow)
	}
	for k, f := range flows.entries {
		if time.Now().After(f.deadline) {
			delete(flows.entries, k)
		}
	}
	if len(flows.entries) >= 256 {
		flows.mu.Unlock()
		response.Error(c, 429, "Too many pending provider authorizations")
		return
	}
	flows.entries[id] = entry
	flows.mu.Unlock()
	result.ID = id
	response.Success(c, result)
}

func (flows *managedFlows) lookup(c *gin.Context, id string, lock bool) (*managedFlow, error) {
	user, _ := middleware.GetAuthSubjectFromContext(c)
	flows.mu.Lock()
	defer flows.mu.Unlock()
	f := flows.entries[id]
	if f == nil || f.adminID != user.UserID || f.provider != c.Param("provider") || f.session != c.GetString(middleware.ContextKeySessionID) || !time.Now().Before(f.deadline) {
		return nil, infraerrors.NotFound("MANAGED_FLOW_NOT_FOUND", "Authorization not found or expired; restart authorization")
	}
	if lock {
		if f.busy {
			return nil, infraerrors.Conflict("MANAGED_FLOW_BUSY", "Authorization is already being saved")
		}
		f.busy = true
	}
	return f, nil
}

type managedStatus struct {
	Teams     []string `json:"teams,omitempty"`
	Models    []string `json:"models,omitempty"`
	ExpiresAt int64    `json:"expires_at,omitempty"`
	Seconds   int      `json:"expires_in,omitempty"`
	Status    string   `json:"status"`
	Label     string   `json:"account_label,omitempty"`
}

func (a *managedAdapter) status(ctx context.Context, flow *managedFlow) (managedStatus, error) {
	var state managedStatus
	if err := a.call(ctx, "status/"+flow.remoteID, nil, &state); err != nil {
		return state, err
	}
	if a.local == nil || a.provider != "accio" {
		state.Teams = nil
		state.Models = nil
	}
	switch state.Status {
	case "select_team":
		if len(state.Teams) == 0 {
			return state, errManagedBridge
		}
		state.Label = ""
	case "ready":
		if len(state.Label) > 512 || strings.Contains(state.Label, a.adminKey) {
			state.Label = ""
		}
	case "pending", "failed":
		state.Label = ""
	default:
		return state, errManagedBridge
	}
	return state, nil
}

func (h *AccountHandler) ManagedProviderStatus(c *gin.Context) {
	a := h.managedAdapterFor(c)
	if a == nil {
		return
	}
	f, err := h.managedFlows.lookup(c, c.Param("flow_id"), false)
	if response.ErrorFrom(c, err) {
		return
	}
	result, err := a.status(c.Request.Context(), f)
	result.Seconds = 0
	if err == nil && f.provider == "workbuddy" && result.Status == "ready" && a.local != nil {
		if result.Models, err = a.local.PanelModels(c.Request.Context(), f.remoteID); err != nil {
			err = errManagedBridge
		}
	}
	if err == nil && f.provider == "workbuddy" && result.Status == "ready" && result.ExpiresAt > 0 {
		h.managedFlows.mu.Lock()
		now := time.Now()
		if !f.busy && now.Before(f.deadline) {
			f.deadline = time.Unix(min(result.ExpiresAt, now.Unix()+600), 0)
		}
		result.Seconds = int(time.Until(f.deadline) / time.Second)
		h.managedFlows.mu.Unlock()
		if result.Seconds <= 0 {
			result = managedStatus{Status: "failed"}
		}
	}
	result.ExpiresAt = 0
	if !response.ErrorFrom(c, err) {
		response.Success(c, result)
	}
}

type managedCreateRequest struct {
	FlowID  string `json:"flow_id" binding:"required"`
	Account struct {
		Name                    string   `json:"name" binding:"required"`
		Notes                   *string  `json:"notes"`
		Concurrency             int      `json:"concurrency"`
		Priority                int      `json:"priority"`
		RateMultiplier          *float64 `json:"rate_multiplier" binding:"omitempty,min=0"`
		LoadFactor              *int     `json:"load_factor" binding:"omitempty,max=10000"`
		GroupIDs                []int64  `json:"group_ids"`
		ExpiresAt               *int64   `json:"expires_at"`
		AutoPauseOnExpired      *bool    `json:"auto_pause_on_expired"`
		ConfirmMixedChannelRisk bool     `json:"confirm_mixed_channel_risk"`
	} `json:"account" binding:"required"`
}

func (h *AccountHandler) ManagedProviderComplete(c *gin.Context) {
	a := h.managedAdapterFor(c)
	if a == nil {
		return
	}
	var req managedCreateRequest
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Account.Name) == "" {
		response.BadRequest(c, "Invalid account settings or missing authorization")
		return
	}
	// Only non-secret account settings take part in the idempotency payload.
	// A successful replay must not call the adapter or create another account.
	executeAdminIdempotentJSON(c, "admin.managed-providers."+a.provider+".complete", req, service.DefaultWriteIdempotencyTTL(), func(ctx context.Context) (any, error) {
		flows := &h.managedFlows
		f, err := flows.lookup(c, req.FlowID, true)
		if err != nil {
			return nil, err
		}
		saved := false
		defer func() {
			flows.mu.Lock()
			defer flows.mu.Unlock()
			f.busy = false
			if saved {
				delete(flows.entries, req.FlowID)
			}
		}()
		state, err := a.status(ctx, f)
		if err != nil {
			return nil, err
		}
		if state.Status != "ready" {
			return nil, infraerrors.Conflict("MANAGED_FLOW_NOT_READY", "Complete provider authorization first")
		}
		var grant struct {
			APIKey string   `json:"api_key"`
			Models []string `json:"models"`
		}
		if err := a.call(ctx, "complete", gin.H{"flow_id": f.remoteID}, &grant); err != nil {
			return nil, err
		}
		if a.local != nil && a.local.Commit(ctx, f.remoteID) != nil {
			return nil, infraerrors.BadRequest("PROVIDER_SETUP_FAILED", "无法保存接入设置，请检查数据卷写入权限或重新授权。")
		}
		if !managedSecret.MatchString(grant.APIKey) || grant.APIKey == a.adminKey || !time.Now().Before(f.deadline) {
			return nil, errManagedBridge
		}
		credentials := map[string]any{
			"base_url": a.origin + "/v1", "api_key": grant.APIKey,
			"openai_capabilities": []string{string(service.OpenAIEndpointCapabilityChatCompletions)},
		}
		// Direct logins have random grant keys. Deduplicate on a site-scoped
		// identity so a second login can never replace an existing grant.
		if a.provider == "workbuddy" && a.local != nil && a.local.Direct() {
			if state.Label == "" {
				return nil, errManagedBridge
			}
			mac := hmac.New(sha256.New, []byte(h.cfg.JWT.Secret))
			_, _ = mac.Write([]byte("workbuddy/identity/v1\x00" + state.Label))
			credentials["managed_identity"] = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		}
		if len(grant.Models) > 0 {
			mapping := make(map[string]any, len(grant.Models))
			for _, m := range grant.Models {
				if m == "" || strings.ContainsAny(m, "*\r\n\t ") || len(m) > 256 {
					return nil, errManagedBridge
				}
				mapping[m] = m
			}
			credentials["model_mapping"] = mapping
		}
		p := req.Account
		account, err := h.adminService.CreateAccount(ctx, &service.CreateAccountInput{
			Name: p.Name, Notes: p.Notes, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Credentials: credentials, ManagedProvider: a.provider, Extra: service.ManagedProviderExtra(a.provider),
			Concurrency: p.Concurrency, Priority: p.Priority, RateMultiplier: p.RateMultiplier, LoadFactor: p.LoadFactor,
			GroupIDs: p.GroupIDs, ExpiresAt: p.ExpiresAt, AutoPauseOnExpired: p.AutoPauseOnExpired,
			SkipDefaultGroupBind: true, SkipMixedChannelCheck: p.ConfirmMixedChannelRisk,
		})
		if err != nil {
			var mixed *service.MixedChannelError
			if errors.As(err, &mixed) {
				return nil, infraerrors.Conflict("MIXED_CHANNEL_WARNING", mixed.Error())
			}
			return nil, err
		}
		saved = true
		return h.buildAccountResponseWithRuntime(ctx, account), nil
	})
}
