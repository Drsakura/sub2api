package managedbridge

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type accioTransport func(*http.Request) (*http.Response, error)

func (f accioTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAccioBindingAndRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	makeProvider := func(team string) *Accio {
		a, err := NewAccio("test-public-client", "https://example.org"+AccioCallbackPath, team, "cn", dir)
		require.NoError(t, err)
		return a
	}
	_, err := NewAccio("", "https://example.org"+AccioCallbackPath, "42", "cn", dir)
	require.Error(t, err)
	a := makeProvider("42")
	var renewals atomic.Int32
	var challenge string
	multi := false
	access, refresh := randomID(), randomID()
	transport := accioTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "phoenix-gw.alibaba.com" || r.URL.Scheme != "https" || r.Header.Get("Cookie") != "" || r.URL.RawQuery != "" {
			t.Error("unexpected request")
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		var data string
		switch r.URL.Path {
		case "/api/oauth/token", "/api/auth/refresh_token":
			if r.URL.Path == "/api/oauth/token" {
				verifier, ok := req["codeVerifier"].(string)
				require.True(t, ok)
				h := sha256.Sum256([]byte(verifier))
				require.Equal(t, challenge, base64.RawURLEncoding.EncodeToString(h[:]))
			} else {
				renewals.Add(1)
			}
			data = fmt.Sprintf(`{"accessToken":%q,"refreshToken":%q,"expiresAt":%d}`, access, refresh, time.Now().Add(time.Hour).UnixMilli())
		case "/api/team/queryUserTeams":
			data = `[{"teamId":42,"status":"ACTIVE"},{"teamId":43,"status":"INACTIVE"}]`
			if multi {
				data = `[{"teamId":"42","status":"ACTIVE"},{"teamId":43,"status":"INACTIVE"},{"teamId":"44","status":"ACTIVE"}]`
			}
		case "/api/llm/config/v2":
			require.Equal(t, "42", r.Header.Get("X-Team-Id"))
			data = `[{"modelList":[{"visible":true,"modelCode":"A","modelDisplayName":"Test One"},{"visible":true,"modelCode":"B","modelDisplayName":"Test One"},{"visible":true,"modelCode":"auto"},{"modelCode":"invisible"}]}]`
		case "/api/adk/llm/generateContent":
			require.Equal(t, "42", r.Header.Get("X-Team-Id"))
			require.Equal(t, "42", req["team_id"])
			require.Equal(t, "A", req["model"])
			require.True(t, req["token"] == access)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: {\"content\":{\"parts\":[{\"text\":\"hello\"}]},\"finish_reason\":\"STOP\"}\n\n"))}, nil
		default:
			t.Fatal("unexpected provider path")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"data":` + data + `}`))}, nil
	})
	authorize := func(p *Accio, want int) string {
		p.client.Transport = transport
		f, err := p.Start(ctx)
		require.NoError(t, err)
		u, err := url.Parse(f.URL)
		require.NoError(t, err)
		challenge = u.Query().Get("code_challenge")
		cb := func(state string) int {
			w := httptest.NewRecorder()
			p.Callback(w, httptest.NewRequest("GET", AccioCallbackPath+"?state="+state+"&code=fixture", nil))
			require.NotContains(t, w.Body.String(), access)
			return w.Code
		}
		require.Equal(t, 400, cb("wrong"))
		require.Equal(t, want, cb(u.Query().Get("state")))
		require.Equal(t, 400, cb(u.Query().Get("state")))
		return f.ID
	}
	t.Run("discover and persist selected team", func(t *testing.T) {
		d := t.TempDir()
		secret := randomID()
		local := NewLocal("accio", d, secret, 8080)
		settings := Setup{ClientID: "test-public-client", Callback: "https://example.org" + AccioCallbackPath, Region: "cn"}
		require.NoError(t, local.Configure(settings))
		p := local.active.accio
		first := authorize(p, 200)
		status, err := p.Poll(ctx, first)
		require.NoError(t, err)
		require.Equal(t, "ready", status.State)
		require.Equal(t, []string{"test-one", "test-one-2"}, status.Models)
		multi = true
		defer func() { multi = false }()
		id := authorize(p, 200)
		status, err = p.Poll(ctx, id)
		require.NoError(t, err)
		require.Equal(t, []string{"42", "44"}, status.Teams)
		require.Equal(t, "select_team", status.State)
		require.Error(t, local.Commit(ctx, id))
		require.Error(t, local.SelectTeam(ctx, id, "43"))
		require.NoError(t, local.SelectTeam(ctx, id, "42"))
		require.Error(t, local.SelectTeam(ctx, id, "44"))
		b, err := p.Complete(ctx, id)
		require.NoError(t, err)
		require.NoError(t, local.Commit(ctx, id))
		require.Error(t, local.Configure(settings))
		file, err := os.ReadFile(filepath.Join(d, local.filename()))
		require.NoError(t, err)
		require.NotContains(t, string(file), settings.ClientID)
		restored := NewLocal("accio", d, secret, 8080)
		require.NotNil(t, restored.active)
		g, err := restored.active.accio.load(ctx, b.Key)
		require.NoError(t, err)
		require.Equal(t, "42", g.Team)
		require.NotEqual(t, local.key, restored.key)
		wrong := NewLocal("accio", d, randomID(), 8080)
		require.True(t, wrong.broken)
		require.Error(t, wrong.Configure(settings))
	})
	bad := makeProvider("43")
	badID := authorize(bad, 400)
	_, err = bad.Complete(ctx, badID)
	require.Error(t, err)
	id := authorize(a, 200)
	binding, err := a.Complete(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []string{"test-one", "test-one-2"}, binding.Models)
	again, err := a.Complete(ctx, id)
	require.NoError(t, err)
	require.Equal(t, binding.Key, again.Key)
	path, _, _, err := a.vault(binding.Key)
	require.NoError(t, err)
	file, err := os.ReadFile(filepath.Join(dir, path))
	require.NoError(t, err)
	require.NotContains(t, string(file), access)
	require.NotContains(t, string(file), refresh)
	_, err = bad.load(ctx, binding.Key)
	require.Error(t, err)
	other := makeProvider("42")
	other.client.Transport = transport
	g, err := other.load(ctx, binding.Key)
	require.NoError(t, err)
	require.NoError(t, a.save(binding.Key, g))
	second, err := os.ReadFile(filepath.Join(dir, path))
	require.NoError(t, err)
	require.NotEqual(t, file, second, "writing the same grant must use a new nonce")
	g.Expiry = 1
	require.NoError(t, a.save(binding.Key, g))
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			_, err := []*Accio{a, other}[i%2].load(ctx, binding.Key)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), renewals.Load())
	reply, err := other.Forward(ctx, binding.Key, "/v1/chat/completions", []byte(`{"model":"test-one","team_id":"other","messages":[{"role":"user","content":"Hi"}]}`))
	require.NoError(t, err)
	defer func() { _ = reply.Body.Close() }()
	body, err := io.ReadAll(reply.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "hello")
	require.NotContains(t, string(body), access)
}

func TestManagedBridgeLoopbackOnly(t *testing.T) {
	a, err := NewAccio("fixture", "https://example.org"+AccioCallbackPath, "42", "global", t.TempDir())
	require.NoError(t, err)
	key := randomID()
	handler := Handler(key, a)
	for _, tc := range []struct {
		peer, auth string
		code       int
	}{{"192.0.2.1:80", key, 404}, {"127.0.0.1:80", "wrong", 401}, {"127.0.0.1:80", key, 200}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/managed/start", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("Authorization", "Bearer "+tc.auth)
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		handler.ServeHTTP(w, r)
		require.Equal(t, tc.code, w.Code)
		require.NotContains(t, w.Body.String(), key)
	}
}

func TestAccioCleanup(t *testing.T) {
	a := &Accio{dir: t.TempDir()}
	key := randomID()
	if err := a.save(key, &accioGrant{}); err != nil {
		t.Fatal(err)
	}
	file, _, _, _ := a.vault(key)
	path := filepath.Join(a.dir, file)
	if err := os.WriteFile(path+".refresh", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if RemoveManagedGrant(a.dir, key) == nil {
		t.Fatal("removed locked grant")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path + ".refresh"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := RemoveManagedGrant(a.dir, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("grant still present")
	}
	if RemoveManagedGrant(a.dir, "../bad") == nil {
		t.Fatal("invalid key accepted")
	}
}
func TestAccioReasoningAccounting(t *testing.T) {
	for _, tc := range []struct{ total, want int64 }{{14, 4}, {16, 6}, {17, 4}} {
		u := accioUsage{"total_tokens": tc.total, "prompt_tokens": 10, "completion_tokens": 4, "reasoning_tokens": 2}
		if u.result()["completion_tokens"] != tc.want {
			t.Fatal(tc)
		}
	}
}
