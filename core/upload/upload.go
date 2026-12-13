package upload

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/TechFunWay/appforge/core/response"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// MaxUploadSize is the default largest accepted upload (bytes).
const MaxUploadSize = 20 << 20 // 20 MiB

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
		if file.Size > opts.MaxSize {
			response.ErrorBadRequest(c, fmt.Sprintf("文件过大（最大 %d MB）", opts.MaxSize>>20))
			return
		}
		if file.Size <= 0 {
			response.ErrorBadRequest(c, "文件不能为空")
			return
		}

		src, err := file.Open()
		if err != nil {
			response.ErrorBadRequest(c, "读取文件失败")
			return
		}
		header := make([]byte, 512)
		n, readErr := src.Read(header)
		src.Close()
		if readErr != nil && n == 0 {
			response.ErrorBadRequest(c, "读取文件失败")
			return
		}
		contentType := http.DetectContentType(header[:n])

		ext, err := acceptFile(opts.Profile, file.Filename, contentType)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}

		now := time.Now()
		datePath := filepath.Join(
			fmt.Sprintf("%04d", now.Year()),
			fmt.Sprintf("%02d", now.Month()),
			fmt.Sprintf("%02d", now.Day()),
		)
		dir := filepath.Join(uploadDir, datePath)
		if err := os.MkdirAll(dir, 0755); err != nil {
			response.ErrorInternal(c, "创建目录失败")
			return
		}

		filename := uuid.New().String() + ext
		savePath := filepath.Join(dir, filename)
		if err := c.SaveUploadedFile(file, savePath); err != nil {
			response.ErrorInternal(c, "保存文件失败")
			return
		}

		relativePath := "/uploads/" + strings.ReplaceAll(filepath.Join(datePath, filename), "\\", "/")
		response.Success(c, gin.H{"path": relativePath})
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
		if contentType == "text/html" || contentType == "image/svg+xml" {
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
		if contentType == "text/html" || contentType == "image/svg+xml" {
			return "", fmt.Errorf("不允许上传网页或 SVG 文件")
		}
		return ext, nil
	}
	return "", fmt.Errorf("未知上传档位")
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
