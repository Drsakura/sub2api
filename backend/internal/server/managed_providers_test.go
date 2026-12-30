//go:build unit

package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type managedAccountSink struct {
	service.AdminService
	created *service.CreateAccountInput
}

func (s *managedAccountSink) CreateAccount(_ context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	s.created = input
	return &service.Account{ID: 2, Name: input.Name, Platform: input.Platform, Type: input.Type, Extra: input.Extra, Credentials: input.Credentials}, nil
}

// Real HTTP between admin handlers, loopback bridge and a simulated panel.
// Only the DB and the already authorized external panel are replaced here.
func TestManagedWorkBuddyRoundTrip(t *testing.T) {
	panelKey := strings.Repeat("p", 32)
	adminKey := strings.Repeat("a", 32)
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+panelKey {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/panel/api/login/start":
			_, _ = io.WriteString(w, `{"ok":true,"url":"https://www.codebuddy.cn/login","realm":"cn","state":"fixture"}`)
		case "/panel/api/login/poll":
			_, _ = io.WriteString(w, `{"done":true,"uid":"example","realm":"cn"}`)
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"sample"}]}`)
		case "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"fixture-ok"}}]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer panel.Close()
	bridge := gin.New()
	srv := httptest.NewUnstartedServer(bridge)
	base := "http://" + srv.Listener.Addr().String() + "/api/v1/internal/managed/workbuddy"
	for k, v := range map[string]string{"URL": base, "ADMIN_KEY": adminKey, "AUTH_HOSTS": "www.codebuddy.cn", "ALLOW_PANEL_LOGIN": "true", "PANEL_URL": panel.URL, "PANEL_KEY": panelKey, "REALM": "cn"} {
		t.Setenv("SUB2API_MANAGED_WORKBUDDY_"+k, v)
	}
	t.Setenv("SUB2API_MANAGED_ACCIO_URL", "")
	registerManagedBridges(bridge.Group("/api/v1"))
	srv.Start()
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	sink := new(managedAccountSink)
	h := admin.ProvideAccountHandler(cfg, sink, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("auth_method", "jwt")
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		c.Set(middleware.ContextKeySessionID, "fixture")
		c.Next()
	})
	r.POST("/:provider/start", h.ManagedProviderStart)
	r.GET("/:provider/status/:flow_id", h.ManagedProviderStatus)
	r.POST("/:provider/complete", h.ManagedProviderComplete)
	call := func(method, path, body string) map[string]any {
		req := httptest.NewRequest(method, "/workbuddy/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), panelKey)
		require.NotContains(t, w.Body.String(), adminKey)
		var result struct{ Data map[string]any }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		return result.Data
	}
	id := call("POST", "start", "{}")["flow_id"].(string)
	require.Equal(t, "ready", call("GET", "status/"+id, "")["status"])
	out := call("POST", "complete", `{"flow_id":"`+id+`","account":{"name":"WorkBuddy Test","concurrency":1,"priority":1}}`)
	require.NotContains(t, out["credentials"], "api_key")
	require.NotNil(t, sink.created)
	creds := sink.created.Credentials
	req, err := http.NewRequest("POST", creds["base_url"].(string)+"/chat/completions", strings.NewReader(`{"model":"sample","messages":[{"role":"user","content":"Hi"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+creds["api_key"].(string))
	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, 200, res.StatusCode)
	require.Contains(t, string(data), "fixture-ok")
}

func TestManagedFirstRun(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	for _, field := range []string{"CLIENT_ID", "REGION", "CALLBACK", "TEAM_ID"} {
		t.Setenv("SUB2API_MANAGED_ACCIO_"+field, "")
	}
	t.Setenv("SUB2API_MANAGED_ACCIO_URL", "")
	t.Setenv("SUB2API_MANAGED_WORKBUDDY_URL", "")
	engine := gin.New()
	server := httptest.NewUnstartedServer(engine)
	defer server.Close()
	cfg := &config.Config{}
	cfg.JWT.Secret = strings.Repeat("s", 32)
	cfg.Server.Port = server.Listener.Addr().(*net.TCPAddr).Port
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	h := admin.ProvideAccountHandler(cfg, new(managedAccountSink), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	v1 := engine.Group("/api/v1")
	registerManagedBridges(v1)
	registerLocalProviders(v1, h, cfg)
	engine.Use(func(c *gin.Context) {
		c.Set("auth_method", "jwt")
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		c.Next()
	})
	engine.GET("/:provider/configuration", h.ManagedProviderConfiguration)
	engine.POST("/:provider/configuration", h.ConfigureManagedProvider)
	engine.POST("/:provider/start", h.ManagedProviderStart)
	server.Start()
	call := func(method, path, body string, code int) string {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = "gateway.example.org"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://gateway.example.org")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		return w.Body.String()
	}
	require.Contains(t, call("GET", "/accio/configuration", "", 200), `"setup":true`)
	call("POST", "/accio/configuration", `{"region":"cn","client_id":"public","callback":"https://other.example.org/api/v1/managed-providers/accio/callback"}`, 400)
	call("POST", "/accio/configuration", `{"region":"cn","client_id":"public","callback":"https://gateway.example.org/api/v1/managed-providers/accio/callback"}`, 200)
	require.Contains(t, call("POST", "/accio/start", "{}", 200), "www.accio-ai.com/login")
	t.Setenv("SUB2API_MANAGED_ACCIO_CLIENT_ID", "server-client")
	t.Setenv("SUB2API_MANAGED_ACCIO_REGION", "global")
	info := call("GET", "/accio/configuration", "", 200)
	require.NotContains(t, info, "server-client")
	require.Contains(t, info, `"client_id_configured":true`)
	require.Contains(t, info, `"region":"global"`)
	call("POST", "/accio/configuration", `{"client_id":"other"}`, 400)
	call("POST", "/accio/configuration", `{"team_id":"unauthorized"}`, 400)
	call("POST", "/accio/configuration", `{"callback":"https://other.example.org/api/v1/managed-providers/accio/callback"}`, 400)
	call("POST", "/accio/configuration", `{}`, 200)
	start := call("POST", "/accio/start", "{}", 200)
	require.Contains(t, start, "zh.accio.com/login")
	require.Contains(t, start, "client_id=server-client")
	require.Contains(t, start, "return_url=https%3A%2F%2Fgateway.example.org%2Fapi%2Fv1%2Fmanaged-providers%2Faccio%2Fcallback")
	call("POST", "/workbuddy/configuration", `{"region":"cn","panel_url":"http://wb2api:7863","api_key":"private-panel-key"}`, 400)
	call("POST", "/workbuddy/configuration", `{"region":"cn","panel_url":"http://wb2api:7863","api_key":"private-panel-key","consent":true}`, 200)
	meta := call("GET", "/workbuddy/configuration", "", 200)
	require.NotContains(t, meta, "private-panel-key")
	require.NotContains(t, meta, "wb2api")
}
