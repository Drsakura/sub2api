//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const managedTestSecret = "test-control-key-12345678"
const managedTestGatewayKey = "test-gateway-key-12345678"

type managedAdminStub struct {
	service.AdminService
	created []*service.CreateAccountInput
}

func (s *managedAdminStub) CreateAccount(_ context.Context, in *service.CreateAccountInput) (*service.Account, error) {
	s.created = append(s.created, in)
	return &service.Account{ID: 42, Name: in.Name, Type: in.Type, Platform: in.Platform, Credentials: in.Credentials, Extra: in.Extra}, nil
}

func managedTestHandler(t *testing.T, bridge string, svc service.AdminService) (*AccountHandler, *gin.Engine) {
	t.Helper()
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })
	for _, name := range []string{"ACCIO", "WORKBUDDY"} {
		prefix := "SUB2API_MANAGED_" + name + "_"
		t.Setenv(prefix+"URL", bridge)
		t.Setenv(prefix+"ADMIN_KEY", managedTestSecret)
		t.Setenv(prefix+"AUTH_HOSTS", "example.org, login.example.org")
	}
	h := &AccountHandler{adminService: svc, cfg: &config.Config{}}
	h.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	h.cfg.Security.URLAllowlist.AllowPrivateHosts = true
	r := gin.New()
	r.Use(func(c *gin.Context) {
		uid := int64(1)
		if c.GetHeader("X-Session") == "other-admin" {
			uid = 2
		}
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: uid})
		c.Set(middleware.ContextKeySessionID, c.GetHeader("X-Session"))
		if c.GetHeader("X-Session") != "api-key" {
			c.Set("auth_method", "jwt")
		}
		c.Next()
	})
	r.GET("/:provider/configuration", h.ManagedProviderConfiguration)
	r.POST("/:provider/start", h.ManagedProviderStart)
	r.GET("/:provider/status/:flow_id", h.ManagedProviderStatus)
	r.POST("/:provider/complete", h.ManagedProviderComplete)
	return h, r
}

func managedCall(t *testing.T, r *gin.Engine, session, path, body string, expected int) map[string]any {
	t.Helper()
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Session", session)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, expected, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	for _, secret := range []string{managedTestSecret, managedTestGatewayKey, "adapter-secret-handle", "raw-status-secret"} {
		require.NotContains(t, w.Body.String(), secret)
	}
	var payload struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	return payload.Data
}

func TestManagedProviderFlow(t *testing.T) {
	for _, name := range []string{"accio", "workbuddy"} {
		t.Run(name, func(t *testing.T) {
			var ready atomic.Bool
			var claims atomic.Int32
			base := "/api/v1/internal/managed/" + name
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+managedTestSecret {
					w.WriteHeader(401)
					return
				}
				out := json.NewEncoder(w)
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, base) {
				case "POST /managed/start":
					_ = out.Encode(gin.H{"flow_id": "adapter-secret-handle", "authorization_url": "https://login.example.org/auth?state=abc", "expires_in": 3600, "private": "raw-status-secret"})
				case "GET /managed/status/adapter-secret-handle":
					if ready.Load() {
						_ = out.Encode(gin.H{"status": "ready", "expires_at": time.Now().Add(10 * time.Minute).Unix(), "account_label": "team 1", "private": "raw-status-secret"})
					} else {
						_ = out.Encode(gin.H{"status": "pending", "account_label": "raw-status-secret"})
					}
				case "POST /managed/complete":
					var input map[string]string
					if json.NewDecoder(r.Body).Decode(&input) != nil || len(input) != 1 || input["flow_id"] != "adapter-secret-handle" {
						w.WriteHeader(400)
						return
					}
					claims.Add(1)
					_ = out.Encode(gin.H{"api_key": managedTestGatewayKey, "models": []string{"model-a"}, "base_url": "https://other.example.org"})
				default:
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			svc := new(managedAdminStub)
			h, r := managedTestHandler(t, server.URL+base, svc)
			prefix := "/" + name + "/"
			managedCall(t, r, "api-key", prefix+"start", "{}", 403)
			start := managedCall(t, r, "mine", prefix+"start", "{}", 200)
			require.Equal(t, 900., start["expires_in"])
			flow := start["flow_id"].(string)
			require.Len(t, flow, 43)
			for _, who := range []string{"other-admin", "other-session"} {
				managedCall(t, r, who, prefix+"status/"+flow, "", 404)
			}
			other := "workbuddy"
			if name == "workbuddy" {
				other = "accio"
			}
			t.Setenv("SUB2API_MANAGED_"+strings.ToUpper(other)+"_URL", server.URL)
			managedCall(t, r, "mine", "/"+other+"/status/"+flow, "", 404)
			require.Equal(t, "pending", managedCall(t, r, "mine", prefix+"status/"+flow, "", 200)["status"])
			body := `{"flow_id":"` + flow + `","account":{"name":"test","group_ids":[23],"priority":7,"concurrency":3,"extra":{"managed_provider":"other","openai_responses_mode":"force_responses"},"credentials":{"base_url":"https://other.example.org"},"proxy_id":2,"type":"oauth","platform":"anything"}}`
			managedCall(t, r, "mine", prefix+"complete", body, 409)
			require.Zero(t, claims.Load())
			ready.Store(true)
			h.managedFlows.entries[flow].deadline = time.Now().Add(15 * time.Second)
			status := managedCall(t, r, "mine", prefix+"status/"+flow, "", 200)
			require.Equal(t, "team 1", status["account_label"])
			if name == "workbuddy" {
				require.Greater(t, status["expires_in"].(float64), 590.)
				require.Greater(t, time.Until(h.managedFlows.entries[flow].deadline), 9*time.Minute)
			} else {
				require.NotContains(t, status, "expires_in")
			}
			managedCall(t, r, "mine", prefix+"complete", strings.Replace(body, `"priority":7`, `"rate_multiplier":-1`, 1), 400)
			data := managedCall(t, r, "mine", prefix+"complete", body, 200)
			require.Equal(t, name, data["extra"].(map[string]any)["managed_provider"])
			managedCall(t, r, "mine", prefix+"complete", body, 404)
			require.Equal(t, int32(1), claims.Load())
			require.Len(t, svc.created, 1)
			in := svc.created[0]
			require.Equal(t, service.PlatformOpenAI, in.Platform)
			require.Equal(t, service.AccountTypeAPIKey, in.Type)
			require.Equal(t, []int64{23}, in.GroupIDs)
			require.Equal(t, 3, in.Concurrency)
			require.Equal(t, 7, in.Priority)
			require.True(t, in.SkipDefaultGroupBind)
			require.Nil(t, in.ProxyID)
			require.Equal(t, server.URL+base+"/v1", in.Credentials["base_url"])
			require.Equal(t, managedTestGatewayKey, in.Credentials["api_key"])
			require.Equal(t, map[string]any{"model-a": "model-a"}, in.Credentials["model_mapping"])
			require.Equal(t, "force_chat_completions", in.Extra["openai_responses_mode"])
			lite := dto.AccountListItemFromAccount(h.accountListResponseFromService(&service.Account{Extra: in.Extra, Credentials: in.Credentials}))
			require.Equal(t, name, lite.Extra["managed_provider"])
			require.NotContains(t, lite.Credentials, "api_key")
		})
	}
}

func TestManagedProviderGuardrails(t *testing.T) {
	a := managedAdapter{authHosts: []string{"login.example.org"}}
	for _, bad := range []string{"http://login.example.org", "https://login.example.org.evil.test/", "https://x@login.example.org", "https://login.example.org:8443/", "javascript:alert(1)"} {
		require.False(t, a.allowedLogin(bad))
	}
	for _, bad := range []string{"http://bridge:80/api/v1/internal/managed/accio", "http://127.0.0.1/api/v1/internal/managed/workbuddy", "http://127.0.0.1/api/v1/internal/managed/accio/../x", "http://127.0.0.1/other", "http://user@localhost/", "http://localhost/?a=1", "file:///tmp/test"} {
		u, err := url.Parse(bad)
		require.NoError(t, err)
		require.False(t, validManagedBase(u, "accio"))
	}
	_, err := dialManagedAdapter(context.Background(), "tcp", "192.0.2.1:443")
	require.Error(t, err)
	var redirected atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/managed/start" {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		redirected.Store(true)
	}))
	defer server.Close()
	h, r := managedTestHandler(t, server.URL, nil)
	managedCall(t, r, "mine", "/unknown/start", "{}", 404)
	managedCall(t, r, "mine", "/accio/start", "{}", 502)
	require.False(t, redirected.Load())
	h.cfg.Security.URLAllowlist.AllowInsecureHTTP = false
	managedCall(t, r, "mine", "/accio/start", "{}", 503)
	h.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	h.managedFlows.entries = map[string]*managedFlow{"expired": {adminID: 1, session: "mine", provider: "accio", deadline: time.Now().Add(-time.Minute)}}
	managedCall(t, r, "mine", "/accio/status/expired", "", 404)
	t.Setenv("SUB2API_MANAGED_ACCIO_ADMIN_KEY", "")
	managedCall(t, r, "mine", "/accio/start", "{}", 503)
}

func TestManagedSetupOrigin(t *testing.T) {
	h := &AccountHandler{cfg: &config.Config{}}
	check := func(origin, host string) string {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Request.Host = host
		c.Request.Header.Set("Origin", origin)
		c.Request.Header.Set("X-Forwarded-Host", "other.example.org")
		return h.managedSetupOrigin(c)
	}
	const site = "https://gateway.example.org:9443"
	require.Equal(t, site, check(site, "gateway.example.org:9443"))
	for _, origin := range []string{"", "null", "https://other.example.org", "http://gateway.example.org:9443", site + "?", site + "/admin", site + "#", "https://other@gateway.example.org:9443"} {
		require.Empty(t, check(origin, "gateway.example.org:9443"))
	}
	h.cfg.Server.FrontendURL = site
	require.Equal(t, site, check(site, "internal:8080"))
	require.Empty(t, check("https://other.example.org", "other.example.org"))
	h.cfg.Server.FrontendURLAllowlist = []string{"https://alias.example.org"}
	require.Equal(t, "https://alias.example.org", check("https://alias.example.org", "internal:8080"))
}

func TestManagedProviderConfiguration(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	_, r := managedTestHandler(t, srv.URL, nil)
	managedCall(t, r, "api-key", "/accio/configuration", "", 403)
	for _, name := range []string{"accio", "workbuddy"} {
		path := "/" + name + "/configuration"
		require.Empty(t, managedCall(t, r, "mine", path, "", 200)["issues"])
		prefix := "SUB2API_MANAGED_" + strings.ToUpper(name) + "_"
		t.Setenv(prefix+"URL", "")
		t.Setenv(prefix+"ADMIN_KEY", "")
		t.Setenv(prefix+"CLIENT_ID", "")
		t.Setenv(prefix+"ALLOW_PANEL_LOGIN", "false")
		issues := managedCall(t, r, "mine", path, "", 200)["issues"]
		require.Contains(t, issues, prefix+"URL")
		require.Contains(t, issues, prefix+"ADMIN_KEY")
		if name == "accio" {
			require.Contains(t, issues, prefix+"CLIENT_ID")
		} else {
			require.Contains(t, issues, prefix+"ALLOW_PANEL_LOGIN")
		}
	}
	require.Zero(t, calls.Load())
}
