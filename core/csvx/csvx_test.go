package csvx

import (
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

func TestReadUTF8WithBOM(t *testing.T) {
	data := append([]byte{0xEF, 0xBB, 0xBF}, []byte("姓名,金额\n张三,100\n")...)
	rows, err := ReadBytes(data, Options{})
	if err != nil {
		t.Fatalf("ReadBytes: %v", err)
	}
	if len(rows) != 2 || rows[0][0] != "姓名" || rows[1][0] != "张三" || rows[1][1] != "100" {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestReadGB18030(t *testing.T) {
	raw := []byte("日期,摘要,金额\n2026-12-01,午餐,25.50\n")
	encoded, _, err := transform.Bytes(simplifiedchinese.GB18030.NewEncoder(), raw)
	if err != nil {
		t.Fatalf("encode gb18030: %v", err)
	}
	rows, err := ReadBytes(encoded, Options{})
	if err != nil {
		t.Fatalf("ReadBytes: %v", err)
	}
	if len(rows) != 2 || rows[0][1] != "摘要" || rows[1][1] != "午餐" || rows[1][2] != "25.50" {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestReadUTF16LE(t *testing.T) {
	raw := []byte("名称,数量\n苹果,3\n")
	encoded, _, err := transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder(), raw)
	if err != nil {
		t.Fatalf("encode utf16: %v", err)
	}
	rows, err := ReadBytes(encoded, Options{})
	if err != nil {
		t.Fatalf("ReadBytes: %v", err)
	}
	if len(rows) != 2 || rows[1][0] != "苹果" {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestTSVAndQuotes(t *testing.T) {
	rows, err := ReadBytes([]byte("a\tb\n\"x\ty\"\t2\n"), Options{Comma: '\t', LazyQuotes: true})
	if err != nil {
		t.Fatalf("ReadBytes: %v", err)
	}
	if len(rows) != 2 || rows[1][0] != "x\ty" || rows[1][1] != "2" {
		t.Fatalf("rows = %#v", rows)
	}
}

func TestMaxRowsAndBinary(t *testing.T) {
	if _, err := ReadBytes([]byte("a\nb\nc\n"), Options{MaxRows: 2}); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("max rows err = %v", err)
	}
	if _, err := ReadBytes([]byte("a,b\n\x00\x01\n"), Options{}); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatalf("binary err = %v", err)
	}
	if rows, err := ReadBytes(nil, Options{}); err != nil || len(rows) != 0 {
		t.Fatalf("empty = %#v %v", rows, err)
	}
}
