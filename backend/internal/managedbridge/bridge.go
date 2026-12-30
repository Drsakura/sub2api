// Package managedbridge allows black-box provider services to remain on the
// private network. The public UI speaks only to Sub2API's admin API.
package managedbridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
)

type Flow struct {
	ID        string `json:"flow_id"`
	URL       string `json:"authorization_url"`
	ExpiresIn int    `json:"expires_in"`
}
type Status struct {
	Teams     []string `json:"teams,omitempty"`
	Models    []string `json:"models,omitempty"`
	ExpiresAt int64    `json:"expires_at,omitempty"`
	State     string   `json:"status"`
	Label     string   `json:"account_label,omitempty"`
}
type Binding struct {
	Key    string   `json:"api_key"`
	Models []string `json:"models,omitempty"`
}
type Provider interface {
	Start(context.Context) (Flow, error)
	Poll(context.Context, string) (Status, error)
	Complete(context.Context, string) (Binding, error)
	Forward(context.Context, string, string, []byte) (*http.Response, error)
}

// Handler is mounted only on the internal loopback route. Trust the socket
// peer, never a client-controlled X-Forwarded-For header.
func Handler(adminKey string, p Provider) http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, data any, err error) {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			data = map[string]string{"error": "provider_unavailable"}
		}
		_ = json.NewEncoder(w).Encode(data)
	}
	mux.HandleFunc("POST /managed/start", func(w http.ResponseWriter, r *http.Request) {
		flow, err := p.Start(r.Context())
		write(w, flow, err)
	})
	mux.HandleFunc("GET /managed/status/{id}", func(w http.ResponseWriter, r *http.Request) {
		result, err := p.Poll(r.Context(), r.PathValue("id"))
		write(w, result, err)
	})
	mux.HandleFunc("POST /managed/complete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID string `json:"flow_id"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || in.ID == "" {
			w.WriteHeader(400)
			return
		}
		binding, err := p.Complete(r.Context(), in.ID)
		write(w, binding, err)
	})
	forward := func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Method == http.MethodPost {
			var err error
			body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
			if err != nil {
				w.WriteHeader(413)
				return
			}
			if !json.Valid(body) {
				w.WriteHeader(400)
				return
			}
		}
		out, err := p.Forward(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r.URL.Path, body)
		if err != nil {
			write(w, nil, err)
			return
		}
		defer func() { _ = out.Body.Close() }()
		media := out.Header.Get("Content-Type")
		w.Header().Set("Content-Type", media)
		w.WriteHeader(out.StatusCode)
		if strings.HasPrefix(media, "text/event-stream") {
			buf := make([]byte, 32<<10)
			for {
				n, e := out.Body.Read(buf)
				if n > 0 {
					if _, err := w.Write(buf[:n]); err != nil {
						return
					}
					_ = http.NewResponseController(w).Flush()
				}
				if e != nil {
					return
				}
			}
		}
		_, _ = io.Copy(w, out.Body)
	}
	mux.HandleFunc("GET /v1/models", forward)
	mux.HandleFunc("POST /v1/chat/completions", forward)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		w.Header().Set("Cache-Control", "no-store")
		if err != nil || !net.ParseIP(host).IsLoopback() || len(adminKey) < 16 || p == nil {
			w.WriteHeader(404)
			return
		}
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || bearer == "" || (strings.HasPrefix(r.URL.Path, "/managed/") && subtle.ConstantTimeCompare([]byte(bearer), []byte(adminKey)) != 1) {
			w.WriteHeader(401)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
