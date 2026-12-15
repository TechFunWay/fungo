// Package attachment 是通用附件登记与鉴权下载：core/upload 负责落盘，本包负责
// 「附件记录 + 归属 + 权限 + 清理入口」。
//
// 为什么不把附件塞进业务表：账单、合同、搜集、租务都在重复「路径 + 原名 + 大小 +
// 归属 + 谁上传」这一组列，且各自写下载鉴权。归到一个登记表后，业务只要给
// owner_type/owner_id，列表、下载、删除与清理都走同一套。
//
// 用法：
//
//	opts := attachment.Options{
//	    UploadDir: cfg.UploadDir,
//	    Profile:   upload.ProfileDocument,
//	    Authorize: func(c *gin.Context, ownerType string, ownerID uint, item *attachment.Attachment) bool {
//	        return canAccessBill(c, ownerID)
//	    },
//	}
//	attachment.RegisterRoutes(authGroup, db, opts)
//
// 不传 Authorize 时是「个人附件」语义：上传随便传，列表只看到自己传的，
// 下载/删除只允许上传者本人。团队共享附件请显式实现 Authorize。
//
// 删除附件只删记录并返回路径，文件交给 core/filegc 延迟删除：
//
//	removed, _ := attachment.DeleteByOwner(db, "bill", id)
//	_ = filegc.Enqueue(db, removed...)
package attachment

import (
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/export"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/upload"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	// DefaultMaxPerOwner 是单个业务对象默认最多挂多少个附件。
	DefaultMaxPerOwner = 20
	// publicPrefix 是上传目录对外的固定前缀（与 core/upload 的返回一致）。
	publicPrefix = "/uploads/"
)

// Attachment 是一条附件记录。Path 是相对上传根目录的公开路径（/uploads/...）。
type Attachment struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	OwnerType string    `gorm:"size:40;not null;index:idx_attachment_owner,priority:1" json:"owner_type"`
	OwnerID   uint      `gorm:"not null;index:idx_attachment_owner,priority:2" json:"owner_id"`
	UserID    uint      `gorm:"index" json:"user_id"`
	Path      string    `gorm:"size:500;not null" json:"path"`
	Name      string    `gorm:"size:200;not null" json:"name"`
	Mime      string    `gorm:"size:120" json:"mime"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 固定表名。
func (Attachment) TableName() string { return "attachments" }

// Options 是附件模块的配置。
type Options struct {
	// UploadDir 是上传根目录，必填（与 core/upload 用同一个目录）。
	UploadDir string
	// Profile 是允许的附件档位，默认 document（文档/图片/压缩包，拦脚本）。
	Profile upload.Profile
	// MaxSize 是单文件上限，默认 upload.MaxUploadSize。
	MaxSize int64
	// MaxPerOwner 是单个业务对象的附件数量上限，默认 20。
	MaxPerOwner int
	// Authorize 判定当前用户能否读写某归属的附件；item 为 nil 表示上传前判定。
	// 不给时退化为「个人附件」：只看得到、删得掉自己上传的。
	Authorize func(c *gin.Context, ownerType string, ownerID uint, item *Attachment) bool
}

// Input 是替换附件时的一项（Path 由上传接口返回，Name 是展示原名）。
type Input struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// 业务错误。
var (
	ErrInvalidOwner       = errors.New("附件归属不合法")
	ErrInvalidPath        = errors.New("附件路径不合法")
	ErrTooMany            = errors.New("附件数量超过上限")
	ErrAttachmentNotFound = errors.New("附件不存在")
	ErrUploadDirMissing   = errors.New("附件上传目录未配置")
)

func normalize(opts Options) Options {
	opts.UploadDir = strings.TrimSpace(opts.UploadDir)
	if opts.Profile == "" {
		opts.Profile = upload.ProfileDocument
	}
	if opts.MaxSize <= 0 {
		opts.MaxSize = upload.MaxUploadSize
	}
	if opts.MaxPerOwner <= 0 {
		opts.MaxPerOwner = DefaultMaxPerOwner
	}
	return opts
}

// Save 保存一个上传文件并登记成附件（归属 owner_type/owner_id）。
func Save(db *gorm.DB, opts Options, userID uint, ownerType string, ownerID uint, file *multipart.FileHeader) (*Attachment, error) {
	opts = normalize(opts)
	if opts.UploadDir == "" {
		return nil, ErrUploadDirMissing
	}
	ownerType = strings.TrimSpace(ownerType)
	if ownerType == "" || ownerID == 0 {
		return nil, ErrInvalidOwner
	}
	var count int64
	if err := db.Model(&Attachment{}).Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).Count(&count).Error; err != nil {
		return nil, err
	}
	if count >= int64(opts.MaxPerOwner) {
		return nil, ErrTooMany
	}
	// 附件必须落在静态 /uploads 路由不服务的私有子目录，只能经本包的鉴权下载路由读取。
	saved, err := upload.SaveFileTo(opts.UploadDir, upload.PrivateDir, file, upload.Options{MaxSize: opts.MaxSize, Profile: opts.Profile})
	if err != nil {
		return nil, err
	}
	row := &Attachment{
		OwnerType: ownerType, OwnerID: ownerID, UserID: userID,
		Path: saved.Path, Name: cleanName(saved.Name, saved.Path),
		Mime: saved.Mime, Size: saved.Size,
	}
	if err := db.Create(row).Error; err != nil {
		// 记录没落库就把刚写的文件删掉，别留孤儿文件。
		if full, pathErr := diskPath(opts.UploadDir, saved.Path); pathErr == nil {
			os.Remove(full)
		}
		return nil, err
	}
	return row, nil
}

// List 按归属列出附件（按 ID 升序）。
func List(db *gorm.DB, ownerType string, ownerID uint) ([]Attachment, error) {
	ownerType = strings.TrimSpace(ownerType)
	if ownerType == "" || ownerID == 0 {
		return nil, ErrInvalidOwner
	}
	var rows []Attachment
	err := db.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).Order("id ASC").Find(&rows).Error
	return rows, err
}

// Get 按 ID 取一条附件。
func Get(db *gorm.DB, id uint) (*Attachment, error) {
	var row Attachment
	if err := db.First(&row, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAttachmentNotFound
		}
		return nil, err
	}
	return &row, nil
}

// Delete 删除一条附件记录，返回它的公开路径（文件交给 filegc 延迟删）。
func Delete(db *gorm.DB, id uint) (string, error) {
	row, err := Get(db, id)
	if err != nil {
		return "", err
	}
	if err := db.Delete(&Attachment{}, id).Error; err != nil {
		return "", err
	}
	return row.Path, nil
}

// DeleteByOwner 删除某归属下的全部附件，返回全部公开路径。
func DeleteByOwner(db *gorm.DB, ownerType string, ownerID uint) ([]string, error) {
	rows, err := List(db, ownerType, ownerID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(rows))
	for _, row := range rows {
		paths = append(paths, row.Path)
	}
	if err := db.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).Delete(&Attachment{}).Error; err != nil {
		return nil, err
	}
	return paths, nil
}

// Replace 用给定集合替换某归属的附件，返回被移除的旧路径。
// 新旧集合里都有的路径不会出现在返回值里（文件还被引用着，不能删）。
func Replace(db *gorm.DB, opts Options, userID uint, ownerType string, ownerID uint, items []Input) ([]string, error) {
	opts = normalize(opts)
	ownerType = strings.TrimSpace(ownerType)
	if ownerType == "" || ownerID == 0 {
		return nil, ErrInvalidOwner
	}
	if len(items) > opts.MaxPerOwner {
		return nil, ErrTooMany
	}
	var removed []string
	err := db.Transaction(func(tx *gorm.DB) error {
		var old []Attachment
		if err := tx.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).Find(&old).Error; err != nil {
			return err
		}
		oldByPath := make(map[string]Attachment, len(old))
		for _, row := range old {
			oldByPath[row.Path] = row
		}
		kept := map[string]bool{}
		rows := make([]Attachment, 0, len(items))
		for _, item := range items {
			public, err := canonicalPath(item.Path)
			if err != nil {
				return err
			}
			if kept[public] {
				continue
			}
			full, err := diskPath(opts.UploadDir, public)
			if err != nil {
				return err
			}
			info, err := os.Stat(full)
			if err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("%w: 附件文件不存在", ErrInvalidPath)
			}
			if info.Size() <= 0 || info.Size() > opts.MaxSize {
				return fmt.Errorf("%w: 附件大小不合法", ErrInvalidPath)
			}
			mimeType, err := sniffFileMIME(full)
			if err != nil {
				return fmt.Errorf("%w: 附件文件不可读", ErrInvalidPath)
			}
			kept[public] = true
			row := Attachment{
				OwnerType: ownerType, OwnerID: ownerID, UserID: userID,
				Path: public, Name: cleanName(item.Name, public),
				Mime: mimeType, Size: info.Size(),
			}
			// 复用的旧路径保留原来的 MIME 与大小，换名字/排序不丢信息。
			if prev, ok := oldByPath[public]; ok {
				row.Mime = prev.Mime
				row.Size = prev.Size
			}
			rows = append(rows, row)
		}
		for _, row := range old {
			if !kept[row.Path] {
				removed = append(removed, row.Path)
			}
		}
		if err := tx.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).Delete(&Attachment{}).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Create(&rows).Error
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// sniffFileMIME 读文件头 512 字节嗅探真实 MIME（与 core/upload 同一口径）。
func sniffFileMIME(full string) (string, error) {
	file, err := os.Open(full)
	if err != nil {
		return "", err
	}
	defer file.Close()
	header := make([]byte, 512)
	n, err := file.Read(header)
	if err != nil && n == 0 {
		return "", err
	}
	return http.DetectContentType(header[:n]), nil
}

// ServeFile 是鉴权下载处理器；找不到文件与越界路径一律 404，不泄露目录结构。
func ServeFile(db *gorm.DB, opts Options) gin.HandlerFunc {
	opts = normalize(opts)
	return func(c *gin.Context) {
		id, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的附件 ID")
			return
		}
		row, err := Get(db, id)
		if err != nil {
			writeError(c, err)
			return
		}
		if !allowed(c, opts, row.OwnerType, row.OwnerID, row) {
			response.ErrorForbidden(c, "没有权限访问这个附件")
			return
		}
		full, err := diskPath(opts.UploadDir, row.Path)
		if err != nil {
			response.ErrorNotFound(c, "附件文件不存在")
			return
		}
		file, err := os.Open(full)
		if err != nil {
			response.ErrorNotFound(c, "附件文件不存在")
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || info.IsDir() {
			response.ErrorNotFound(c, "附件文件不存在")
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
		c.Header("Cache-Control", "private, max-age=300")
		if isImage(row.Mime, row.Path) {
			c.Header("Content-Type", contentType(row.Mime, row.Path))
			c.Header("Content-Disposition", "inline")
		} else {
			// 非图片统一按二进制下载，避免上传的文档被浏览器当页面执行。
			c.Header("Content-Type", "application/octet-stream")
			c.Header("Content-Disposition", export.ContentDisposition(row.Name))
		}
		http.ServeContent(c.Writer, c.Request, row.Name, info.ModTime(), file)
	}
}

// RegisterRoutes 挂附件路由（挂在认证组下）：
//
//	POST   /attachments            multipart：file + owner_type + owner_id
//	GET    /attachments?owner_type=&owner_id=
//	GET    /attachments/:id/file
//	DELETE /attachments/:id
func RegisterRoutes(group *gin.RouterGroup, db *gorm.DB, opts Options) {
	opts = normalize(opts)
	group.POST("/attachments", handleUpload(db, opts))
	group.GET("/attachments", handleList(db, opts))
	group.GET("/attachments/:id/file", ServeFile(db, opts))
	group.DELETE("/attachments/:id", handleDelete(db, opts))
}

func handleUpload(db *gorm.DB, opts Options) gin.HandlerFunc {
	maxRequest := opts.MaxSize + (1 << 20)
	return func(c *gin.Context) {
		if opts.UploadDir == "" {
			response.ErrorInternal(c, ErrUploadDirMissing.Error())
			return
		}
		// 先限请求体再解析表单：multipart 会被框架先落临时文件，
		// 等 SaveFile 再判大小，磁盘可能已经被超大数据包写满。
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxRequest)
		ownerType := strings.TrimSpace(c.PostForm("owner_type"))
		ownerID, err := parseUint(c.PostForm("owner_id"))
		if err != nil || ownerType == "" || ownerID == 0 {
			response.ErrorBadRequest(c, "owner_type 与 owner_id 必填")
			return
		}
		if !allowed(c, opts, ownerType, ownerID, nil) {
			response.ErrorForbidden(c, "没有权限给这个对象添加附件")
			return
		}
		file, err := c.FormFile("file")
		if err != nil {
			response.ErrorBadRequest(c, "请上传文件")
			return
		}
		row, err := Save(db, opts, c.GetUint("userID"), ownerType, ownerID, file)
		if err != nil {
			switch {
			case errors.Is(err, ErrTooMany):
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
			case errors.Is(err, upload.ErrInvalidFile), errors.Is(err, ErrInvalidOwner), errors.Is(err, ErrUploadDirMissing):
				response.ErrorBadRequest(c, err.Error())
			default:
				response.ErrorInternal(c, "保存附件失败")
			}
			return
		}
		response.Success(c, row)
	}
}

func handleList(db *gorm.DB, opts Options) gin.HandlerFunc {
	return func(c *gin.Context) {
		ownerType := strings.TrimSpace(c.Query("owner_type"))
		ownerID, err := parseUint(c.Query("owner_id"))
		if err != nil || ownerType == "" || ownerID == 0 {
			response.ErrorBadRequest(c, "owner_type 与 owner_id 必填")
			return
		}
		query := db.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID)
		if opts.Authorize != nil {
			if !opts.Authorize(c, ownerType, ownerID, nil) {
				response.ErrorForbidden(c, "没有权限查看这个对象的附件")
				return
			}
		} else {
			// 个人附件默认语义：只列自己上传的。
			query = query.Where("user_id = ?", c.GetUint("userID"))
		}
		var rows []Attachment
		if err := query.Order("id ASC").Find(&rows).Error; err != nil {
			response.ErrorInternal(c, "读取附件失败")
			return
		}
		response.Success(c, gin.H{"items": rows})
	}
}

func handleDelete(db *gorm.DB, opts Options) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := parseID(c.Param("id"))
		if err != nil {
			response.ErrorBadRequest(c, "无效的附件 ID")
			return
		}
		row, err := Get(db, id)
		if err != nil {
			writeError(c, err)
			return
		}
		if !allowed(c, opts, row.OwnerType, row.OwnerID, row) {
			response.ErrorForbidden(c, "没有权限删除这个附件")
			return
		}
		removed, err := Delete(db, id)
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, gin.H{"removed": removed})
	}
}

func allowed(c *gin.Context, opts Options, ownerType string, ownerID uint, item *Attachment) bool {
	if opts.Authorize != nil {
		return opts.Authorize(c, ownerType, ownerID, item)
	}
	if item == nil {
		// 默认语义：任何人都可以给对象传自己的附件，但看不到别人的。
		return true
	}
	return item.UserID == c.GetUint("userID")
}

// canonicalPath 把上传路径统一成 /uploads/<相对路径>，并拦住越界与盘符。
func canonicalPath(raw string) (string, error) {
	value := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if value == "" || strings.ContainsRune(value, 0) {
		return "", ErrInvalidPath
	}
	value = strings.TrimPrefix(value, publicPrefix)
	value = strings.TrimPrefix(value, "/")
	clean := path.Clean(value)
	if clean == "." || clean == "" || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, ":") {
		return "", ErrInvalidPath
	}
	return publicPrefix + clean, nil
}

// diskPath 把公开路径安全地拼到上传根目录下。
func diskPath(uploadDir, publicPath string) (string, error) {
	if strings.TrimSpace(uploadDir) == "" {
		return "", ErrUploadDirMissing
	}
	canonical, err := canonicalPath(publicPath)
	if err != nil {
		return "", err
	}
	relative := strings.TrimPrefix(canonical, publicPrefix)
	root, err := filepath.Abs(uploadDir)
	if err != nil {
		return "", err
	}
	full, err := filepath.Abs(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		return "", err
	}
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return "", ErrInvalidPath
	}
	return full, nil
}

func cleanName(name, fallback string) string {
	value := strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	if idx := strings.LastIndex(value, "/"); idx >= 0 {
		value = value[idx+1:]
	}
	if value == "" {
		value = path.Base(fallback)
	}
	value = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, value)
	runes := []rune(value)
	if len(runes) > 200 {
		runes = runes[:200]
	}
	value = strings.TrimSpace(string(runes))
	if value == "" {
		value = "attachment"
	}
	return value
}

func isImage(mimeType, pathValue string) bool {
	value := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(value, "image/") {
		return true
	}
	switch strings.ToLower(path.Ext(pathValue)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	}
	return false
}

func contentType(mimeType, pathValue string) string {
	if value := strings.TrimSpace(mimeType); value != "" && strings.HasPrefix(value, "image/") {
		return value
	}
	if value := mime.TypeByExtension(strings.ToLower(path.Ext(pathValue))); value != "" {
		return value
	}
	return "application/octet-stream"
}

func parseID(raw string) (uint, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("invalid id")
	}
	id, err := strconv.ParseUint(value, 10, 32)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("invalid id")
	}
	return uint(id), nil
}

func parseUint(raw string) (uint, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("invalid id")
	}
	id, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid id")
	}
	return uint(id), nil
}

func writeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrAttachmentNotFound):
		response.ErrorNotFound(c, err.Error())
	case errors.Is(err, ErrInvalidOwner), errors.Is(err, ErrInvalidPath), errors.Is(err, ErrUploadDirMissing):
		response.ErrorBadRequest(c, err.Error())
	default:
		response.ErrorInternal(c, "操作附件失败")
	}
}

func init() {
	database.RegisterModels(&Attachment{})
	model.Register(model.Spec{Table: "attachments", Owner: "attachment", Bundle: model.BundleAdvisory, Comment: "通用附件登记"})
}
