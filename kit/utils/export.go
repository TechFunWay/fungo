// Package utils — export.go provides download helpers for handlers that
// expose CSV/JSON exports of their data (audit logs, app records, reports…).
// They set the browser-facing Content-Disposition header so GET endpoints can
// hand the response straight to a file download.
package utils

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const utf8BOM = "\xEF\xBB\xBF"

// contentDisposition builds an RFC 5987 header value so non-ASCII (e.g.
// Chinese) filenames download correctly in modern browsers.
func contentDisposition(filename string) string {
	filename = strings.NewReplacer(
		";", "_",
		":", "_",
		"\"", "_",
	).Replace(filename)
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
		if r < ' ' || r == '\x7f' {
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

// safeDownloadFilename prevents header and path injection while keeping the
// browser-facing filename useful. RFC 5987 escaping happens in contentDisposition.
func safeDownloadFilename(filename string) string {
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

// EscapeCSVCell neutralizes spreadsheet formulas in untrusted text. A single
// quote is prefixed when the first non-whitespace character is =, +, -, or @;
// leading whitespace and tabs are preserved because spreadsheets may ignore them.
// The original value is returned unchanged when no prefix is needed.
func EscapeCSVCell(s string) string {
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

// CSVCell is one CSV value. Numeric must only be set for numbers produced by
// trusted program logic; user-controlled strings must remain text even when
// they happen to look numeric (for example, "-1").
type CSVCell struct {
	Value   string
	Numeric bool
}

// WriteCSV streams rows (first row = header) to the client as a downloadable
// CSV file with a UTF-8 BOM so Excel opens Chinese text correctly.
//
//	utils.WriteCSV(c, "notes_2026.csv", [][]string{{"ID", "标题"}, {"1", "hello"}})
//
// WriteCSV keeps its legacy signature and treats every cell as untrusted text.
// Use WriteCSVCells when trusted numeric cells must remain unescaped.
func WriteCSV(c *gin.Context, filename string, rows [][]string) {
	cells := make([][]CSVCell, len(rows))
	for i, row := range rows {
		cells[i] = make([]CSVCell, len(row))
		for j, value := range row {
			cells[i][j] = CSVCell{Value: value}
		}
	}
	WriteCSVCells(c, filename, cells)
}

// WriteCSVCells streams rows to a downloadable UTF-8 CSV. Text cells are passed
// through EscapeCSVCell; cells explicitly marked Numeric are written verbatim.
// Write failures stop the response. Callers needing to handle them can use
// WriteCSVCellsTo; once headers have been sent an HTTP error cannot be replaced.
func WriteCSVCells(c *gin.Context, filename string, rows [][]CSVCell) {
	_ = WriteCSVCellsTo(c.Writer, filename, rows)
}

// WriteCSVCellsTo writes the same safe CSV representation to an arbitrary
// ResponseWriter and returns BOM, row-write, and buffered flush errors. This is
// useful for handlers and tests that need to observe encoding failures. A UTF-8
// BOM and standard encoding/csv quoting are emitted.
func WriteCSVCellsTo(w http.ResponseWriter, filename string, rows [][]CSVCell) error {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", contentDisposition(safeDownloadFilename(filename)))
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(utf8BOM)); err != nil {
		return err
	}

	cw := csv.NewWriter(w)
	for _, row := range rows {
		values := make([]string, len(row))
		for i, cell := range row {
			if cell.Numeric {
				values[i] = cell.Value
			} else {
				values[i] = EscapeCSVCell(cell.Value)
			}
		}
		if err := cw.Write(values); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteJSONFile streams an arbitrary JSON value as a downloadable file —
// the counterpart of WriteCSV for structured backups/exports.
func WriteJSONFile(c *gin.Context, filename string, data interface{}) error {
	payload, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.Header("Content-Disposition", contentDisposition(safeDownloadFilename(filename)))
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
	return nil
}

// ExportFilename returns "name_YYYYMMDD_HHMMSS.ext" so repeated exports never
// collide in the browser's download folder.
func ExportFilename(name, ext string) string {
	stamp := time.Now().Format("20060102_150405")
	return name + "_" + stamp + "." + ext
}
