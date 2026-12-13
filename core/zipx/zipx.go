// Package zipx 是业务侧 ZIP 导出薄封装：流式打包、安全文件名、文件数/体积上限。
//
// 为什么不用裸 archive/zip：collect / contract / rental / worklog 都各写过一遍
// 「拼附件包」，重复踩的坑是压缩包内文件名带 ../ 或绝对路径（解压时越界）、
// 同名文件互相覆盖、以及没有上限导致一次导出把内存和磁盘打满。
//
// 用法（HTTP 下载）：
//
//	err := zipx.ServeDownload(c.Writer, "附件包.zip", zipx.Options{},
//	    func(zw *zipx.Writer) error {
//	        for _, item := range items {
//	            if err := zw.AddFile(item.Name, item.AbsPath); err != nil {
//	                return err
//	            }
//	        }
//	        return nil
//	    })
package zipx

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/export"
)

const (
	// DefaultMaxFiles 是单包文件数上限。
	DefaultMaxFiles = 2000
	// DefaultMaxBytes 是单包未压缩总量上限（1 GiB）。
	DefaultMaxBytes int64 = 1 << 30
)

// Options 控制打包上限；零值用默认值。
type Options struct {
	MaxFiles int
	MaxBytes int64
}

func normalize(opts Options) Options {
	if opts.MaxFiles <= 0 {
		opts.MaxFiles = DefaultMaxFiles
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = DefaultMaxBytes
	}
	return opts
}

// Writer 是流式 ZIP 写出器。任何一次写入失败后，后续调用直接返回同一个错误，
// 避免在已损坏的流上继续写。
type Writer struct {
	zw     *zip.Writer
	opts   Options
	names  map[string]bool
	files  int
	bytes  int64
	closed bool
	err    error
}

// New 创建写出器；w 通常是 http.ResponseWriter 或文件。
func New(w io.Writer, opts Options) *Writer {
	return &Writer{
		zw:    zip.NewWriter(w),
		opts:  normalize(opts),
		names: map[string]bool{},
	}
}

// Add 写入一个内存中的文件。
func (w *Writer) Add(name string, data []byte) error {
	return w.AddReader(name, bytes.NewReader(data), int64(len(data)))
}

// AddReader 流式写入一个文件；size 未知时传 -1（仍受总量上限约束）。
func (w *Writer) AddReader(name string, r io.Reader, size int64) error {
	if err := w.ready(); err != nil {
		return err
	}
	w.files++
	if w.files > w.opts.MaxFiles {
		return w.fail(fmt.Errorf("压缩包超过 %d 个文件上限", w.opts.MaxFiles))
	}
	safe, err := SafeName(name)
	if err != nil {
		return w.fail(err)
	}
	safe = w.unique(safe)
	remaining := w.opts.MaxBytes - w.bytes
	if size >= 0 && size > remaining {
		return w.fail(fmt.Errorf("压缩包超过 %d 字节上限", w.opts.MaxBytes))
	}
	header := &zip.FileHeader{Name: safe, Method: zip.Deflate, Modified: time.Now()}
	dst, err := w.zw.CreateHeader(header)
	if err != nil {
		return w.fail(err)
	}
	written, err := io.Copy(dst, io.LimitReader(r, remaining+1))
	w.bytes += written
	if err != nil {
		return w.fail(fmt.Errorf("写入 %s 失败: %w", safe, err))
	}
	if w.bytes > w.opts.MaxBytes {
		return w.fail(fmt.Errorf("压缩包超过 %d 字节上限", w.opts.MaxBytes))
	}
	return nil
}

// AddFile 把磁盘文件流式写进压缩包（不会整文件读进内存）。
func (w *Writer) AddFile(name, filePath string) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return w.fail(fmt.Errorf("读取 %s 失败: %w", name, err))
	}
	if info.IsDir() {
		return w.fail(fmt.Errorf("%s 是目录，不能直接打包", name))
	}
	file, err := os.Open(filePath)
	if err != nil {
		return w.fail(fmt.Errorf("打开 %s 失败: %w", name, err))
	}
	defer file.Close()
	return w.AddReader(name, file, info.Size())
}

// Close 收尾并返回首个错误。
func (w *Writer) Close() error {
	if w.closed {
		return w.err
	}
	w.closed = true
	if err := w.zw.Close(); err != nil && w.err == nil {
		w.err = err
	}
	return w.err
}

func (w *Writer) ready() error {
	if w.closed {
		return fmt.Errorf("压缩包已关闭")
	}
	return w.err
}

func (w *Writer) fail(err error) error {
	if w.err == nil {
		w.err = err
	}
	return w.err
}

// unique 处理同名条目：第二个开始改成「名字 (2).ext」，不让文件互相覆盖。
func (w *Writer) unique(name string) string {
	if !w.names[name] {
		w.names[name] = true
		return name
	}
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if !w.names[candidate] {
			w.names[candidate] = true
			return candidate
		}
	}
}

// SafeName 清洗压缩包内条目名：统一斜杠、拒绝绝对路径与 ../ 越界、
// 去掉 Windows 盘符/数据流冒号。空名与「.」直接拒绝。
func SafeName(raw string) (string, error) {
	name := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("压缩包内文件名含空字节: %s", raw)
	}
	// 绝对路径可能有多个前导斜杠（"//etc/passwd"），剥一个会留下根斜杠；
	// 解压方按 path.Join 拼目录时会直接越界，这里一律拒绝。
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("压缩包内文件名不能是绝对路径: %s", raw)
	}
	if name == "" {
		return "", fmt.Errorf("压缩包内文件名为空")
	}
	if strings.Contains(name, ":") {
		return "", fmt.Errorf("压缩包内文件名不能含冒号: %s", raw)
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("压缩包内文件名越界: %s", raw)
	}
	return clean, nil
}

// ServeDownload 直接向 HTTP 响应写一个 ZIP 下载；fill 负责决定放哪些文件。
// 返回错误时响应头可能已经发出，调用方只应记日志，不要再写 JSON。
func ServeDownload(w http.ResponseWriter, filename string, opts Options, fill func(*Writer) error) error {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", export.ContentDisposition(export.SafeFilename(filename)))
	writer := New(w, opts)
	if err := fill(writer); err != nil {
		_ = writer.Close()
		return err
	}
	return writer.Close()
}
