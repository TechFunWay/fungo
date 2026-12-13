package zipx

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readZip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	out := map[string]string{}
	for _, file := range zr.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatalf("open %s: %v", file.Name, err)
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file.Name, err)
		}
		out[file.Name] = string(content)
	}
	return out
}

func TestAddAndDedupe(t *testing.T) {
	var buf bytes.Buffer
	zw := New(&buf, Options{})
	if err := zw.Add("a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Add("dir/b.txt", []byte("world")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Add("a.txt", []byte("again")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	files := readZip(t, buf.Bytes())
	if len(files) != 3 || files["a.txt"] != "hello" || files["dir/b.txt"] != "world" || files["a (2).txt"] != "again" {
		t.Fatalf("files = %#v", files)
	}
}

func TestAddReaderUnknownSize(t *testing.T) {
	var buf bytes.Buffer
	zw := New(&buf, Options{})
	if err := zw.AddReader("note.txt", strings.NewReader("abc"), -1); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if files := readZip(t, buf.Bytes()); files["note.txt"] != "abc" {
		t.Fatalf("files = %#v", files)
	}
}

func TestAddFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "report.csv")
	if err := os.WriteFile(file, []byte("a,b\n1,2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := New(&buf, Options{})
	if err := zw.AddFile("导出/report.csv", file); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if files := readZip(t, buf.Bytes()); files["导出/report.csv"] != "a,b\n1,2\n" {
		t.Fatalf("files = %#v", files)
	}
}

func TestSafeName(t *testing.T) {
	ok, err := SafeName("dir/文件.txt")
	if err != nil || ok != "dir/文件.txt" {
		t.Fatalf("safe = %q %v", ok, err)
	}
	for _, bad := range []string{"", "..", "../x", "/../x", "a/../../b", "C:/x", "a:b", "//etc/passwd", "/etc/passwd", "a\x00b"} {
		if _, err := SafeName(bad); err == nil {
			t.Fatalf("SafeName(%q) should fail", bad)
		}
	}
}

func TestLimits(t *testing.T) {
	var buf bytes.Buffer
	zw := New(&buf, Options{MaxFiles: 1})
	if err := zw.Add("a.txt", []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Add("b.txt", []byte("2")); err == nil || !strings.Contains(err.Error(), "文件上限") {
		t.Fatalf("max files = %v", err)
	}
	// 失败后保持同一个错误，避免继续写坏包。
	if err := zw.Add("c.txt", []byte("3")); err == nil {
		t.Fatal("writer should stay failed")
	}
	zw.Close()

	buf.Reset()
	zw = New(&buf, Options{MaxBytes: 5})
	if err := zw.Add("a.txt", []byte("123456")); err == nil || !strings.Contains(err.Error(), "字节上限") {
		t.Fatalf("max bytes = %v", err)
	}
	zw.Close()
}

func TestServeDownload(t *testing.T) {
	recorder := httptest.NewRecorder()
	err := ServeDownload(recorder, "附件包.zip", Options{}, func(zw *Writer) error {
		return zw.Add("说明.txt", []byte("hi"))
	})
	if err != nil {
		t.Fatalf("ServeDownload: %v", err)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/zip" {
		t.Fatalf("content type = %q", got)
	}
	if got := recorder.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") || !strings.Contains(got, "filename*=") {
		t.Fatalf("content disposition = %q", got)
	}
	if files := readZip(t, recorder.Body.Bytes()); files["说明.txt"] != "hi" {
		t.Fatalf("files = %#v", files)
	}
}
