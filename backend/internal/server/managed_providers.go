package server

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/managedbridge"
	"github.com/gin-gonic/gin"
)

// Optional built-ins use the same contract as a private adapter. They run in
// this binary so an online update upgrades the adapters and UI together.
func registerManagedBridges(v1 *gin.RouterGroup) {
	for _, name := range []string{"workbuddy", "accio"} {
		prefix := "SUB2API_MANAGED_" + strings.ToUpper(name) + "_"
		env := func(k string) string { return strings.TrimSpace(os.Getenv(prefix + k)) }
		path := "/internal/managed/" + name
		if !strings.HasSuffix(env("URL"), "/api/v1"+path) || len(env("ADMIN_KEY")) < 16 {
			continue
		}
		var p managedbridge.Provider
		switch name {
		case "workbuddy":
			if env("ALLOW_PANEL_LOGIN") == "true" && len(env("PANEL_KEY")) >= 16 && env("PANEL_KEY") != env("ADMIN_KEY") {
				p, _ = managedbridge.NewWorkBuddy(env("PANEL_URL"), env("PANEL_KEY"), env("REALM"))
			}
		case "accio":
			dir := os.Getenv("DATA_DIR")
			if dir == "" {
				dir = "/app/data"
			}
			if a, err := managedbridge.NewAccio(env("CLIENT_ID"), env("CALLBACK"), env("TEAM_ID"), env("REGION"), filepath.Join(dir, "managed-accio")); err == nil {
				v1.GET("/managed-providers/accio/callback", gin.WrapF(a.Callback))
				p = a
			}
		}
		if p == nil {
			log.Printf("managed provider %s disabled: check deployment settings", name)
			continue
		}
		h := gin.WrapH(http.StripPrefix("/api/v1"+path, managedbridge.Handler(env("ADMIN_KEY"), p)))
		v1.POST(path+"/managed/start", h)
		v1.GET(path+"/managed/status/:id", h)
		v1.POST(path+"/managed/complete", h)
		v1.GET(path+"/v1/models", h)
		v1.POST(path+"/v1/chat/completions", h)
	}
}

// Existing operator-managed URLs always take precedence over browser setup.
func registerLocalProviders(v1 *gin.RouterGroup, h *admin.AccountHandler, cfg *config.Config) {
	if h == nil || cfg == nil {
		return
	}
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "/app/data"
	}
	for _, name := range []string{"accio", "workbuddy"} {
		prefix := "SUB2API_MANAGED_" + strings.ToUpper(name) + "_"
		if strings.TrimSpace(os.Getenv(prefix+"URL")) != "" {
			continue
		}
		l := managedbridge.NewLocal(name, dir, cfg.JWT.Secret, cfg.Server.Port)
		if l == nil {
			continue
		}
		h.UseLocalProvider(name, l)
		if name == "accio" {
			v1.GET("/managed-providers/accio/callback", gin.WrapH(l))
		}
		path := "/internal/managed/" + name
		bridge := gin.WrapH(http.StripPrefix("/api/v1"+path, l))
		v1.POST(path+"/managed/start", bridge)
		v1.GET(path+"/managed/status/:id", bridge)
		v1.POST(path+"/managed/complete", bridge)
		v1.GET(path+"/v1/models", bridge)
		v1.POST(path+"/v1/chat/completions", bridge)
	}
}
