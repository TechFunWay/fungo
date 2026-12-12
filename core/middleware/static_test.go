package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestStaticCacheHeadersClassifiesDirectAndGatewayPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name   string
		path   string
		prefix string
		want   string
	}{
		{name: "hashed asset direct", path: "/assets/index-B2r9x3yA.js", want: hashedAssetCacheControl},
		{name: "hashed asset gateway", path: "/app/pkg/assets/index-B2r9x3yA.css", prefix: "/app/pkg", want: hashedAssetCacheControl},
		{name: "ordinary asset direct", path: "/assets/app.js", want: ordinaryAssetCacheControl},
		{name: "ordinary asset gateway", path: "/app/pkg/assets/app.js", prefix: "/app/pkg", want: ordinaryAssetCacheControl},
		{name: "icon direct", path: "/favicon-32.png", want: iconCacheControl},
		{name: "icon gateway", path: "/app/pkg/apple-touch-icon.png", prefix: "/app/pkg", want: iconCacheControl},
		{name: "html entry", path: "/index.html", want: noStoreCacheControl},
		{name: "gateway entry", path: "/app/pkg/fnos-entry.html", prefix: "/app/pkg", want: noStoreCacheControl},
		{name: "manifest", path: "/app/pkg/manifest.webmanifest", prefix: "/app/pkg", want: noStoreCacheControl},
		{name: "spa history route", path: "/settings/profile", want: noStoreCacheControl},
		{name: "gateway root with dotted prefix", path: "/app/pkg.v1", prefix: "/app/pkg.v1", want: noStoreCacheControl},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			router.Use(StaticCacheHeaders(StaticCacheOptions{GatewayPrefix: tt.prefix}))
			router.GET("/*filepath", func(c *gin.Context) { c.Status(http.StatusNoContent) })

			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if got := recorder.Header().Get("Cache-Control"); got != tt.want {
				t.Fatalf("Cache-Control = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStaticCacheHeadersSkipLeavesAPIUntouched(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(StaticCacheHeaders(StaticCacheOptions{
		Skip: func(c *gin.Context) bool { return strings.HasPrefix(c.Request.URL.Path, "/api/") },
	}))
	router.GET("/api/version", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/version", nil))
	if got := recorder.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("skipped API Cache-Control = %q, want empty", got)
	}
}
