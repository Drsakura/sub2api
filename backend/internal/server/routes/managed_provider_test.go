//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestManagedProviderRoutesRequireAdmin(t *testing.T) {
	r := gin.New()
	deny := middleware.AdminAuthMiddleware(func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) })
	next := func(c *gin.Context) { c.Next() }
	h := &handler.Handlers{Admin: &handler.AdminHandlers{}}
	RegisterAdminRoutes(r.Group("/api/v1"), h, deny, next, next, nil, nil)
	for _, endpoint := range []struct{ method, path string }{
		{"POST", "accio/configuration"}, {"POST", "accio/team"}, {"GET", "accio/configuration"}, {"POST", "accio/start"}, {"GET", "workbuddy/status/abc"}, {"POST", "accio/complete"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(endpoint.method, "/api/v1/admin/managed-providers/"+endpoint.path, nil))
		require.Equal(t, http.StatusUnauthorized, w.Code, endpoint.path)
	}
}
