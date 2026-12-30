package managedbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const wbPanelTestKey = "unit-test-workbuddy-panel-only-credential"

func wbTestProvider(t *testing.T, handler http.HandlerFunc) *workBuddy {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wbPanelTestKey {
			t.Error("wrong panel authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	p, err := NewWorkBuddy(server.URL+"/", wbPanelTestKey, "cn")
	if err != nil {
		t.Fatal(err)
	}
	wb, ok := p.(*workBuddy)
	if !ok {
		t.Fatal("unexpected WorkBuddy provider type")
	}
	return wb
}

func TestWorkBuddyExplicitConfiguration(t *testing.T) {
	for _, base := range []string{"file:///tmp", "http:///", "ftp://panel", "https://a:b@panel", "http://panel/v1", "http://panel?x", "https://panel#fragment"} {
		if _, err := NewWorkBuddy(base, wbPanelTestKey, "cn"); err == nil {
			t.Errorf("accepted invalid panel origin %q", base)
		}
	}
	if _, err := NewWorkBuddy("http://wb2api:7863", "", "cn"); err == nil {
		t.Error("empty key accepted")
	}
	if _, err := NewWorkBuddy("http://wb2api:7863", wbPanelTestKey, "other"); err == nil {
		t.Error("unsupported realm accepted")
	}
	if _, err := NewWorkBuddy("https://panel.example.org", wbPanelTestKey, "global"); err != nil {
		t.Error(err)
	}
	for _, raw := range []string{"javascript:foo", "http://www.workbuddy.ai", "https://workbuddy.ai.invalid", "https://www.workbuddy.ai@evil.invalid", "https://evil.invalid@workbuddy.ai/", "https://codebuddy.cn:1234/login"} {
		if wbLoginURL(raw) {
			t.Errorf("accepted unexpected login URL %q", raw)
		}
	}
}

func TestWorkBuddyPoolBinding(t *testing.T) {
	ctx := context.Background()
	var polls, catalogs atomic.Int32
	const state = "state ?&=+%"
	const loginURL = "https://www.codebuddy.cn/auth"
	wb := wbTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /panel/api/login/start":
			var input struct{ Realm string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Realm != "cn" {
				t.Error("wrong realm")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": loginURL, "state": state, "realm": "cn"})
		case "GET /panel/api/login/poll":
			if r.URL.Query().Get("state") != state || len(r.URL.Query()) != 1 {
				t.Error("lost or unescaped panel state")
			}
			if polls.Add(1) == 1 {
				fmt.Fprint(w, `{"done":false,"message":"private"}`)
				return
			}
			fmt.Fprint(w, `{"done":true,"uid":"123","nickname":"private","realm":"cn","credits":0}`)
		case "GET /v1/models":
			if catalogs.Add(1) == 1 {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"test-model"},{"id":"test-model"},{"id":"  "},{"id":"global:next"}]}`)
		case "POST /v1/chat/completions":
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"stream":true}` || r.Header.Get("Content-Type") != "application/json" {
				t.Error("body or content type changed")
			}
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Authorization", r.Header.Get("Authorization"))
			w.Header().Set("Set-Cookie", "ignored=value")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	})
	f, err := wb.Start(ctx)
	if err != nil || f.ID == state || f.ID == "" || f.URL != loginURL || f.ExpiresIn != 600 {
		t.Fatalf("unexpected flow: %+v %v", f, err)
	}
	for _, id := range []string{"", state, f.ID} {
		if b, err := wb.Complete(ctx, id); err == nil || b.Key != "" {
			t.Fatal("early key disclosure")
		}
	}
	if catalogs.Load() != 0 {
		t.Fatal("queried catalog before login")
	}
	if s, err := wb.Poll(ctx, f.ID); err != nil || s.State != "pending" || s.Label != "" {
		t.Fatalf("expected pending: %+v %v", s, err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := wb.Poll(ctx, f.ID)
			if err != nil || s.State != "ready" || s.ExpiresAt < time.Now().Unix()+590 || !strings.Contains(s.Label, "pool") {
				t.Errorf("expected pool: %+v %v", s, err)
			}
		}()
	}
	wg.Wait()
	if polls.Load() != 2 {
		t.Error("poll completion replayed on panel")
	}
	if b, err := wb.Complete(ctx, f.ID); err == nil || b.Key != "" {
		t.Fatal("empty catalog should not grant binding")
	}
	b, err := wb.Complete(ctx, f.ID)
	if err != nil || b.Key == "" || b.Key == wbPanelTestKey || !reflect.DeepEqual(b.Models, []string{"test-model", "global:next"}) {
		t.Fatal("invalid binding", err)
	}
	b.Models[0] = "modified"
	second, err := wb.Complete(ctx, f.ID)
	if err != nil || second.Models[0] != "test-model" || second.Key != b.Key || catalogs.Load() != 2 {
		t.Fatal("completion should be idempotent and isolated")
	}
	wb.lookup(f.ID).expires = time.Now().Add(-time.Second)
	if v, err := wb.Complete(ctx, f.ID); err == nil || v.Key != "" {
		t.Error("expired flow returned key")
	}
	if s, _ := wb.Poll(ctx, f.ID); s.State != "failed" {
		t.Error("expired flow remains ready")
	}
	restarted, err := NewWorkBuddy(wb.base, wbPanelTestKey, "cn")
	if err != nil {
		t.Fatal(err)
	}
	r, err := restarted.Forward(ctx, b.Key, "/v1/chat/completions", []byte(`{"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	data, err := io.ReadAll(r.Body)
	if err != nil || string(data) != "data: [DONE]\n\n" || len(r.Header) != 1 || r.Header.Get("Content-Type") != "text/event-stream" || r.Request != nil {
		t.Fatal("unexpected response or panel details leaked")
	}
}

func TestWorkBuddyFailuresAndRedirects(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	wb := wbTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-Private", wbPanelTestKey)
		switch r.URL.Path {
		case "/panel/api/login/start", "/v1/models":
			w.Header().Set("Location", "/private")
			w.WriteHeader(307)
		case "/v1/chat/completions":
			w.WriteHeader(429)
		default:
			t.Error("redirect followed or privileged route reached")
		}
		fmt.Fprint(w, wbPanelTestKey)
	})
	if _, err := wb.Start(ctx); err == nil || strings.Contains(err.Error(), wbPanelTestKey) {
		t.Fatal("did not reject login redirect safely")
	}
	if len(wb.flows) != 0 {
		t.Fatal("failed start still occupies slot")
	}
	key := wb.gatewayKey()
	for _, trial := range []struct{ key, path, body string }{
		{wbPanelTestKey, "/v1/models", ""}, {"", "/v1/models", ""}, {key, "/panel/api/config", ""}, {key, "/v1/models?alt=yes", ""},
		{key, "/v1/chat/completions", ""}, {key, "/v1/models", "{}"}, {key, "/v1/responses", "{}"},
	} {
		if _, err := wb.Forward(ctx, trial.key, trial.path, []byte(trial.body)); err == nil {
			t.Errorf("accepted invalid request to %s", trial.path)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("unauthorized requests reached panel")
	}
	for _, tc := range []struct {
		path, body string
		status     int
	}{{"/v1/models", "", 502}, {"/v1/chat/completions", "{}", 429}} {
		r, err := wb.Forward(ctx, key, tc.path, []byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || r.StatusCode != tc.status || strings.Contains(string(data), wbPanelTestKey) || len(r.Header) != 1 || r.Request != nil || !json.Valid(data) {
			t.Errorf("panel error not sanitized: status %d", r.StatusCode)
		}
	}
}

func TestWorkBuddyRejectsMissingOrMismatchedLogin(t *testing.T) {
	for _, reply := range []string{`{"done":true,"uid":"abc","realm":"global"}`, `{"done":true,"realm":"cn"}`, `{}`, "expired"} {
		wb := wbTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/panel/api/login/start" {
				fmt.Fprint(w, `{"ok":true,"state":"new","url":"https://www.workbuddy.cn/login","realm":"cn"}`)
				return
			}
			if reply == "expired" {
				w.WriteHeader(404)
			}
			fmt.Fprint(w, reply)
		})
		f, err := wb.Start(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if s, err := wb.Poll(context.Background(), f.ID); err != nil || s.State != "failed" {
			t.Fatalf("did not reject %s: %+v %v", reply, s, err)
		}
		if b, err := wb.Complete(context.Background(), f.ID); err == nil || b.Key != "" {
			t.Error("granted binding without successful poll")
		}
	}
}
