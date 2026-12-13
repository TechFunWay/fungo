package docx

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

func buildDocx(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, content := range parts {
		w, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func documentXML(body string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + body + `</w:body></w:document>`
}

func paragraph(runs ...string) string {
	var builder strings.Builder
	builder.WriteString("<w:p>")
	for _, run := range runs {
		builder.WriteString(`<w:r><w:t xml:space="preserve">` + run + `</w:t></w:r>`)
	}
	builder.WriteString("</w:p>")
	return builder.String()
}

func readPartText(t *testing.T, data []byte, name string) string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	for _, file := range reader.File {
		if file.Name != name {
			continue
		}
		rc, _ := file.Open()
		content, _ := io.ReadAll(rc)
		rc.Close()
		return string(content)
	}
	t.Fatalf("part %s not found", name)
	return ""
}

func TestExtractText(t *testing.T) {
	data := buildDocx(t, map[string]string{
		"word/document.xml": documentXML(paragraph("第一段") + paragraph("金额：", "100 元")),
	})
	text, err := ExtractText(data)
	if err != nil {
		t.Fatalf("ExtractText: %v", err)
	}
	if text != "第一段\n金额：100 元" {
		t.Fatalf("text = %q", text)
	}
	if _, err := ExtractText([]byte("not a zip")); err == nil {
		t.Fatal("invalid docx should fail")
	}
	oldDoc := append([]byte{0xD0, 0xCF, 0x11, 0xE0}, []byte("rest")...)
	if _, err := ExtractText(oldDoc); err == nil {
		t.Fatal("old doc should fail")
	}
}

func TestFillSingleAndSplitPlaceholder(t *testing.T) {
	data := buildDocx(t, map[string]string{
		"word/document.xml": documentXML(
			paragraph("你好，${name}！") +
				paragraph("${na", "me} 先生，金额 {{amount}} 元。"),
		),
		"word/styles.xml": "<styles/>",
	})
	out, err := Fill(data, map[string]string{"name": "张三", "amount": "1,200"})
	if err != nil {
		t.Fatalf("Fill: %v", err)
	}
	text, err := ExtractText(out)
	if err != nil {
		t.Fatalf("ExtractText: %v", err)
	}
	if text != "你好，张三！\n张三 先生，金额 1,200 元。" {
		t.Fatalf("text = %q", text)
	}
	if got := readPartText(t, out, "word/styles.xml"); got != "<styles/>" {
		t.Fatalf("other part changed: %q", got)
	}
}

func TestFillEscapesXML(t *testing.T) {
	data := buildDocx(t, map[string]string{
		"word/document.xml": documentXML(paragraph("${value}")),
	})
	out, err := Fill(data, map[string]string{"value": `A&B <C>`})
	if err != nil {
		t.Fatal(err)
	}
	raw := readPartText(t, out, "word/document.xml")
	if !strings.Contains(raw, "A&amp;B &lt;C&gt;") {
		t.Fatalf("xml = %s", raw)
	}
	text, _ := ExtractText(out)
	if text != "A&B <C>" {
		t.Fatalf("text = %q", text)
	}
}

func TestFillHeaderAndMissingKey(t *testing.T) {
	data := buildDocx(t, map[string]string{
		"word/document.xml": documentXML(paragraph("正文 ${known}")),
		"word/header1.xml":  documentXML(paragraph("页眉 ${header}")),
	})
	out, err := Fill(data, map[string]string{"known": "值", "header": "页眉值"})
	if err != nil {
		t.Fatal(err)
	}
	if raw := readPartText(t, out, "word/header1.xml"); !strings.Contains(raw, "页眉值") {
		t.Fatalf("header = %s", raw)
	}
	out2, err := Fill(out, map[string]string{"other": "x"})
	if err != nil {
		t.Fatal(err)
	}
	text, _ := ExtractText(out2)
	if !strings.Contains(text, "值") || strings.Contains(text, "${known}") {
		t.Fatalf("missing key should keep previous result: %q", text)
	}
}

func TestFillRejectsHugeInput(t *testing.T) {
	if _, err := Fill(make([]byte, MaxBytes+1), map[string]string{"a": "b"}); err == nil {
		t.Fatal("oversized input should fail")
	}
}
