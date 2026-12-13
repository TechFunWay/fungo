// Package csvx 是 CSV 读取件：自动处理 BOM 与 GB18030/GBK 编码，输出 [][]string，
// 直接接 core/importer 或业务自己的解析。
//
// 为什么需要它：账单与租务导入拿到的 CSV 常来自微信/支付宝/Excel 导出，
// 中文 Windows 下多是 GB18030 而不是 UTF-8，且常带 BOM。每个应用各写一遍
// 「先试 UTF-8、失败再转 GBK」既重复又容易漏掉 UTF-16 与 NUL 字节检查。
//
//	data, err := os.ReadFile(path)
//	rows, err := csvx.ReadBytes(data, csvx.Options{})
//	result, err := importer.Parse(rows, schema)
package csvx

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

const (
	// DefaultMaxRows 与 core/xlsx 的默认上限一致，防止一个超大文件打满内存。
	DefaultMaxRows = 50000
	defaultComma   = ','
)

// Options 控制读取行为。
type Options struct {
	// Comma 是分隔符，默认逗号；TSV 传 '\t'。
	Comma rune
	// LazyQuotes 允许引号内出现裸露引号（脏导出常见）。
	LazyQuotes bool
	// TrimLeadingSpace 去掉字段前导空格。
	TrimLeadingSpace bool
	// MaxRows 是最多读取行数（含表头），默认 5 万；<=0 用默认值。
	MaxRows int
}

// ReadFile 读文件并按 ReadBytes 的规则解析。
func ReadFile(path string, opts Options) ([][]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 CSV 文件失败: %w", err)
	}
	return ReadBytes(data, opts)
}

// ReadBytes 识别编码并解析 CSV。编码顺序：UTF-8 BOM → UTF-16 BOM →
// 合法 UTF-8 → GB18030。解码后含 NUL 字节视为二进制文件并拒绝。
func ReadBytes(data []byte, opts Options) ([][]string, error) {
	text, err := Decode(data)
	if err != nil {
		return nil, err
	}
	if strings.ContainsRune(text, 0) {
		return nil, fmt.Errorf("文件内容含 NUL 字节，不是文本 CSV")
	}
	opts = normalize(opts)
	reader := csv.NewReader(strings.NewReader(text))
	reader.Comma = opts.Comma
	reader.LazyQuotes = opts.LazyQuotes
	reader.TrimLeadingSpace = opts.TrimLeadingSpace
	reader.FieldsPerRecord = -1

	rows := make([][]string, 0, 64)
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("第 %d 行 CSV 格式不对: %w", len(rows)+1, err)
		}
		rows = append(rows, record)
		if len(rows) > opts.MaxRows {
			return nil, fmt.Errorf("CSV 超过 %d 行上限，请拆分后再导入", opts.MaxRows)
		}
	}
	return rows, nil
}

// Decode 把 CSV 字节转成 UTF-8 文本（保留换行与逗号，只做编码转换）。
func Decode(data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	// UTF-8 BOM
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		return string(data[3:]), nil
	}
	// UTF-16 LE/BE BOM
	if bytes.HasPrefix(data, []byte{0xFF, 0xFE}) {
		return decodeUTF16(data[2:], unicode.LittleEndian)
	}
	if bytes.HasPrefix(data, []byte{0xFE, 0xFF}) {
		return decodeUTF16(data[2:], unicode.BigEndian)
	}
	if utf8.Valid(data) {
		return string(data), nil
	}
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
	if err != nil {
		return "", fmt.Errorf("CSV 编码无法识别（既不是 UTF-8 也不是 GB18030）: %w", err)
	}
	return string(decoded), nil
}

func decodeUTF16(data []byte, order unicode.Endianness) (string, error) {
	decoder := unicode.UTF16(order, unicode.IgnoreBOM).NewDecoder()
	decoded, _, err := transform.Bytes(decoder, data)
	if err != nil {
		return "", fmt.Errorf("UTF-16 解码失败: %w", err)
	}
	return string(decoded), nil
}

func normalize(opts Options) Options {
	if opts.Comma == 0 {
		opts.Comma = defaultComma
	}
	if opts.MaxRows <= 0 {
		opts.MaxRows = DefaultMaxRows
	}
	return opts
}
