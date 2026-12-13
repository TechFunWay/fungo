package xlsx

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteReadRoundtrip(t *testing.T) {
	rows := [][]string{
		{"姓名", "金额", "备注"},
		{"张三", "1234.50", "中文与 emoji 😀"},
		{"=1+1", "42", "公式样子的文本"},
	}
	data, err := WriteRows(rows, Options{})
	if err != nil {
		t.Fatalf("WriteRows: %v", err)
	}
	got, err := ReadRows(bytes.NewReader(data), Options{})
	if err != nil {
		t.Fatalf("ReadRows: %v", err)
	}
	if len(got) != len(rows) {
		t.Fatalf("rows = %d, want %d: %#v", len(got), len(rows), got)
	}
	for i := range rows {
		for j := range rows[i] {
			if got[i][j] != rows[i][j] {
				t.Fatalf("cell(%d,%d) = %q, want %q", i, j, got[i][j], rows[i][j])
			}
		}
	}
	if !strings.Contains(string(data), "PK") {
		t.Fatal("xlsx should be a zip container")
	}
}

func TestWriteSheetName(t *testing.T) {
	data, err := WriteRows([][]string{{"a"}}, Options{Sheet: "导入模板"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ReadRows(bytes.NewReader(data), Options{Sheet: "导入模板"})
	if err != nil {
		t.Fatalf("ReadRows sheet: %v", err)
	}
	if len(rows) != 1 || rows[0][0] != "a" {
		t.Fatalf("rows = %#v", rows)
	}
	if _, err := ReadRows(bytes.NewReader(data), Options{Sheet: "不存在"}); err == nil {
		t.Fatal("missing sheet should error")
	}
}

func TestMaxRows(t *testing.T) {
	rows := [][]string{{"1"}, {"2"}, {"3"}}
	if _, err := WriteRows(rows, Options{MaxRows: 2}); err == nil {
		t.Fatal("write over max rows should error")
	}
	data, err := WriteRows(rows, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRows(bytes.NewReader(data), Options{MaxRows: 2}); err == nil {
		t.Fatal("read over max rows should error")
	}
}

func TestWriteReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.xlsx")
	if err := WriteFile(path, [][]string{{"ok"}}, Options{}); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadFile(path, Options{})
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(rows) != 1 || rows[0][0] != "ok" {
		t.Fatalf("rows = %#v", rows)
	}
}
