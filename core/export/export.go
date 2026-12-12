// Package export 提供导出物的**纯逻辑**（纯件：零第三方依赖）：
// UTF-8 BOM、RFC 5987 下载文件名、CSV 转义与公式注入防护、带时间戳的文件名。
//
// 为什么要从 core/utils 里拆出来：utils 里的 WriteCSV(c *gin.Context, ...) 让
// 整个 utils 包 import 了 gin，于是"我只想把一批数据转成安全的 CSV 文本"
// 这种场景（命令行、单元测试、生成归档文件）也得背上是 HTTP 框架。
// 拆完之后：纯逻辑在 core/export，utils 只保留面向 gin 的薄封装，旧调用一行不用改。
package export

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// UTF8BOM 是 Excel 识别 UTF-8 的关键：没有它，导出的中文在 Excel 里是乱码。
// 这是家族里反复踩过的坑（账单/合同/工记的导出都要求带 BOM）。
const UTF8BOM = "\xEF\xBB\xBF"

// Cell 是一个 CSV 单元格。Numeric 只允许给**程序自己算出来的**数字：
// 用户可控的字符串即使长得像数字（例如 "-1"）也必须保持文本，
// 否则会被电子表格当成公式或数值改写（工记 v0.7.x 的月份列回归就是这类问题）。
type Cell struct {
	Value   string
	Numeric bool
}

// EscapeCell 中和电子表格公式：首个非空白字符是 = + - @ 时前置单引号。
// 保留行首空白与制表符，因为电子表格自己会忽略它们，删掉反而改变数据。
func EscapeCell(s string) string {
	trimmed := strings.TrimLeftFunc(s, unicode.IsSpace)
	if trimmed == "" {
		return s
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return "'" + s
	default:
		return s
	}
}

// SafeFilename 防头部注入与路径穿越：去控制字符、截断路径分隔符、空值兜底。
func SafeFilename(filename string) string {
	filename = strings.ReplaceAll(filename, "\r", "")
	filename = strings.ReplaceAll(filename, "\n", "")
	filename = strings.ReplaceAll(filename, "\x00", "")
	filename = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, filename)
	filename = strings.TrimSpace(filename)
	if filename == "" || filename == "." || filename == ".." {
		return "download"
	}
	if idx := strings.LastIndexAny(filename, `/\`); idx >= 0 {
		filename = filename[idx+1:]
	}
	if filename == "" || filename == "." || filename == ".." {
		return "download"
	}
	return filename
}

// ContentDisposition 生成 RFC 5987 头部值，让中文名在现代浏览器里正常下载。
// 纯 ASCII 那一段单独清洗（限长、去引号与控制字符），非 ASCII 走 filename* 转义。
func ContentDisposition(filename string) string {
	filename = strings.NewReplacer(";", "_", ":", "_", "\"", "_").Replace(filename)
	ascii := filename
	if strings.ContainsAny(ascii, "\r\n\x00") || strings.ContainsRune(ascii, utf8.RuneError) {
		ascii = "download"
	}
	if len(ascii) > 60 {
		ascii = ascii[:60]
	}
	ascii = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', '\x00', '"', '\\':
			return '_'
		}
		if r < ' ' || r == 0x7f {
			return '_'
		}
		return r
	}, ascii)
	if ascii == "" {
		ascii = "download"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
		ascii, url.PathEscape(filename))
}

// Write 把行写成带 BOM 的 UTF-8 CSV 流：文本单元格过 EscapeCell，
// 显式标了 Numeric 的原样写。写任何 io.Writer（HTTP 响应、文件、内存缓冲）都可用。
func Write(w io.Writer, rows [][]Cell) error {
	if _, err := w.Write([]byte(UTF8BOM)); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	for _, row := range rows {
		values := make([]string, len(row))
		for i, cell := range row {
			if cell.Numeric {
				values[i] = cell.Value
			} else {
				values[i] = EscapeCell(cell.Value)
			}
		}
		if err := cw.Write(values); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteStrings 是 Write 的常用形态：全部单元格按不可信文本处理。
// 第一行通常是表头。
func WriteStrings(w io.Writer, rows [][]string) error {
	cells := make([][]Cell, len(rows))
	for i, row := range rows {
		cells[i] = make([]Cell, len(row))
		for j, value := range row {
			cells[i][j] = Cell{Value: value}
		}
	}
	return Write(w, cells)
}

// Bytes 返回 CSV 字节（生成归档、写文件、单测断言用）。
func Bytes(rows [][]Cell) ([]byte, error) {
	var buf bytes.Buffer
	if err := Write(&buf, rows); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Filename 返回 "名字_YYYYMMDD_HHMMSS.后缀"，让重复导出不互相覆盖。
func Filename(name, ext string) string {
	return name + "_" + time.Now().Format("20060102_150405") + "." + ext
}
