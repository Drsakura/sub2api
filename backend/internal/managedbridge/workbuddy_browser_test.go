package managedbridge

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWorkBuddyDirect(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	secret := randomID()
	l := NewLocal("workbuddy", dir, secret, 8080)
	require.Error(t, l.Configure(Setup{Region: "cn", Direct: true}))
	require.NoError(t, l.Configure(Setup{Region: "cn", Direct: true, Consent: true}))
	b, direct := l.active.provider.(*buddyBrowser)
	require.True(t, direct)
	polls, refreshes := 0, 0
	transport := accioTransport(func(r *http.Request) (*http.Response, error) {
		require.Equal(t, "copilot.tencent.com", r.URL.Host)
		require.Equal(t, "https", r.URL.Scheme)
		data := ""
		switch r.URL.Path {
		case "/v2/plugin/auth/state":
			require.Equal(t, "POST", r.Method)
			data = `{"state":"private-state","authUrl":"https://www.codebuddy.cn/login"}`
		case "/v2/plugin/auth/token":
			require.Equal(t, "private-state", r.URL.Query().Get("state"))
			polls++
			if polls == 1 {
				return buddyJSON(map[string]int{"code": 11217})
			}
			data = `{"accessToken":"fixture-A","refreshToken":"fixture-B","expiresIn":1200}`
		case "/v2/plugin/login/account":
			require.Equal(t, "Bearer fixture-A", r.Header.Get("Authorization"))
			data = `{"uid":123}`
		case "/v3/config":
			data = `{"agents":[{"name":"cli","models":["glm","glm","claude-opus-5","*"]}]}`
		case "/v2/plugin/auth/token/refresh":
			require.Equal(t, "fixture-B", r.Header.Get("X-Refresh-Token"))
			refreshes++
			data = `{"accessToken":"fixture-C","refreshToken":"fixture-D","expiresIn":3600}`
		case "/v2/chat/completions":
			require.Equal(t, "Bearer fixture-C", r.Header.Get("Authorization"))
			require.Equal(t, "123", r.Header.Get("X-User-Id"))
			payload, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.Contains(t, string(payload), `"stream":true`)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(`data: {"id":"chat","choices":[{"index":0,"delta":{"content":"ok"}}]}
data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"total_tokens":3}}
data: [DONE]
`))}, nil
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":` + data + "}"))}, nil
	})
	b.client.Transport = transport
	flow, err := b.Start(ctx)
	require.NoError(t, err)
	require.NotContains(t, flow.ID, "private-state")
	_, err = b.Complete(ctx, flow.ID)
	require.Error(t, err)
	for _, want := range []string{"pending", "ready"} {
		status, err := b.Poll(ctx, flow.ID)
		require.NoError(t, err)
		require.Equal(t, want, status.State)
	}
	models, err := l.PanelModels(ctx, flow.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"glm"}, models)
	bound, err := b.Complete(ctx, flow.ID)
	require.NoError(t, err)
	require.NoError(t, l.Commit(ctx, flow.ID))
	require.NotContains(t, bound.Key, "fixture")
	k := strings.TrimPrefix(bound.Key, "wbd_")
	g, err := b.store().load(ctx, k)
	require.NoError(t, err)
	g.Expiry = time.Now().Unix()
	require.NoError(t, b.store().save(k, g))
	restored := NewLocal("workbuddy", dir, secret, 8080)
	require.True(t, restored.Direct())
	b, direct = restored.active.provider.(*buddyBrowser)
	require.True(t, direct)
	b.client.Transport = transport
	for _, stream := range []string{"false", "true"} {
		res, err := b.Forward(ctx, bound.Key, "/v1/chat/completions", []byte(`{"model":"glm","stream":`+stream+"}"))
		require.NoError(t, err)
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Contains(t, string(raw), `"content":"ok"`)
		require.Contains(t, string(raw), `"total_tokens":3`)
		require.Equal(t, stream == "true", strings.Contains(string(raw), "[DONE]"))
	}
	require.Equal(t, 1, refreshes)
	require.NoError(t, RemoveManagedGrant(b.dir, k))
	_, err = b.store().load(ctx, k)
	require.Error(t, err)
}
func TestWorkBuddyDirectPartialResponse(t *testing.T) {
	_, err := collectBuddy(strings.NewReader(`data: {"choices":[{"delta":{"content":"partial"}}]}`))
	require.Error(t, err)
}
