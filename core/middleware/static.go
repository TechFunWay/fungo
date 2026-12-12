package middleware

import (
	"path"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	hashedAssetCacheControl   = "public, max-age=31536000, immutable"
	iconCacheControl          = "public, max-age=604800"
	ordinaryAssetCacheControl = "no-cache"
	noStoreCacheControl       = "no-store"
)

// StaticCacheOptions configures StaticCacheHeaders. GatewayPrefix is the
// optional fnOS gateway mount point; it is removed before classifying the
// request path so the same rules work on the gateway socket and direct TCP
// listener.
type StaticCacheOptions struct {
	GatewayPrefix string

	// Skip can exclude routes that do not represent web documents or assets.
	// It runs before Cache-Control is set.
	Skip func(*gin.Context) bool
}

// Vite emits content hashes in built asset filenames (for example
// index-B2r9x3yA.js). Requiring a hash separator and a reasonably long token
// avoids treating ordinary files such as assets/app.js as immutable.
var hashedAssetFilename = regexp.MustCompile(`(?i)-[a-z0-9_-]{6,}\.[a-z0-9]+$`)

var ordinaryStaticExtensions = map[string]struct{}{
	".cjs": {}, ".css": {}, ".eot": {}, ".gif": {}, ".ico": {},
	".jpeg": {}, ".jpg": {}, ".js": {}, ".json": {}, ".mjs": {},
	".otf": {}, ".png": {}, ".svg": {}, ".txt": {}, ".webmanifest": {},
	".webp": {}, ".woff": {}, ".woff2": {}, ".xml": {},
}

// StaticCacheHeaders sets cache policy for built web assets and SPA documents.
// It is intended for the web/static route group rather than API routes:
// extensionless paths in that group are SPA history routes and must not be
// cached. Hash-named build assets are immutable for one year, icons are
// cached for seven days, ordinary assets are revalidated, and HTML/manifest
// entry documents are never stored.
func StaticCacheHeaders(opts StaticCacheOptions) gin.HandlerFunc {
	prefix := normalizeGatewayPrefix(opts.GatewayPrefix)
	return func(c *gin.Context) {
		if opts.Skip != nil && opts.Skip(c) {
			c.Next()
			return
		}
		if cacheControl := cacheControlForPath(stripGatewayPrefix(c.Request.URL.Path, prefix)); cacheControl != "" {
			c.Header("Cache-Control", cacheControl)
		}
		c.Next()
	}
}

func cacheControlForPath(requestPath string) string {
	if requestPath == "" {
		requestPath = "/"
	}
	lowerPath := strings.ToLower(requestPath)
	base := path.Base(lowerPath)
	ext := path.Ext(base)

	switch {
	case ext == ".html" || ext == ".htm", ext == ".webmanifest",
		base == "manifest.json", base == "appmanifest.json":
		return noStoreCacheControl
	case isIconPath(lowerPath, base, ext):
		return iconCacheControl
	case isHashedAssetPath(lowerPath):
		return hashedAssetCacheControl
	case isOrdinaryStaticAsset(lowerPath, ext):
		return ordinaryAssetCacheControl
	case requestPath == "/" || ext == "":
		// History-mode SPA routes have no extension. They render index.html,
		// so they follow the entry document's no-store policy.
		return noStoreCacheControl
	default:
		return ""
	}
}

func isHashedAssetPath(lowerPath string) bool {
	if !strings.Contains(lowerPath, "/assets/") {
		return false
	}
	return hashedAssetFilename.MatchString(path.Base(lowerPath))
}

func isIconPath(lowerPath, base, ext string) bool {
	if ext != ".ico" && ext != ".png" && ext != ".svg" && ext != ".webp" {
		return false
	}
	if strings.HasPrefix(base, "favicon") || strings.HasPrefix(base, "apple-touch-icon") {
		return true
	}
	return strings.Contains(lowerPath, "/icons/")
}

func isOrdinaryStaticAsset(lowerPath, ext string) bool {
	if _, ok := ordinaryStaticExtensions[ext]; ok {
		return true
	}
	// Files below the conventional asset directories are static even when a
	// future bundler introduces an extension not listed above.
	return strings.Contains(lowerPath, "/assets/") || strings.Contains(lowerPath, "/static/")
}

func normalizeGatewayPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || prefix == "/" {
		return ""
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	return strings.TrimRight(prefix, "/")
}

func stripGatewayPrefix(requestPath, prefix string) string {
	if prefix == "" {
		return requestPath
	}
	if requestPath == prefix {
		return "/"
	}
	if strings.HasPrefix(requestPath, prefix+"/") {
		return strings.TrimPrefix(requestPath, prefix)
	}
	return requestPath
}
