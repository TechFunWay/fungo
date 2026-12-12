package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/config"
	"github.com/TechFunWay/appforge/core/sysconfig"

	"github.com/gin-gonic/gin"
)

func setupStaticTestRouter(t *testing.T, fnOS bool, opts RouterOptions) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	_, db, _ := setupTestRouter(t)
	secret, err := sysconfig.GetConfig(db, "jwt_secret", 0)
	if err != nil || secret == "" {
		t.Fatalf("jwt secret: %v", err)
	}

	webDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(webDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	largeJS := "console.log(\"" + strings.Repeat("asset ", 200) + "\");\n"
	largeHTML := "<html><head><title>demo</title></head><body>" + strings.Repeat("spa ", 200) + "</body></html>"
	files := map[string]string{
		"assets/index-B2r9x3yA.js": largeJS,
		"assets/app.js":            largeJS,
		"favicon.ico":              "icon-bytes",
		"manifest.webmanifest":     "{\"name\":\"" + strings.Repeat("demo ", 200) + "\"}",
		"fnos-entry.html":          "<html><body>" + strings.Repeat("entry ", 200) + "__APP_PORT__</body></html>",
		"index.html":               largeHTML,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(webDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Config{
		CORSOrigin:    "*",
		WebDir:        webDir,
		FnOSApp:       fnOS,
		GatewayPrefix: "/app/pkg",
		Port:          8913,
	}
	return NewRouterWithOptions(cfg, db, secret, opts)
}

func staticRequest(router http.Handler, method, target, acceptEncoding string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	if acceptEncoding != "" {
		request.Header.Set("Accept-Encoding", acceptEncoding)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func gunzipResponse(t *testing.T, body []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer reader.Close()
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}
	return decoded
}

func TestStaticAndSPAPoliciesDirectAndGateway(t *testing.T) {
	for _, fnOS := range []bool{false, true} {
		name := "direct"
		base := ""
		if fnOS {
			name = "gateway"
			base = "/app/pkg"
		}
		t.Run(name, func(t *testing.T) {
			router := setupStaticTestRouter(t, fnOS, RouterOptions{})
			tests := []struct {
				name       string
				path       string
				cache      string
				wantGzip   bool
				bodySubstr string
			}{
				{name: "hashed asset", path: "/assets/index-B2r9x3yA.js", cache: "public, max-age=31536000, immutable", wantGzip: true, bodySubstr: "asset"},
				{name: "ordinary asset", path: "/assets/app.js", cache: "no-cache", wantGzip: true, bodySubstr: "asset"},
				{name: "icon", path: "/favicon.ico", cache: "public, max-age=604800"},
				{name: "manifest", path: "/manifest.webmanifest", cache: "no-store", wantGzip: true, bodySubstr: "demo"},
				{name: "gateway entry", path: "/fnos-entry.html", cache: "no-store", wantGzip: true, bodySubstr: "8913"},
				{name: "spa history route", path: "/settings/profile", cache: "no-store", wantGzip: true, bodySubstr: "<html>"},
			}

			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					recorder := staticRequest(router, http.MethodGet, base+tt.path, "gzip", nil)
					if recorder.Code != http.StatusOK {
						t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
					}
					if got := recorder.Header().Get("Cache-Control"); got != tt.cache {
						t.Fatalf("Cache-Control = %q, want %q", got, tt.cache)
					}
					if tt.wantGzip {
						if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
							t.Fatalf("Content-Encoding = %q, want gzip", got)
						}
						if got := string(gunzipResponse(t, recorder.Body.Bytes())); !strings.Contains(got, tt.bodySubstr) {
							t.Fatalf("decoded body does not contain %q: %s", tt.bodySubstr, got)
						}
					} else if got := recorder.Header().Get("Content-Encoding"); got != "" {
						t.Fatalf("Content-Encoding = %q, want empty", got)
					}
				})
			}
		})
	}
}

func TestAPIJSONCompressionIsOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "default"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			router := setupStaticTestRouter(t, false, RouterOptions{CompressAPIJSON: enabled})
			router.GET("/api/large", func(c *gin.Context) {
				c.JSON(http.StatusOK, gin.H{"data": strings.Repeat("api ", 300)})
			})

			recorder := staticRequest(router, http.MethodGet, "/api/large", "gzip", nil)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d", recorder.Code)
			}
			if enabled {
				if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
					t.Fatalf("Content-Encoding = %q, want gzip", got)
				}
				if got := recorder.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
					t.Fatalf("Vary = %q, want Accept-Encoding", got)
				}
				if decoded := string(gunzipResponse(t, recorder.Body.Bytes())); !strings.Contains(decoded, "api") {
					t.Fatal("decoded API body missing payload")
				}
			} else {
				if got := recorder.Header().Get("Content-Encoding"); got != "" {
					t.Fatalf("Content-Encoding = %q, want empty", got)
				}
				if got := recorder.Header().Get("Cache-Control"); got != "" {
					t.Fatalf("API Cache-Control = %q, want empty", got)
				}
			}
		})
	}
}

func TestAPICompressionOptionLeavesSSEUntouched(t *testing.T) {
	router := setupStaticTestRouter(t, false, RouterOptions{CompressAPIJSON: true})
	router.GET("/api/sse-test", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache, no-transform")
		_, _ = io.WriteString(c.Writer, "data: one\n\n")
		if err := http.NewResponseController(c.Writer).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		_, _ = io.WriteString(c.Writer, "data: two\n\n")
	})

	recorder := staticRequest(router, http.MethodGet, "/api/sse-test", "gzip", nil)
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE Content-Encoding = %q, want empty", got)
	}
	if got := recorder.Body.String(); got != "data: one\n\ndata: two\n\n" {
		t.Fatalf("SSE body = %q", got)
	}
}
