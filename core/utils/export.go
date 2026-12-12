// Package utils — export.go 是给 handler 用的**下载薄封装**（CSV / JSON 导出）。
//
// 真正的纯逻辑（BOM、RFC 5987 文件名、公式注入防护、CSV 转义）在 core/export，
// 这样命令行与单元测试不必为了拿这些函数而 import gin。这里只保留
// 「往 gin 上下文上写响应」这一层，函数签名与历史完全一致。
package utils

import (
	"encoding/json"
	"net/http"

	"github.com/TechFunWay/appforge/core/export"

	"github.com/gin-gonic/gin"
)

// CSVCell 是 export.Cell 的别名。保留这个名字是为了既有调用（audit、各应用导出）
// 一行不改；新代码可以直接用 export.Cell。
type CSVCell = export.Cell

// EscapeCSVCell 是 export.EscapeCell 的别名（同上，只为兼容既有调用）。
func EscapeCSVCell(s string) string { return export.EscapeCell(s) }

// WriteCSV 把行（第一行是表头）作为可下载 CSV 写回响应，带 UTF-8 BOM 让 Excel
// 认出中文。全部单元格按不可信文本处理（公式前会加单引号）。
//
//	utils.WriteCSV(c, "notes_2026.csv", [][]string{{"ID", "标题"}, {"1", "hello"}})
//
// 需要「可信数字列保持数值」时用 WriteCSVCells。
func WriteCSV(c *gin.Context, filename string, rows [][]string) {
	_ = WriteCSVStringsTo(c.Writer, filename, rows)
}

// WriteCSVCells 写出可含可信数值单元格的 CSV。写失败只能中止响应；
// 需要观察错误请用 WriteCSVCellsTo（头部一旦发出就没法再改状态码）。
func WriteCSVCells(c *gin.Context, filename string, rows [][]CSVCell) {
	_ = WriteCSVCellsTo(c.Writer, filename, rows)
}

// WriteCSVStringsTo 把纯文本行的 CSV 写进任意 ResponseWriter 并返回错误。
func WriteCSVStringsTo(w http.ResponseWriter, filename string, rows [][]string) error {
	cells := make([][]CSVCell, len(rows))
	for i, row := range rows {
		cells[i] = make([]CSVCell, len(row))
		for j, value := range row {
			cells[i][j] = CSVCell{Value: value}
		}
	}
	return WriteCSVCellsTo(w, filename, cells)
}

// WriteCSVCellsTo 把 CSV（含 BOM 与安全转义）写进任意 ResponseWriter，
// 并返回表头写出、逐行写入与缓冲刷新阶段的错误。
func WriteCSVCellsTo(w http.ResponseWriter, filename string, rows [][]CSVCell) error {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", export.ContentDisposition(export.SafeFilename(filename)))
	w.WriteHeader(http.StatusOK)
	return export.Write(w, rows)
}

// WriteJSONFile 把任意 JSON 值作为可下载文件写回响应（结构化备份/导出的对偶）。
func WriteJSONFile(c *gin.Context, filename string, data interface{}) error {
	payload, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.Header("Content-Disposition", export.ContentDisposition(export.SafeFilename(filename)))
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
	return nil
}

// ExportFilename 返回 "名字_YYYYMMDD_HHMMSS.后缀"，重复导出不会在浏览器下载目录里互相覆盖。
func ExportFilename(name, ext string) string { return export.Filename(name, ext) }
