// Package docx 是 DOCX 文本读取与模板填充：docx 本质是 zip，正文在
// word/document.xml（页眉页脚在 header*.xml / footer*.xml）。
//
// 提供两件事：
//   - ExtractText：把正文文字读出来（段落换行），用于预览、全文检索、导入；
//   - Fill：把 ${key} 或 {{key}} 占位符替换成给定值，返回新的 docx 字节。
//
// Fill 处理了 Word 最常见的坑：占位符被拆到多个 <w:t> 文本段里
// （`${na` + `me}`），会按段落合并文本后跨段替换，再把结果写回第一个文本段。
// 只改文本内容，不动样式、图片、表格结构与其它 zip 部件。
//
// 用法：
//
//	out, err := docx.Fill(templateBytes, map[string]string{"name": "张三", "amount": "¥1,200.00"})
//	text, err := docx.ExtractText(out)
package docx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"path"
	"regexp"
	"strings"
)

const (
	// MaxBytes 是输入 docx 的大小上限（与合同导入一致）。
	MaxBytes = 10 << 20
	// maxPartBytes 是单个 zip 部件解压后的上限，防压缩炸弹。
	maxPartBytes = 32 << 20
)

var textNodeRe = regexp.MustCompile(`(?s)<w:t(?:\s[^>]*)?>(.*?)</w:t>`)
var paragraphRe = regexp.MustCompile(`(?s)<w:p(?:\s[^>]*)?>.*?</w:p>`)
var placeholderRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.\-]{1,64})\}|\{\{([A-Za-z0-9_.\-]{1,64})\}\}`)

// ExtractText 读取正文文字，段落之间用换行分隔。
func ExtractText(data []byte) (string, error) {
	document, err := readPart(data, "word/document.xml")
	if err != nil {
		return "", err
	}
	decoder := xml.NewDecoder(bytes.NewReader(document))
	var builder strings.Builder
	inText := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("解析 docx 正文失败: %w", err)
		}
		switch item := token.(type) {
		case xml.StartElement:
			switch item.Name.Local {
			case "t":
				inText = true
			case "tab":
				builder.WriteString("\t")
			case "br", "cr":
				builder.WriteString("\n")
			}
		case xml.CharData:
			if inText {
				builder.Write(item)
			}
		case xml.EndElement:
			switch item.Name.Local {
			case "t":
				inText = false
			case "p":
				builder.WriteString("\n")
			}
		}
	}
	return strings.TrimRight(builder.String(), "\n"), nil
}

// Fill 替换占位符并返回新的 docx 字节。values 的键不带 ${} / {{}}。
func Fill(data []byte, values map[string]string) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("文件为空")
	}
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("文件过大（上限 %d MB）", MaxBytes>>20)
	}
	if len(values) == 0 {
		return data, nil
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		if len(data) >= 4 && bytes.Equal(data[:4], []byte{0xD0, 0xCF, 0x11, 0xE0}) {
			return nil, errors.New("这是旧版 .doc 格式，请先另存为 .docx")
		}
		return nil, errors.New("文件不是有效的 docx")
	}
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, file := range reader.File {
		content, err := readZipEntry(file)
		if err != nil {
			writer.Close()
			return nil, err
		}
		if isTemplatePart(file.Name) {
			content = []byte(replacePart(string(content), values))
		}
		header := &zip.FileHeader{
			Name: file.Name, Method: file.Method, Modified: file.Modified,
			Comment: file.Comment, NonUTF8: file.NonUTF8,
		}
		header.SetMode(file.Mode())
		target, err := writer.CreateHeader(header)
		if err != nil {
			writer.Close()
			return nil, fmt.Errorf("写回 docx 失败: %w", err)
		}
		if _, err := target.Write(content); err != nil {
			writer.Close()
			return nil, fmt.Errorf("写回 docx 失败: %w", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("生成 docx 失败: %w", err)
	}
	return out.Bytes(), nil
}

// isTemplatePart 判断某个 zip 部件是否参与替换（正文、页眉、页脚）。
func isTemplatePart(name string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(name, "/"), "\\", "/"))
	if !strings.HasPrefix(normalized, "word/") {
		return false
	}
	base := path.Base(normalized)
	return base == "document.xml" || (strings.HasPrefix(base, "header") && strings.HasSuffix(base, ".xml")) ||
		(strings.HasPrefix(base, "footer") && strings.HasSuffix(base, ".xml"))
}

// readPart 从 docx 里取一个部件。
func readPart(data []byte, want string) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("文件为空")
	}
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("文件过大（上限 %d MB）", MaxBytes>>20)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.New("文件不是有效的 docx")
	}
	for _, file := range reader.File {
		normalized := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(file.Name, "/"), "\\", "/"))
		if normalized == strings.ToLower(want) ||
			(strings.HasPrefix(normalized, "word/") && path.Base(normalized) == path.Base(want)) {
			return readZipEntry(file)
		}
	}
	return nil, fmt.Errorf("docx 缺少 %s", want)
}

func readZipEntry(file *zip.File) ([]byte, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("读取 docx 部件失败: %w", err)
	}
	defer rc.Close()
	content, err := io.ReadAll(io.LimitReader(rc, maxPartBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取 docx 部件失败: %w", err)
	}
	if len(content) > maxPartBytes {
		return nil, fmt.Errorf("docx 部件 %s 解压后超过 %d MB", file.Name, maxPartBytes>>20)
	}
	return content, nil
}

// replacePart 按段落处理文本节点，支持占位符跨 <w:t> 拆分。
func replacePart(xmlText string, values map[string]string) string {
	return paragraphRe.ReplaceAllStringFunc(xmlText, func(paragraph string) string {
		return replaceParagraph(paragraph, values)
	})
}

func replaceParagraph(paragraph string, values map[string]string) string {
	matches := textNodeRe.FindAllStringSubmatchIndex(paragraph, -1)
	if len(matches) == 0 {
		return paragraph
	}
	texts := make([]string, len(matches))
	offsets := make([]int, len(matches))
	plainBuilder := strings.Builder{}
	for i, match := range matches {
		texts[i] = html.UnescapeString(paragraph[match[2]:match[3]])
		offsets[i] = plainBuilder.Len()
		plainBuilder.WriteString(texts[i])
	}
	plain := plainBuilder.String()
	if !strings.Contains(plain, "${") && !strings.Contains(plain, "{{") {
		return paragraph
	}

	type edit struct {
		start, end int
		value      string
	}
	var edits []edit
	for _, locate := range placeholderRe.FindAllStringSubmatchIndex(plain, -1) {
		key := ""
		if locate[2] >= 0 {
			key = plain[locate[2]:locate[3]]
		} else if locate[4] >= 0 {
			key = plain[locate[4]:locate[5]]
		}
		value, ok := values[key]
		if !ok {
			continue
		}
		edits = append(edits, edit{start: locate[0], end: locate[1], value: value})
	}
	if len(edits) == 0 {
		return paragraph
	}

	// 从右往左改：左侧偏移不受右侧长度变化影响。
	for i := len(edits) - 1; i >= 0; i-- {
		item := edits[i]
		for run := range texts {
			runStart := offsets[run]
			runEnd := runStart + len(texts[run])
			overlapStart := maxInt(item.start, runStart)
			overlapEnd := minInt(item.end, runEnd)
			if overlapStart >= overlapEnd {
				continue
			}
			localStart := overlapStart - runStart
			localEnd := overlapEnd - runStart
			if runStart <= item.start && item.start < runEnd {
				texts[run] = texts[run][:localStart] + item.value + texts[run][localEnd:]
			} else {
				texts[run] = texts[run][:localStart] + texts[run][localEnd:]
			}
		}
	}

	// 文本长度变了，原来的 match 下标只对未修改的前缀仍然有效；
	// 从后往前替换原始 XML 片段，保证下标不漂移。
	result := paragraph
	for i := len(matches) - 1; i >= 0; i-- {
		match := matches[i]
		escaped := escapeXML(texts[i])
		result = result[:match[2]] + escaped + result[match[3]:]
	}
	return result
}

func escapeXML(text string) string {
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	return text
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
