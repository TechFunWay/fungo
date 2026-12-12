package utils

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/TechFunWay/appforge/core/export"

	"github.com/gin-gonic/gin"
)

func TestEscapeCSVCell(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain", "普通文本", "普通文本"},
		{"formula_equals", "=SUM(A1:A2)", "'=SUM(A1:A2)"},
		{"formula_plus", "+cmd|' /C calc'!A0", "'+cmd|' /C calc'!A0"},
		{"formula_minus", "-1+2", "'-1+2"},
		{"formula_at", "@SUM(A1)", "'@SUM(A1)"},
		{"leading_spaces", "  =1+1", "'  =1+1"},
		{"leading_tabs", "\t\t-2", "'\t\t-2"},
		{"mixed_leading_space", " \t @A1", "' \t @A1"},
		{"nbsp_leading", "\u00a0=1", "'\u00a0=1"},
		{"already_quoted", "'=1+1", "'=1+1"},
		{"danger_not_first", "value =1+1", "value =1+1"},
		{"whitespace_only", " \t\n", " \t\n"},
		{"quotes_comma", "标题,带\"引号\"", "标题,带\"引号\""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EscapeCSVCell(tc.in); got != tc.want {
				t.Fatalf("EscapeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func parseCSVDownload(t *testing.T, body []byte) [][]string {
	t.Helper()
	if !bytes.HasPrefix(body, []byte(export.UTF8BOM)) {
		t.Fatalf("download is missing UTF-8 BOM: % x", body)
	}
	records, err := csv.NewReader(bytes.NewReader(body[len(export.UTF8BOM):])).ReadAll()
	if err != nil {
		t.Fatalf("parse downloaded CSV bytes: %v", err)
	}
	return records
}

func TestWriteCSVDownloadBytesReparse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/export", nil)

	rows := [][]string{
		{"ID", "标题", "备注", "数量", "公式"},
		{"1", "张三", "引号\"与逗号,保留", "42", "=HYPERLINK(\"https://example.test\",\"点我\")"},
		{"2", "中文", "普通文本", "-1", "  +1"},
		{"3", "tab", "\t@SUM(A1)", "+2", "-3"},
	}
	WriteCSV(context, "审计 日志.csv", rows)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	disposition := recorder.Header().Get("Content-Disposition")
	mediaType, params, err := mime.ParseMediaType(disposition)
	if err != nil {
		t.Fatalf("parse Content-Disposition %q: %v", disposition, err)
	}
	if mediaType != "attachment" || params["filename"] != "审计 日志.csv" {
		t.Fatalf("unexpected Content-Disposition: %q", disposition)
	}
	if !strings.Contains(disposition, "filename*=UTF-8''") {
		t.Fatalf("missing RFC 5987 filename in %q", disposition)
	}

	body := recorder.Body.Bytes()
	if !bytes.Contains(body, []byte("\"引号\"\"与逗号,保留\"")) {
		t.Fatalf("quote/comma cell was not encoded by encoding/csv: %q", body)
	}
	if !bytes.Contains(body, []byte("'  +1")) {
		t.Fatalf("formula cell was not escaped: %q", body)
	}
	want := [][]string{
		{"ID", "标题", "备注", "数量", "公式"},
		{"1", "张三", "引号\"与逗号,保留", "42", "'=HYPERLINK(\"https://example.test\",\"点我\")"},
		{"2", "中文", "普通文本", "'-1", "'  +1"},
		{"3", "tab", "'\t@SUM(A1)", "'+2", "'-3"},
	}
	if got := parseCSVDownload(t, body); !reflect.DeepEqual(got, want) {
		t.Fatalf("reparsed rows = %#v, want %#v", got, want)
	}
}

func TestWriteCSVCellsTrustedNumericAndText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/export", nil)

	rows := [][]CSVCell{
		{{Value: "文本"}, {Value: "可信数值"}, {Value: "不可信负数"}, {Value: "备注"}},
		{
			{Value: "=1+1"},
			{Value: "-42.5", Numeric: true},
			{Value: "-7"},
			{Value: "他说\"你好\",\n第二行"},
		},
	}
	WriteCSVCells(context, "cells.csv", rows)

	want := [][]string{
		{"文本", "可信数值", "不可信负数", "备注"},
		{"'=1+1", "-42.5", "'-7", "他说\"你好\",\n第二行"},
	}
	if got := parseCSVDownload(t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		t.Fatalf("reparsed rows = %#v, want %#v", got, want)
	}
}

func TestWriteCSVCellsToReturnsFlushError(t *testing.T) {
	wantErr := errors.New("writer failed")
	writer := &failingCSVWriter{header: make(http.Header), err: wantErr, failCSV: true}
	err := WriteCSVCellsTo(writer, "error.csv", [][]CSVCell{
		{{Value: "=HYPERLINK(\"https://example.test\",\"x\")"}},
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("WriteCSVCellsTo error = %v, want %v", err, wantErr)
	}
	if got := writer.body.String(); got != export.UTF8BOM {
		t.Fatalf("body before flush error = %q, want only the UTF-8 BOM", got)
	}
	if got := writer.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := writer.Header().Get("Content-Disposition"); got == "" {
		t.Fatal("Content-Disposition was not set")
	}
}

func TestWriteCSVCellsToPropagatesBOMError(t *testing.T) {
	wantErr := errors.New("BOM write failed")
	writer := &failingCSVWriter{header: make(http.Header), err: wantErr, failImmediately: true}
	if err := WriteCSVCellsTo(writer, "error.csv", nil); !errors.Is(err, wantErr) {
		t.Fatalf("WriteCSVCellsTo error = %v, want %v", err, wantErr)
	}
}

func TestContentDispositionRejectsHeaderInjection(t *testing.T) {
	disposition := export.ContentDisposition(export.SafeFilename("audit\r\nX-Injected: yes.csv"))
	if strings.ContainsAny(disposition, "\r\n") {
		t.Fatalf("header injection survived: %q", disposition)
	}
	_, params, err := mime.ParseMediaType(disposition)
	if err != nil {
		t.Fatalf("parse sanitized Content-Disposition %q: %v", disposition, err)
	}
	if strings.Contains(params["filename"], "\r") || strings.Contains(params["filename"], "\n") {
		t.Fatalf("unsafe fallback filename: %q", params["filename"])
	}
}

type failingCSVWriter struct {
	header          http.Header
	body            bytes.Buffer
	err             error
	failImmediately bool
	failCSV         bool
}

func (w *failingCSVWriter) Header() http.Header { return w.header }

func (w *failingCSVWriter) WriteHeader(int) {}

func (w *failingCSVWriter) Write(p []byte) (int, error) {
	if w.failImmediately || (w.failCSV && !bytes.HasPrefix(p, []byte(export.UTF8BOM))) {
		return 0, w.err
	}
	return w.body.Write(p)
}

var _ io.Writer = (*failingCSVWriter)(nil)
