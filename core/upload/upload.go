package upload

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// MaxUploadSize is the default largest accepted upload (bytes).
const MaxUploadSize = 20 << 20 // 20 MiB

// PrivateDir 是上传根目录下保留给「必须经鉴权下载路由读取」的私有文件子目录名
// （如 core/attachment 登记的附件）。ServeUpload 永远不会静态服务这个目录，
// 直接 GET /uploads/<PrivateDir>/... 一律 404；私有文件只能由模块自己的鉴权路由读取。
const PrivateDir = "_private"

// ErrInvalidFile 表示用户上传的文件不合格（类型/大小/空文件），HTTP 层应回 400。
var ErrInvalidFile = errors.New("上传文件不合格")

// invalidFileError 把友好文案与「用户输入错误」分类分开：
// errors.Is 能判成 ErrInvalidFile，Error() 又只返回给用户看的那句话。
type invalidFileError struct{ message string }

func (e invalidFileError) Error() string { return e.message }
func (e invalidFileError) Unwrap() error { return ErrInvalidFile }

func invalidFile(format string, args ...interface{}) error {
	return invalidFileError{message: fmt.Sprintf(format, args...)}
}

// Profile 决定允许上传的文件类型：
//   - image：只收 JPEG/PNG/GIF/WebP（默认，与历史行为一致）；
//   - document：常见文档、表格、压缩包、音视频与图片白名单；
//   - all：除可执行/脚本/网页类扩展名外都放行。
type Profile string

const (
	ProfileImage    Profile = "image"
	ProfileDocument Profile = "document"
	ProfileAll      Profile = "all"
)

// Options 是上传入口的配置。
type Options struct {
	MaxSize int64
	Profile Profile
}

// OptionsFor 把命令行/环境变量里的档位与 MB 上限转成 Options。
// 未知档位按 image 处理，上限非正数回退 20MB。
func OptionsFor(profile string, maxMB int) Options {
	p := Profile(strings.ToLower(strings.TrimSpace(profile)))
	switch p {
	case ProfileImage, ProfileDocument, ProfileAll:
	default:
		p = ProfileImage
	}
	if maxMB <= 0 {
		maxMB = 20
	}
	return Options{MaxSize: int64(maxMB) << 20, Profile: p}
}

var allowedImageTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// documentExts 是 document 档的白名单；键为小写扩展名。
var documentExts = map[string]bool{
	".pdf": true, ".ofd": true, ".rtf": true,
	".doc": true, ".docx": true, ".odt": true,
	".xls": true, ".xlsx": true, ".ods": true, ".csv": true,
	".ppt": true, ".pptx": true, ".odp": true,
	".txt": true, ".md": true,
	".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true,
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".heic": true,
	".mp4": true, ".mov": true, ".mp3": true, ".wav": true,
}

// dangerousExts 是 all 档也要拦掉的脚本/可执行/网页类扩展名。
var dangerousExts = map[string]bool{
	".html": true, ".htm": true, ".xhtml": true, ".shtml": true,
	".svg": true, ".xml": true,
	".js": true, ".mjs": true, ".cjs": true, ".css": true,
	".php": true, ".phtml": true, ".jsp": true, ".asp": true, ".aspx": true,
	".cgi": true, ".pl": true, ".py": true, ".rb": true, ".go": true, ".ps1": true,
	".sh": true, ".bash": true, ".zsh": true, ".bat": true, ".cmd": true,
	".exe": true, ".dll": true, ".com": true, ".scr": true, ".msi": true,
	".jar": true, ".war": true, ".class": true,
}

func isImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	}
	return false
}

// HandleUpload 保留历史入口：只收图片、20MB。
func HandleUpload(uploadDir string) gin.HandlerFunc {
	return HandleFileUpload(uploadDir, OptionsFor(string(ProfileImage), 20))
}

// SavedFile 是一次落盘结果。Path 是给前端与业务表存的相对地址（/uploads/...）。
type SavedFile struct {
	Path string
	Name string
	Mime string
	Size int64
}

// SaveFile 按档位校验并保存一个 multipart 文件，供上传入口与附件模块共用。
// 返回的错误里，errors.Is(err, ErrInvalidFile) 为真表示用户输入问题（回 400），
// 其余是落盘问题（回 500）。
func SaveFile(uploadDir string, file *multipart.FileHeader, opts Options) (SavedFile, error) {
	return SaveFileTo(uploadDir, "", file, opts)
}

// SaveFileTo 与 SaveFile 相同，但把文件落到 uploadDir 下指定的子目录（如 PrivateDir）
// 再按日期分目录；SavedFile.Path 仍以 /uploads/ 开头并带上该子目录段，
// 这样调用方自己的鉴权下载路由可以按同一路径映射回磁盘。
func SaveFileTo(uploadDir, subdir string, file *multipart.FileHeader, opts Options) (SavedFile, error) {
	subdir, err := cleanSubdir(subdir)
	if err != nil {
		return SavedFile{}, err
	}
	if opts.MaxSize <= 0 {
		opts.MaxSize = MaxUploadSize
	}
	if opts.Profile == "" {
		opts.Profile = ProfileImage
	}
	if file.Size > opts.MaxSize {
		return SavedFile{}, invalidFile("文件过大（最大 %d MB）", opts.MaxSize>>20)
	}
	if file.Size <= 0 {
		return SavedFile{}, invalidFile("文件不能为空")
	}

	src, err := file.Open()
	if err != nil {
		return SavedFile{}, invalidFile("读取文件失败")
	}
	header := make([]byte, 512)
	n, readErr := src.Read(header)
	src.Close()
	if readErr != nil && n == 0 {
		return SavedFile{}, invalidFile("读取文件失败")
	}
	contentType := http.DetectContentType(header[:n])

	ext, err := acceptFile(opts.Profile, file.Filename, contentType)
	if err != nil {
		return SavedFile{}, invalidFile("%s", err.Error())
	}

	now := time.Now()
	datePath := filepath.Join(
		fmt.Sprintf("%04d", now.Year()),
		fmt.Sprintf("%02d", now.Month()),
		fmt.Sprintf("%02d", now.Day()),
	)
	dir := filepath.Join(uploadDir, filepath.FromSlash(subdir), datePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return SavedFile{}, fmt.Errorf("创建上传目录失败: %w", err)
	}

	filename := uuid.New().String() + ext
	savePath := filepath.Join(dir, filename)
	source, err := file.Open()
	if err != nil {
		return SavedFile{}, invalidFile("读取文件失败")
	}
	defer source.Close()
	target, err := os.Create(savePath)
	if err != nil {
		return SavedFile{}, fmt.Errorf("保存上传文件失败: %w", err)
	}
	written, copyErr := io.Copy(target, source)
	closeErr := target.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(savePath)
		if copyErr != nil {
			return SavedFile{}, fmt.Errorf("保存上传文件失败: %w", copyErr)
		}
		return SavedFile{}, fmt.Errorf("保存上传文件失败: %w", closeErr)
	}

	relativePath := "/uploads/" + path.Join(subdir, strings.ReplaceAll(datePath, "\\", "/"), filename)
	return SavedFile{Path: relativePath, Name: file.Filename, Mime: contentType, Size: written}, nil
}

// cleanSubdir 规范化 SaveFileTo 的子目录：只允许相对 uploadDir 的普通路径段，
// 拒绝绝对路径、.. 越界、NUL 与 Windows 盘符冒号。
func cleanSubdir(raw string) (string, error) {
	value := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if value == "" {
		return "", nil
	}
	if strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("上传子目录不合法")
	}
	clean := path.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || strings.Contains(clean, ":") {
		return "", fmt.Errorf("上传子目录不合法")
	}
	return clean, nil
}

// HandleFileUpload 按档位收文件。图片档用内容嗅探决定扩展名；
// 文档档以扩展名白名单为准，并额外拦掉 content-type 明确是网页/svg 的载荷。
func HandleFileUpload(uploadDir string, opts Options) gin.HandlerFunc {
	if opts.MaxSize <= 0 {
		opts.MaxSize = MaxUploadSize
	}
	if opts.Profile == "" {
		opts.Profile = ProfileImage
	}
	maxRequest := opts.MaxSize + (1 << 20)

	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxRequest)
		file, err := c.FormFile("file")
		if err != nil {
			response.ErrorBadRequest(c, "请上传文件")
			return
		}
		saved, err := SaveFile(uploadDir, file, opts)
		if err != nil {
			if errors.Is(err, ErrInvalidFile) {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			response.ErrorInternal(c, "保存文件失败")
			return
		}
		response.Success(c, gin.H{"path": saved.Path})
	}
}

// acceptFile 返回落盘使用的扩展名（含点）。
func acceptFile(profile Profile, filename, contentType string) (string, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch profile {
	case ProfileImage:
		sniffed, ok := allowedImageTypes[contentType]
		if !ok {
			return "", fmt.Errorf("仅支持 JPEG、PNG、GIF 或 WebP 图片")
		}
		return sniffed, nil

	case ProfileDocument:
		if !documentExts[ext] {
			return "", fmt.Errorf("不支持的文件类型：%s", ext)
		}
		if isUnsafeContentType(contentType) {
			return "", fmt.Errorf("不允许上传网页或 SVG 文件")
		}
		return ext, nil

	case ProfileAll:
		if ext == "" {
			return "", fmt.Errorf("文件必须有扩展名")
		}
		if dangerousExts[ext] {
			return "", fmt.Errorf("不允许上传可执行或脚本文件：%s", ext)
		}
		if isUnsafeContentType(contentType) {
			return "", fmt.Errorf("不允许上传网页或 SVG 文件")
		}
		return ext, nil
	}
	return "", fmt.Errorf("未知上传档位")
}

// mediaTypeOf 取 Content-Type 的媒体类型（去掉 charset 等参数并转小写）。
// http.DetectContentType 对文本类总是带 "; charset=utf-8"，不能直接整串比较。
func mediaTypeOf(contentType string) string {
	value := strings.TrimSpace(contentType)
	if parsed, _, err := mime.ParseMediaType(value); err == nil {
		return strings.ToLower(parsed)
	}
	if idx := strings.IndexByte(value, ';'); idx >= 0 {
		value = value[:idx]
	}
	return strings.ToLower(strings.TrimSpace(value))
}

// isUnsafeContentType 拦截网页、SVG/XML 类可执行/可脚本化载荷。
func isUnsafeContentType(contentType string) bool {
	switch mediaTypeOf(contentType) {
	case "text/html", "application/xhtml+xml", "image/svg+xml", "text/xml", "application/xml":
		return true
	}
	return false
}

// ServeUpload 静态服务上传目录：图片内联，其余文件强制 attachment，
// 避免浏览器把上传的文档当页面执行。
func ServeUpload(uploadDir string) gin.HandlerFunc {
	root, err := filepath.Abs(uploadDir)
	if err != nil {
		root = uploadDir
	}
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
		// Clean the request path against "/" first so any ".." segments are
		// collapsed before joining — this prevents path traversal out of root.
		rel := filepath.Clean("/" + c.Param("filepath"))
		// 私有子目录（附件等需鉴权下载的文件）永远不静态服务；
		// 路径段按大小写不敏感比较，避免 macOS/Windows 文件系统上的大小写绕过。
		relative := strings.TrimPrefix(rel, string(os.PathSeparator))
		if first := strings.SplitN(filepath.ToSlash(relative), "/", 2)[0]; strings.EqualFold(first, PrivateDir) {
			c.Status(http.StatusNotFound)
			return
		}
		fullPath := filepath.Join(root, rel)

		// Defense in depth: ensure the lexical path stays inside the root.
		if fullPath != root && !strings.HasPrefix(fullPath, root+string(os.PathSeparator)) {
			c.Status(http.StatusNotFound)
			return
		}
		// A lexical check alone does not stop symlinks. Resolve both ends and
		// require a regular file still contained by the resolved upload root.
		resolvedRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		resolved, err := filepath.EvalSymlinks(fullPath)
		if err != nil || (resolved != resolvedRoot && !strings.HasPrefix(resolved, resolvedRoot+string(os.PathSeparator))) {
			c.Status(http.StatusNotFound)
			return
		}
		// 符号链接解析后再兜一道：解析结果不能落进私有子目录。
		resolvedPrivate := filepath.Join(resolvedRoot, PrivateDir)
		if resolved == resolvedPrivate || strings.HasPrefix(resolved, resolvedPrivate+string(os.PathSeparator)) {
			c.Status(http.StatusNotFound)
			return
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			c.Status(http.StatusNotFound)
			return
		}

		if !isImageExt(filepath.Ext(resolved)) {
			c.Header("Content-Disposition",
				fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(resolved)))
		}
		c.File(resolved)
	}
}
