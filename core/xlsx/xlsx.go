// Package xlsx 是 XLSX 读写的薄封装：读成 [][]string，写成内存字节或文件。
//
// 只做两件事：把表格读成行、把行写成表格。表头映射与逐行校验交给
// core/importer，业务落库由应用自己完成。
//
// 写出时一律按字符串单元格落盘（SetCellStr），因此单元格里的 "=CMD(...)"
// 不会被当成公式；读取时也不计算公式，取到的是存储的文本。
package xlsx

import (
	"fmt"
	"io"
	"os"

	"github.com/xuri/excelize/v2"
)

// DefaultMaxRows 是单次读写默认允许的最大行数，防超大表格把内存打满。
const DefaultMaxRows = 50000

// Options 控制读写行为。
type Options struct {
	// Sheet 指定工作表名；读取时留空取第一张表，写入时留空用 Sheet1。
	Sheet string
	// MaxRows 覆盖默认行数上限（<=0 用 DefaultMaxRows）。
	MaxRows int
}

func (o Options) maxRows() int {
	if o.MaxRows > 0 {
		return o.MaxRows
	}
	return DefaultMaxRows
}

// ReadRows 从 r 读取 XLSX 的第一张表（或 Options.Sheet 指定的表）。
func ReadRows(r io.Reader, opts Options) ([][]string, error) {
	f, err := excelize.OpenReader(r)
	if err != nil {
		return nil, fmt.Errorf("打开 XLSX 失败: %w", err)
	}
	defer f.Close()
	return readSheet(f, opts)
}

// ReadFile 从路径读取 XLSX。
func ReadFile(path string, opts Options) ([][]string, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("打开 XLSX 失败: %w", err)
	}
	defer f.Close()
	return readSheet(f, opts)
}

func readSheet(f *excelize.File, opts Options) ([][]string, error) {
	sheet := opts.Sheet
	if sheet == "" {
		sheets := f.GetSheetList()
		if len(sheets) == 0 {
			return nil, fmt.Errorf("XLSX 里没有工作表")
		}
		sheet = sheets[0]
	}
	if _, err := f.GetSheetIndex(sheet); err != nil {
		return nil, fmt.Errorf("工作表不存在：%s", sheet)
	}
	rows, err := f.GetRows(sheet)
	if err != nil {
		return nil, fmt.Errorf("读取工作表失败: %w", err)
	}
	if len(rows) > opts.maxRows() {
		return nil, fmt.Errorf("表格行数 %d 超过上限 %d", len(rows), opts.maxRows())
	}
	return rows, nil
}

// WriteRows 把 rows 写成 XLSX 字节；单元格一律按文本写入，避免公式注入。
func WriteRows(rows [][]string, opts Options) ([]byte, error) {
	if len(rows) > opts.maxRows() {
		return nil, fmt.Errorf("表格行数 %d 超过上限 %d", len(rows), opts.maxRows())
	}
	sheet := opts.Sheet
	f := excelize.NewFile()
	defer f.Close()
	if sheet == "" {
		sheet = "Sheet1"
	} else if sheet != "Sheet1" {
		if err := f.SetSheetName("Sheet1", sheet); err != nil {
			return nil, fmt.Errorf("设置工作表名失败: %w", err)
		}
	}
	for r, row := range rows {
		for c, value := range row {
			cell, err := excelize.CoordinatesToCellName(c+1, r+1)
			if err != nil {
				return nil, fmt.Errorf("计算单元格坐标失败: %w", err)
			}
			if err := f.SetCellStr(sheet, cell, value); err != nil {
				return nil, fmt.Errorf("写入单元格失败: %w", err)
			}
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("生成 XLSX 失败: %w", err)
	}
	return buf.Bytes(), nil
}

// WriteFile 把 rows 写到 path。
func WriteFile(path string, rows [][]string, opts Options) error {
	data, err := WriteRows(rows, opts)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("保存 XLSX 失败: %w", err)
	}
	return nil
}
