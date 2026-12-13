package task

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterRoutes 挂任务 HTTP 面。全部需要登录，数据按 user_id 隔离。
func RegisterRoutes(auth *gin.RouterGroup, db *gorm.DB, m *Manager) {
	auth.POST("/tasks", handleCreate(db, m))
	auth.GET("/tasks", handleList(db))
	auth.GET("/tasks/kinds", handleKinds())
	auth.GET("/tasks/:id", handleGet(db))
	auth.POST("/tasks/:id/cancel", handleCancel(m))
	auth.GET("/tasks/:id/download", handleDownload(db, m))
}

type createRequest struct {
	Kind    string          `json:"kind"`
	Title   string          `json:"title"`
	SpaceID uint            `json:"space_id"`
	Payload json.RawMessage `json:"payload"`
}

func handleCreate(db *gorm.DB, m *Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req createRequest
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Kind) == "" {
			response.ErrorBadRequest(c, "请求体不对：kind 必填")
			return
		}
		if _, ok := lookupHandler(req.Kind); !ok {
			response.ErrorBadRequest(c, "未注册的任务类型："+req.Kind)
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = req.Kind
		}
		var payload interface{}
		if len(req.Payload) > 0 {
			payload = req.Payload
		}
		t, err := m.Enqueue(c.GetUint("userID"), req.SpaceID, req.Kind, title, payload)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		response.Success(c, t)
	}
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		q := db.Where("user_id = ?", c.GetUint("userID"))
		if status := strings.TrimSpace(c.Query("status")); status != "" {
			q = q.Where("status = ?", status)
		}
		if kind := strings.TrimSpace(c.Query("kind")); kind != "" {
			q = q.Where("kind = ?", kind)
		}
		limit := 50
		if raw := c.Query("limit"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				limit = n
			}
		}
		if limit > 200 {
			limit = 200
		}
		var rows []Task
		if err := q.Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
			response.ErrorInternal(c, "读取任务失败")
			return
		}
		response.Success(c, rows)
	}
}

func handleKinds() gin.HandlerFunc {
	return func(c *gin.Context) {
		kinds := Registered()
		sort.Strings(kinds)
		response.Success(c, kinds)
	}
}

func handleGet(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseTaskID(c)
		if !ok {
			return
		}
		var t Task
		if err := db.Where("id = ? AND user_id = ?", id, c.GetUint("userID")).First(&t).Error; err != nil {
			response.ErrorNotFound(c, "任务不存在")
			return
		}
		response.Success(c, t)
	}
}

func handleCancel(m *Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseTaskID(c)
		if !ok {
			return
		}
		if err := m.Cancel(c.GetUint("userID"), id); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.ErrorNotFound(c, "任务不存在")
				return
			}
			response.ErrorBadRequest(c, err.Error())
			return
		}
		response.Success(c, nil)
	}
}

func handleDownload(db *gorm.DB, m *Manager) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseTaskID(c)
		if !ok {
			return
		}
		var t Task
		if err := db.Where("id = ? AND user_id = ?", id, c.GetUint("userID")).First(&t).Error; err != nil {
			response.ErrorNotFound(c, "任务不存在")
			return
		}
		if t.Status != StatusSucceeded || t.ResultPath == "" {
			response.ErrorBadRequest(c, "任务还没有可下载的产物")
			return
		}
		safe, err := safeArtifactName(t.ResultPath)
		if err != nil {
			response.ErrorInternal(c, "产物路径不合法")
			return
		}
		full := filepath.Join(m.dir, strconv.FormatUint(uint64(t.ID), 10), safe)
		info, err := os.Stat(full)
		if err != nil || !info.Mode().IsRegular() {
			response.ErrorNotFound(c, "产物不存在或已过期")
			return
		}
		name := t.ResultName
		if name == "" {
			name = safe
		}
		c.FileAttachment(full, name)
	}
}

func parseTaskID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil || id == 0 {
		response.ErrorBadRequest(c, "无效的任务 ID")
		return 0, false
	}
	return uint(id), true
}
