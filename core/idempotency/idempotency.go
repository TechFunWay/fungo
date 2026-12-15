// Package idempotency 提供写接口的幂等键中间件：同一个 key + 同一请求只执行一次，
// 重复请求回放第一次的响应；同一 key 换了请求体则返回 409。
//
// 用法（挂在需要幂等的写路由组上）：
//
//	group.Use(idempotency.Middleware(db, idempotency.Options{}))
//	group.POST("/orders", createOrder)
//
// 客户端在请求头带 Idempotency-Key（可配置），建议每次提交生成一个 UUID；
// 重试时沿用同一个 key。只缓存 2xx；4xx/5xx 会释放 key，允许客户端修正后重试。
package idempotency

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/scheduler"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Record 是一次幂等请求的执行记录。
type Record struct {
	ID           uint      `gorm:"primarykey" json:"id"`
	UserID       uint      `gorm:"not null;uniqueIndex:idx_idem_user_key" json:"user_id"`
	Key          string    `gorm:"size:100;not null;uniqueIndex:idx_idem_user_key" json:"key"`
	Method       string    `gorm:"size:10;not null" json:"method"`
	Path         string    `gorm:"size:255;not null" json:"path"`
	RequestHash  string    `gorm:"size:64;not null" json:"request_hash"`
	Status       string    `gorm:"size:20;not null;index" json:"status"`
	StatusCode   int       `json:"status_code"`
	ResponseType string    `gorm:"size:100" json:"response_type"`
	ResponseBody string    `gorm:"type:text" json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	ExpiresAt    time.Time `gorm:"index" json:"expires_at"`
}

// TableName 固定表名；Record 直接落库会被 GORM 推导成 records，和表元数据对不上。
func (Record) TableName() string { return "idempotency_records" }

const (
	recordProcessing = "processing"
	recordSucceeded  = "succeeded"
)

var (
	// ErrKeyConflict 表示同一个幂等键被用于不同请求。
	ErrKeyConflict = errors.New("同一个幂等键不能用于不同的请求")
	// ErrInProgress 表示同键请求仍在处理中。
	ErrInProgress = errors.New("同一请求正在处理中，请稍后重试")
)

// Options 控制幂等中间件行为。
type Options struct {
	// Header 是幂等键请求头，默认 Idempotency-Key。
	Header string
	// TTL 是成功响应的回放有效期，默认 24h。
	TTL time.Duration
	// MaxBodyBytes 参与哈希的请求体上限，超过直接 413，默认 1MiB。
	MaxBodyBytes int64
	// MaxResponseBytes 缓存响应体上限，超过则不缓存（记录删除，允许重试），默认 512KiB。
	MaxResponseBytes int
	// ProcessingTimeout 判断「处理中」记录是否已僵死，默认 5 分钟。
	ProcessingTimeout time.Duration
}

func (o Options) withDefaults() Options {
	if strings.TrimSpace(o.Header) == "" {
		o.Header = "Idempotency-Key"
	}
	if o.TTL <= 0 {
		o.TTL = 24 * time.Hour
	}
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = 1 << 20
	}
	if o.MaxResponseBytes <= 0 {
		o.MaxResponseBytes = 512 << 10
	}
	if o.ProcessingTimeout <= 0 {
		o.ProcessingTimeout = 5 * time.Minute
	}
	return o
}

func init() {
	database.RegisterModels(&Record{})
	model.Register(model.Spec{Table: "idempotency_records", Owner: "idempotency",
		Bundle: model.BundleAdvisory, Comment: "幂等键执行记录"})
	feature.Register(feature.Feature{
		ID:   "idempotency",
		Name: "幂等键",
		Mount: func(ctx *feature.Context) {
			scheduler.Register(scheduler.Job{
				Name:  "idempotency_cleanup",
				Daily: "04:20",
				Run:   func() { Cleanup(ctx.DB, 0) },
			})
		},
	})
}

// Middleware 返回幂等中间件。没有幂等键的请求按原样放行。
func Middleware(db *gorm.DB, opts Options) gin.HandlerFunc {
	opts = opts.withDefaults()
	return func(c *gin.Context) {
		key := strings.TrimSpace(c.GetHeader(opts.Header))
		if key == "" {
			c.Next()
			return
		}
		if len(key) < 8 || len(key) > 100 {
			response.ErrorBadRequest(c, "幂等键长度应为 8~100 个字符")
			c.Abort()
			return
		}
		userID := c.GetUint("userID")
		if userID == 0 {
			// 未认证路由不做幂等：没有稳定的所属人，键会互相串。
			c.Next()
			return
		}
		body, err := readBody(c, opts.MaxBodyBytes)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			c.Abort()
			return
		}
		hash := requestHash(c.Request.Method, c.Request.URL.EscapedPath(), c.Request.URL.RawQuery, body)

		rec, replay, err := claim(db, userID, key, c.Request.Method, c.FullPath(), hash, opts)
		if err != nil {
			if errors.Is(err, ErrKeyConflict) || errors.Is(err, ErrInProgress) {
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
			} else {
				response.ErrorInternal(c, "幂等键处理失败")
			}
			c.Abort()
			return
		}
		if replay != nil {
			c.Header("Content-Type", replay.ResponseType)
			c.Header("Idempotent-Replayed", "true")
			c.Status(replay.StatusCode)
			_, _ = c.Writer.WriteString(replay.ResponseBody)
			c.Abort()
			return
		}

		// 捕获本次响应，成功后落库。
		capture := &captureWriter{ResponseWriter: c.Writer, max: opts.MaxResponseBytes}
		c.Writer = capture
		c.Next()
		// gin.Context 的 Writer 不能 defer 恢复，否则后续中间件看到的是包装器；
		// 这里已到链路末尾，恢复只为不污染复用的 Context。
		c.Writer = capture.ResponseWriter

		status := capture.Status()
		if status >= 200 && status < 300 && !capture.overflow {
			now := time.Now()
			if err := db.Model(&Record{}).Where("id = ?", rec.ID).Updates(map[string]interface{}{
				"status": recordSucceeded, "status_code": status,
				"response_type": capture.Header().Get("Content-Type"),
				"response_body": capture.body.String(), "updated_at": now,
				"expires_at": now.Add(opts.TTL),
			}).Error; err != nil {
				logger.Error("idempotency: 保存响应失败: %v", err)
			}
			return
		}
		// 未成功或响应过大：释放 key，允许重试。
		if err := db.Delete(&Record{}, rec.ID).Error; err != nil {
			logger.Error("idempotency: 释放幂等键失败: %v", err)
		}
	}
}

// claim 原子占用幂等键：新键返回记录；已有成功记录返回回放；冲突返回错误。
func claim(db *gorm.DB, userID uint, key, method, path, hash string, opts Options) (*Record, *Record, error) {
	now := time.Now()
	rec := &Record{
		UserID: userID, Key: key, Method: method, Path: path, RequestHash: hash,
		Status: recordProcessing, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(opts.TTL),
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		err := db.Create(rec).Error
		if err == nil {
			return rec, nil, nil
		}
		lastErr = err
		var existing Record
		if findErr := db.Where(map[string]interface{}{"user_id": userID, "key": key}).First(&existing).Error; findErr == nil {
			if existing.RequestHash != hash {
				return nil, nil, ErrKeyConflict
			}
			switch existing.Status {
			case recordSucceeded:
				return nil, &existing, nil
			case recordProcessing:
				if now.Sub(existing.UpdatedAt) > opts.ProcessingTimeout {
					// 上次处理已僵死（例如进程崩溃），删掉重新占用。
					if delErr := db.Delete(&Record{}, existing.ID).Error; delErr == nil {
						continue
					}
				}
				return nil, nil, ErrInProgress
			}
			return nil, nil, errors.New("幂等记录状态异常，请稍后重试")
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	return nil, nil, fmt.Errorf("占用幂等键失败: %w", lastErr)
}

func readBody(c *gin.Context, max int64) ([]byte, error) {
	if c.Request.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, max+1))
	if err != nil {
		return nil, errors.New("读取请求体失败")
	}
	if int64(len(body)) > max {
		return nil, fmt.Errorf("请求体超过幂等哈希上限（%d 字节）", max)
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

func requestHash(method, path, query string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{'\n'})
	h.Write([]byte(path))
	h.Write([]byte{'\n'})
	h.Write([]byte(query))
	h.Write([]byte{'\n'})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Cleanup 删除过期记录；ttl<=0 用默认 24h。返回删除条数。
func Cleanup(db *gorm.DB, ttl time.Duration) int {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	cutoff := time.Now()
	var rows []Record
	if err := db.Where("expires_at < ?", cutoff).Limit(500).Find(&rows).Error; err != nil {
		logger.Error("idempotency: 查询过期记录失败: %v", err)
		return 0
	}
	if len(rows) == 0 {
		return 0
	}
	ids := make([]uint, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if err := db.Delete(&Record{}, ids).Error; err != nil {
		logger.Error("idempotency: 删除过期记录失败: %v", err)
		return 0
	}
	return len(ids)
}

// captureWriter 捕获响应体用于回放；超过上限只标记 overflow，不阻断原响应。
type captureWriter struct {
	gin.ResponseWriter
	body     bytes.Buffer
	max      int
	overflow bool
}

func (w *captureWriter) Write(b []byte) (int, error) {
	w.capture(b)
	return w.ResponseWriter.Write(b)
}

func (w *captureWriter) WriteString(s string) (int, error) {
	w.capture([]byte(s))
	return w.ResponseWriter.WriteString(s)
}

func (w *captureWriter) capture(b []byte) {
	if w.overflow {
		return
	}
	if w.body.Len()+len(b) > w.max {
		w.overflow = true
		w.body.Reset()
		return
	}
	w.body.Write(b)
}
