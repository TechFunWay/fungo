package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const defaultCompressMinSize = 512

// CompressOptions controls Compress. The zero value enables gzip for the
// default textual media types with a 512-byte minimum.
type CompressOptions struct {
	// MinSize is the smallest identity response body worth compressing. Values
	// below one use the default.
	MinSize int

	// ContentTypes optionally restricts compression to the listed media types.
	// Entries are case-insensitive and may include parameters. The special
	// pattern application/*+json also matches vendor JSON media types. An empty
	// list uses the built-in textual allowlist.
	ContentTypes []string

	// Skip can bypass the wrapper for selected requests. It runs before any
	// response headers are written.
	Skip func(*gin.Context) bool
}

// Compress gzips textual responses when the client accepts gzip. It composes
// with http.ServeContent/ServeFile and Gin renderers, preserves HEAD and Range
// semantics, and deliberately leaves event streams and already-encoded bodies
// untouched. API routes are not required to use it; applications can opt in by
// attaching Compress to their own route group.
func Compress(options ...CompressOptions) gin.HandlerFunc {
	opts := CompressOptions{}
	if len(options) > 0 {
		opts = options[0]
	}
	if opts.MinSize <= 0 {
		opts.MinSize = defaultCompressMinSize
	}

	return func(c *gin.Context) {
		request := c.Request
		if request.Header.Get("Range") != "" {
			// Range describes identity bytes and must retain the origin's
			// Content-Length/Content-Range unchanged.
			c.Next()
			return
		}
		if opts.Skip != nil && opts.Skip(c) {
			c.Next()
			return
		}

		original := c.Writer
		writer := &gzipResponseWriter{
			ResponseWriter: original,
			opts:           opts,
			acceptEncoding: request.Header.Get("Accept-Encoding"),
			head:           request.Method == http.MethodHead,
		}
		c.Writer = writer
		defer func() {
			writer.close()
			c.Writer = original
		}()
		c.Next()
	}
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		writer, err := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		if err != nil {
			return nil
		}
		return writer
	},
}

type gzipResponseWriter struct {
	gin.ResponseWriter

	opts           CompressOptions
	acceptEncoding string
	head           bool
	gz             *gzip.Writer
	decided        bool
	compress       bool
	committed      bool
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	// Gin's WriteHeader only records the status; the network headers are not
	// committed until WriteHeaderNow or the first body write. Defer ordinary GET
	// decisions so handlers can still set Content-Type/Content-Encoding after
	// c.Status. HEAD and bodyless statuses have no later write to trigger policy.
	if w.head || !responseBodyAllowed(w.Status()) {
		w.decide(nil)
	}
}

func (w *gzipResponseWriter) WriteHeaderNow() {
	w.decide(nil)
	w.ResponseWriter.WriteHeaderNow()
	w.committed = true
}

func (w *gzipResponseWriter) Write(data []byte) (int, error) {
	w.decide(data)
	if w.compress && w.gz != nil {
		n, err := w.gz.Write(data)
		w.committed = true
		return n, err
	}
	n, err := w.ResponseWriter.Write(data)
	w.committed = true
	return n, err
}

func (w *gzipResponseWriter) WriteString(value string) (int, error) {
	w.decide([]byte(value))
	if w.compress && w.gz != nil {
		n, err := w.gz.Write([]byte(value))
		w.committed = true
		return n, err
	}
	n, err := w.ResponseWriter.WriteString(value)
	w.committed = true
	return n, err
}

// Flush preserves streaming behavior. Event streams are never compressed, so
// their frames pass straight through; compressed textual streams explicitly
// flush the gzip buffer before flushing the underlying connection.
func (w *gzipResponseWriter) Flush() {
	_ = w.FlushError()
}

// FlushError is used by http.ResponseController and retains the standard
// http.Flusher behavior for callers that only know that interface.
func (w *gzipResponseWriter) FlushError() error {
	w.decide(nil)
	if w.compress && w.gz != nil {
		if err := w.gz.Flush(); err != nil {
			return err
		}
	}
	w.committed = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// SetWriteDeadline keeps http.ResponseController deadline renewal working
// through the gzip wrapper. This is required by long-lived SSE handlers.
func (w *gzipResponseWriter) SetWriteDeadline(deadline time.Time) error {
	if setter, ok := w.ResponseWriter.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return setter.SetWriteDeadline(deadline)
	}
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}

// Unwrap lets http.ResponseController reach optional capabilities implemented
// by the original net/http response writer.
func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) decide(data []byte) {
	if w.decided || w.committed {
		w.decided = true
		return
	}

	header := w.Header()
	if header.Get("Content-Encoding") != "" || header.Get("Content-Range") != "" || hasNoTransform(header.Get("Cache-Control")) {
		w.decided = true
		return
	}

	contentType := header.Get("Content-Type")
	if contentType == "" {
		if len(data) == 0 {
			// Gin sets status before renderers set Content-Type. Keep the
			// decision pending until the first body bytes are available.
			return
		}
		contentType = http.DetectContentType(data)
		header.Set("Content-Type", contentType)
	}

	if !w.opts.allowsContentType(contentType) {
		w.decided = true
		return
	}

	// Vary belongs on both compressed and identity variants. Otherwise a
	// shared cache can store the gzip response and serve it to a client that
	// did not negotiate gzip (or vice versa).
	appendVary(header, "Accept-Encoding")
	w.decided = true

	if w.head || !responseBodyAllowed(w.Status()) || !acceptsGzip(w.acceptEncoding) {
		return
	}

	size := len(data)
	if length := header.Get("Content-Length"); length != "" {
		if parsed, err := strconv.ParseInt(length, 10, 64); err == nil && parsed >= 0 {
			size = int(parsed)
		}
	}
	if size < w.opts.MinSize {
		return
	}

	writer, ok := gzipWriterPool.Get().(*gzip.Writer)
	if !ok || writer == nil {
		return
	}
	writer.Reset(w.ResponseWriter)
	w.gz = writer
	w.compress = true
	header.Set("Content-Encoding", "gzip")
	header.Del("Content-Length")
}

func (w *gzipResponseWriter) close() {
	if !w.compress || w.gz == nil {
		return
	}
	_ = w.gz.Close()
	w.gz.Reset(io.Discard)
	gzipWriterPool.Put(w.gz)
	w.gz = nil
	w.compress = false
}

func (o CompressOptions) allowsContentType(contentType string) bool {
	mediaType := normalizeMediaType(contentType)
	if mediaType == "" || mediaType == "text/event-stream" || strings.HasPrefix(mediaType, "image/") {
		return false
	}
	if len(o.ContentTypes) == 0 {
		return isDefaultCompressibleType(mediaType)
	}
	for _, candidate := range o.ContentTypes {
		candidate = normalizeMediaType(candidate)
		if candidate == mediaType {
			return true
		}
		if strings.HasSuffix(candidate, "/*+json") {
			prefix := strings.TrimSuffix(candidate, "*")
			if strings.HasPrefix(mediaType, prefix) && strings.HasSuffix(mediaType, "+json") {
				return true
			}
		}
	}
	return false
}

func isDefaultCompressibleType(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/javascript", "application/x-javascript",
		"application/manifest+json", "application/problem+json", "application/xml",
		"application/xhtml+xml", "application/yaml", "application/x-yaml",
		"application/toml", "application/x-www-form-urlencoded":
		return true
	default:
		return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
	}
}

func normalizeMediaType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if mediaType, _, found := strings.Cut(value, ";"); found {
		value = strings.TrimSpace(mediaType)
	}
	return value
}

func acceptsGzip(value string) bool {
	gzipQ := -1.0
	wildcardQ := -1.0
	for _, token := range strings.Split(value, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(token), ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != "*" {
			continue
		}
		q := 1.0
		for _, param := range strings.Split(params, ";") {
			key, rawQ, found := strings.Cut(strings.TrimSpace(param), "=")
			if !found || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(rawQ), 64)
			if err != nil || parsed < 0 || parsed > 1 {
				q = 0
			} else {
				q = parsed
			}
		}
		if name == "gzip" && q > gzipQ {
			gzipQ = q
		}
		if name == "*" && q > wildcardQ {
			wildcardQ = q
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return wildcardQ > 0
}

func responseBodyAllowed(status int) bool {
	if status >= 100 && status < 200 {
		return false
	}
	return status != http.StatusNoContent && status != http.StatusNotModified
}

func hasNoTransform(cacheControl string) bool {
	for _, directive := range strings.Split(cacheControl, ",") {
		if strings.EqualFold(strings.TrimSpace(directive), "no-transform") {
			return true
		}
	}
	return false
}

func appendVary(header http.Header, value string) {
	for _, existing := range header.Values("Vary") {
		for _, item := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(item), value) {
				return
			}
		}
	}
	header.Add("Vary", value)
}
