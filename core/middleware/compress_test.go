package middleware

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func newCompressTestRouter(handler gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(Compress())
	router.GET("/probe", handler)
	return router
}

func compressRequest(router http.Handler, method, target, acceptEncoding string, headers map[string]string) *httptest.ResponseRecorder {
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

func decodeGzipBody(t *testing.T, body []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer reader.Close()
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return decoded
}

func TestCompressGzipsTextAndSetsCacheHeaders(t *testing.T) {
	body := strings.Repeat("compress this textual response ", 40)
	router := newCompressTestRouter(func(c *gin.Context) {
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(body))
	})

	recorder := compressRequest(router, http.MethodGet, "/probe", "br, gzip; q=0.8", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := recorder.Header().Get("Content-Length"); got != "" {
		t.Fatalf("compressed Content-Length = %q, want empty", got)
	}
	if got := recorder.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if decoded := string(decodeGzipBody(t, recorder.Body.Bytes())); decoded != body {
		t.Fatalf("decoded body mismatch: got %d bytes, want %d", len(decoded), len(body))
	}
}

func TestCompressIdentityVariantStillVaries(t *testing.T) {
	body := strings.Repeat("identity response ", 40)
	router := newCompressTestRouter(func(c *gin.Context) {
		c.Data(http.StatusOK, "text/plain", []byte(body))
	})

	for _, acceptEncoding := range []string{"", "gzip;q=0"} {
		t.Run(fmt.Sprintf("accept=%q", acceptEncoding), func(t *testing.T) {
			recorder := compressRequest(router, http.MethodGet, "/probe", acceptEncoding, nil)
			if got := recorder.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("Content-Encoding = %q, want empty", got)
			}
			if got := recorder.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
				t.Fatalf("Content-Length = %q, want %d", got, len(body))
			}
			if got := recorder.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
				t.Fatalf("Vary = %q, want Accept-Encoding", got)
			}
			if recorder.Body.String() != body {
				t.Fatal("identity body changed")
			}
		})
	}
}

func TestCompressSkipsImagesAndExistingEncoding(t *testing.T) {
	body := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, 100)
	router := gin.New()
	router.Use(Compress())
	router.GET("/image", func(c *gin.Context) { c.Data(http.StatusOK, "image/png", body) })
	router.GET("/encoded", func(c *gin.Context) {
		c.Header("Content-Encoding", "br")
		c.Data(http.StatusOK, "text/plain", []byte(strings.Repeat("already encoded ", 40)))
	})

	image := compressRequest(router, http.MethodGet, "/image", "gzip", nil)
	if got := image.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("image Content-Encoding = %q, want empty", got)
	}
	if !bytes.Equal(image.Body.Bytes(), body) {
		t.Fatal("image body changed")
	}

	encoded := compressRequest(router, http.MethodGet, "/encoded", "gzip", nil)
	if got := encoded.Header().Get("Content-Encoding"); got != "br" {
		t.Fatalf("existing Content-Encoding = %q, want br", got)
	}
	if !strings.Contains(encoded.Body.String(), "already encoded") {
		t.Fatal("already-encoded body changed")
	}
}

func TestCompressPreservesHEADAndRangeRepresentation(t *testing.T) {
	body := []byte(strings.Repeat("0123456789", 400))
	router := gin.New()
	router.Use(Compress())
	handler := func(c *gin.Context) {
		http.ServeContent(c.Writer, c.Request, "file.txt", time.Time{}, bytes.NewReader(body))
	}
	router.GET("/file", handler)
	router.HEAD("/file", handler)

	head := compressRequest(router, http.MethodHead, "/file", "gzip", nil)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", head.Code)
	}
	if got := head.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("HEAD Content-Encoding = %q, want empty", got)
	}
	if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("HEAD Content-Length = %q, want %d", got, len(body))
	}
	if got := head.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("HEAD Vary = %q, want Accept-Encoding", got)
	}
	if head.Body.Len() != 0 {
		t.Fatalf("HEAD body length = %d, want 0", head.Body.Len())
	}

	ranged := compressRequest(router, http.MethodGet, "/file", "gzip", map[string]string{"Range": "bytes=0-99"})
	if ranged.Code != http.StatusPartialContent {
		t.Fatalf("Range status = %d, want 206", ranged.Code)
	}
	if got := ranged.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Range Content-Encoding = %q, want empty", got)
	}
	if got := ranged.Header().Get("Content-Range"); got != fmt.Sprintf("bytes 0-99/%d", len(body)) {
		t.Fatalf("Content-Range = %q", got)
	}
	if got := ranged.Header().Get("Content-Length"); got != "100" {
		t.Fatalf("Range Content-Length = %q, want 100", got)
	}
	if !bytes.Equal(ranged.Body.Bytes(), body[:100]) {
		t.Fatal("Range body changed")
	}
}

func TestCompressWriteHeaderBeforeContentTypeStillCompresses(t *testing.T) {
	body := strings.Repeat("late content type ", 40)
	router := newCompressTestRouter(func(c *gin.Context) {
		c.Status(http.StatusCreated)
		c.Header("Content-Type", "text/plain")
		_, _ = c.Writer.Write([]byte(body))
	})

	recorder := compressRequest(router, http.MethodGet, "/probe", "gzip", nil)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if decoded := string(decodeGzipBody(t, recorder.Body.Bytes())); decoded != body {
		t.Fatal("gzip round trip changed body")
	}
}

func TestCompressFlushesGzipStream(t *testing.T) {
	first := strings.Repeat("first chunk ", 60)
	second := strings.Repeat("second chunk ", 60)
	router := newCompressTestRouter(func(c *gin.Context) {
		c.Header("Content-Type", "text/plain")
		_, _ = io.WriteString(c.Writer, first)
		if err := http.NewResponseController(c.Writer).Flush(); err != nil {
			t.Errorf("flush compressed stream: %v", err)
		}
		_, _ = io.WriteString(c.Writer, second)
	})

	recorder := compressRequest(router, http.MethodGet, "/probe", "gzip", nil)
	if got := recorder.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if decoded := string(decodeGzipBody(t, recorder.Body.Bytes())); decoded != first+second {
		t.Fatal("flushed gzip stream changed body")
	}
}

type deadlineFlushWriter struct {
	header        http.Header
	body          bytes.Buffer
	status        int
	writeDeadline time.Time
	flushes       int
}

func newDeadlineFlushWriter() *deadlineFlushWriter {
	return &deadlineFlushWriter{header: make(http.Header)}
}

func (w *deadlineFlushWriter) Header() http.Header { return w.header }
func (w *deadlineFlushWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *deadlineFlushWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(data)
}
func (w *deadlineFlushWriter) Flush() { w.flushes++ }
func (w *deadlineFlushWriter) SetWriteDeadline(deadline time.Time) error {
	w.writeDeadline = deadline
	return nil
}

func TestCompressSSEPreservesFlushAndWriteDeadline(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(Compress())
	router.GET("/sse", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream; charset=utf-8")
		c.Header("Cache-Control", "no-cache, no-transform")
		deadline := time.Now().Add(time.Minute)
		if err := http.NewResponseController(c.Writer).SetWriteDeadline(deadline); err != nil {
			t.Errorf("set write deadline: %v", err)
		}
		_, _ = io.WriteString(c.Writer, "data: first\n\n")
		if err := http.NewResponseController(c.Writer).Flush(); err != nil {
			t.Errorf("flush SSE: %v", err)
		}
		_, _ = io.WriteString(c.Writer, "data: second\n\n")
	})

	writer := newDeadlineFlushWriter()
	request := httptest.NewRequest(http.MethodGet, "/sse", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	router.ServeHTTP(writer, request)

	if got := writer.header.Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE Content-Encoding = %q, want empty", got)
	}
	if got := writer.body.String(); got != "data: first\n\ndata: second\n\n" {
		t.Fatalf("SSE body = %q", got)
	}
	if writer.flushes == 0 {
		t.Fatal("SSE Flush did not reach the underlying writer")
	}
	if writer.writeDeadline.IsZero() {
		t.Fatal("ResponseController.SetWriteDeadline did not reach the underlying writer")
	}
}
