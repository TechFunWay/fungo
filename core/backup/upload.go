package backup

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/TechFunWay/appforge/core/audit"
	"github.com/TechFunWay/appforge/core/logger"
	"github.com/TechFunWay/appforge/core/response"
)

// maxUploadBytes 是 multipart 请求体（含表单边界等开销）的上限。
// 变量而非常量仅用于测试用小上限覆盖；生产默认保持 256MB。
var maxUploadBytes int64 = 256 << 20

const sqliteHeader = "SQLite format 3\x00"

// handleUploadBackup 校验并保存上传的 SQLite 备份，不改变当前数据库。
// 文件先以不匹配备份名白名单的临时名落盘，通过全部校验后才改为正式备份名。
func handleUploadBackup(db *gorm.DB, dataDir string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadBytes)
		// multipart 大文件可能由 net/http 暂存到系统临时目录，成功和失败都清理。
		defer func() {
			if c.Request.MultipartForm != nil {
				_ = c.Request.MultipartForm.RemoveAll()
			}
		}()

		fileHeader, err := c.FormFile("file")
		if err != nil {
			if isRequestTooLarge(err) {
				response.ErrorBadRequest(c, "备份文件过大（上限 256MB）")
			} else {
				response.ErrorBadRequest(c, "请选择要上传的备份文件（.db）")
			}
			return
		}
		if fileHeader.Size > maxUploadBytes {
			response.ErrorBadRequest(c, "备份文件过大（上限 256MB）")
			return
		}
		if strings.ToLower(filepath.Ext(fileHeader.Filename)) != ".db" {
			response.ErrorBadRequest(c, "只支持 .db 备份文件")
			return
		}

		dir := Dir(dataDir)
		tmp, err := os.CreateTemp(dir, ".upload-*.tmp")
		if err != nil {
			response.ErrorInternal(c, "保存上传文件失败")
			return
		}
		tmpName := tmp.Name()
		// 成功 rename 后旧路径已不存在；其余所有返回路径都删除临时文件。
		defer func() { _ = os.Remove(tmpName) }()

		src, err := fileHeader.Open()
		if err != nil {
			_ = tmp.Close()
			response.ErrorBadRequest(c, "读取上传文件失败")
			return
		}
		// MaxBytesReader 已限制整个请求；这里再限制文件部分，防止异常表单绕过声明大小。
		written, copyErr := io.Copy(tmp, io.LimitReader(src, maxUploadBytes+1))
		_ = src.Close()
		closeErr := tmp.Close()
		if copyErr != nil {
			if isRequestTooLarge(copyErr) {
				response.ErrorBadRequest(c, "备份文件过大（上限 256MB）")
			} else {
				response.ErrorInternal(c, "保存上传文件失败")
			}
			return
		}
		if closeErr != nil {
			response.ErrorInternal(c, "保存上传文件失败")
			return
		}
		if written > maxUploadBytes {
			response.ErrorBadRequest(c, "备份文件过大（上限 256MB）")
			return
		}

		if err := verifyBackupFile(tmpName); err != nil {
			response.ErrorBadRequest(c, "备份校验失败："+err.Error())
			return
		}

		name, err := commitUploadedBackup(tmpName, dir)
		if err != nil {
			response.ErrorInternal(c, "保存备份失败")
			return
		}

		logger.Info("上传备份 %s（原文件名 %s，%d 字节）", name, fileHeader.Filename, fileHeader.Size)
		audit.Log(db, c, "backup_upload", "backup", 0,
			fmt.Sprintf("%s（原文件 %s）", name, fileHeader.Filename))
		response.Success(c, gin.H{"name": name})
	}
}

// commitUploadedBackup 与 Create 共用命名锁，防止同秒上传/创建相互覆盖。
func commitUploadedBackup(tempName, dir string) (string, error) {
	backupNameMu.Lock()
	defer backupNameMu.Unlock()
	name := uniqueBackupName(dir)
	if err := os.Rename(tempName, filepath.Join(dir, name)); err != nil {
		return "", err
	}
	return name, nil
}

func isRequestTooLarge(err error) bool {
	var maxBytesErr *http.MaxBytesError
	return errors.As(err, &maxBytesErr)
}

// verifyBackupFile 依次校验 SQLite 文件头、数据库完整性和 users 表。
// 数据库以只读方式打开，校验本身不会修改待验证文件或产生 WAL。
func verifyBackupFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开备份失败: %w", err)
	}
	head := make([]byte, len(sqliteHeader))
	_, readErr := io.ReadFull(f, head)
	closeErr := f.Close()
	if readErr != nil {
		return fmt.Errorf("读取备份文件头失败: %w", readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("关闭备份文件失败: %w", closeErr)
	}
	if string(head) != sqliteHeader {
		return fmt.Errorf("不是有效的 SQLite 数据库文件")
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("解析备份绝对路径失败: %w", err)
	}
	// url.URL 不能把相对 Path 当成 file 路径（data/source.db 会变成带
	// authority 的 file://data/source.db）。统一转绝对路径，并兼容 Windows 卷名。
	uriPath := filepath.ToSlash(absPath)
	if filepath.VolumeName(absPath) != "" && !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	dsn := (&url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro"}).String()
	probe, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		return fmt.Errorf("打开备份失败: %w", err)
	}
	sqlDB, err := probe.DB()
	if err != nil {
		return fmt.Errorf("获取备份连接失败: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	sqlDB.SetMaxOpenConns(1)

	rows, err := sqlDB.Query("PRAGMA integrity_check")
	if err != nil {
		return fmt.Errorf("完整性检查失败: %w", err)
	}
	var results []string
	for rows.Next() {
		var result string
		if err := rows.Scan(&result); err != nil {
			_ = rows.Close()
			return fmt.Errorf("读取完整性检查结果失败: %w", err)
		}
		results = append(results, result)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("读取完整性检查结果失败: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("关闭完整性检查结果失败: %w", err)
	}
	if len(results) != 1 || results[0] != "ok" {
		return fmt.Errorf("完整性检查未通过: %s", strings.Join(results, "; "))
	}

	var n int
	if err := sqlDB.QueryRow(
		"SELECT count(*) FROM sqlite_master WHERE type='table' AND name='users'",
	).Scan(&n); err != nil {
		return fmt.Errorf("检查备份表结构失败: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("备份中缺少 users 表，不是本应用的数据库备份")
	}
	return nil
}

// uniqueBackupName 使用服务端时间命名；同秒冲突时追加 -N，且不采用原文件名。
func uniqueBackupName(dir string) string {
	base := "backup_" + time.Now().Format("20060102_150405")
	target := base + ".db"
	for i := 1; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, target)); os.IsNotExist(err) {
			return target
		}
		target = fmt.Sprintf("%s-%d.db", base, i)
	}
}
