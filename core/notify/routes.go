// routes.go 是通知中心的 HTTP 面：通知列表/已读、渠道管理（配置加密落库、
// 编辑回填）、偏好开关。
package notify

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/TechFunWay/appforge/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterRoutes 挂通知中心路由并登记重试任务。全部需要登录；数据严格按
// 当前用户过滤。
func RegisterRoutes(auth *gin.RouterGroup, admin *gin.RouterGroup, db *gorm.DB) {
	auth.GET("/notifications", handleList(db))
	auth.PATCH("/notifications/:id/read", handleRead(db))
	auth.GET("/notifications/channels", handleListChannels(db))
	auth.POST("/notifications/channels", handleCreateChannel(db))
	auth.PUT("/notifications/channels/:id", handleUpdateChannel(db))
	auth.DELETE("/notifications/channels/:id", handleDeleteChannel(db))
	auth.GET("/notifications/prefs", handleListPrefs(db))
	auth.PUT("/notifications/prefs", handleUpsertPref(db))
	RegisterRetryJob(db)
}

func handleList(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var rows []Outbox
		if err := db.Where("user_id = ?", c.GetUint("userID")).
			Order("id DESC").Limit(50).Find(&rows).Error; err != nil {
			response.ErrorInternal(c, "读取通知失败")
			return
		}
		response.Success(c, rows)
	}
}

func handleRead(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		result := db.Model(&Outbox{}).
			Where("id = ? AND user_id = ? AND read_at IS NULL", id, c.GetUint("userID")).
			Update("read_at", gorm.Expr("CURRENT_TIMESTAMP"))
		if result.Error != nil {
			response.ErrorInternal(c, "标记已读失败")
			return
		}
		if result.RowsAffected == 0 {
			response.ErrorNotFound(c, "通知不存在或已读")
			return
		}
		response.Success(c, nil)
	}
}

type channelRequest struct {
	Type string `json:"type"`
	Name string `json:"name"`
	// URL 是 webhook 的兼容写法；新接入的渠道统一走 Config 对象。
	URL    string          `json:"url"`
	Config json.RawMessage `json:"config"`
}

// rawConfig 取本次请求的渠道配置：优先 config 对象，其次兼容 url 字段。
func (r channelRequest) rawConfig() ([]byte, error) {
	if len(r.Config) > 0 {
		return r.Config, nil
	}
	if strings.TrimSpace(r.URL) != "" {
		return json.Marshal(imConfig{URL: r.URL})
	}
	return nil, errors.New("config 必填")
}

func handleCreateChannel(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req channelRequest
		if err := c.ShouldBindJSON(&req); err != nil || req.Type == "" {
			response.ErrorBadRequest(c, "请求体不对：type 必填")
			return
		}
		if !channelTypeAllowed(req.Type) {
			response.ErrorBadRequest(c, "不支持的渠道类型："+req.Type)
			return
		}
		raw, err := req.rawConfig()
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		raw, err = validateChannelConfig(req.Type, raw)
		if err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}
		enc, err := sealChannelConfig(db, raw)
		if err != nil {
			response.ErrorInternal(c, "加密渠道配置失败")
			return
		}
		ch := Channel{UserID: c.GetUint("userID"), Type: req.Type, Name: req.Name, ConfigEnc: enc, Enabled: true}
		if err := db.Create(&ch).Error; err != nil {
			response.ErrorInternal(c, "保存渠道失败")
			return
		}
		response.Success(c, channelView(db, ch))
	}
}

func handleUpdateChannel(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req channelRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对")
			return
		}
		var ch Channel
		if err := db.Where("id = ? AND user_id = ?", c.Param("id"), c.GetUint("userID")).
			First(&ch).Error; err != nil {
			response.ErrorNotFound(c, "渠道不存在")
			return
		}
		if len(req.Config) > 0 || strings.TrimSpace(req.URL) != "" {
			raw, err := req.rawConfig()
			if err != nil {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			// 配置里留空的密码/密钥沿用旧值，避免编辑一次就丢凭据。
			if secret, serr := channelSecret(db); serr == nil {
				if oldRaw, oerr := openChannelConfig(db, ch, secret); oerr == nil {
					raw = mergeChannelSecrets(oldRaw, raw)
				}
			}
			raw, err = validateChannelConfig(ch.Type, raw)
			if err != nil {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			enc, err := sealChannelConfig(db, raw)
			if err != nil {
				response.ErrorInternal(c, "加密渠道配置失败")
				return
			}
			ch.ConfigEnc = enc
		}
		ch.Name = req.Name
		if err := db.Save(&ch).Error; err != nil {
			response.ErrorInternal(c, "保存渠道失败")
			return
		}
		response.Success(c, channelView(db, ch))
	}
}

func handleDeleteChannel(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		result := db.Where("id = ? AND user_id = ?", c.Param("id"), c.GetUint("userID")).
			Delete(&Channel{})
		if result.Error != nil {
			response.ErrorInternal(c, "删除渠道失败")
			return
		}
		if result.RowsAffected == 0 {
			response.ErrorNotFound(c, "渠道不存在")
			return
		}
		response.Success(c, nil)
	}
}

// channelView 渠道的对外形态：配置回填，但密码与签名密钥一律打码。
// 密文列不出接口。
func channelView(db *gorm.DB, ch Channel) gin.H {
	view := gin.H{"id": ch.ID, "type": ch.Type, "name": ch.Name, "enabled": ch.Enabled}
	secret, err := channelSecret(db)
	if err == nil {
		if plain, err := openChannelConfig(db, ch, secret); err == nil {
			view["config"] = json.RawMessage(maskChannelConfig(plain))
		}
	}
	return view
}

func handleListChannels(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var rows []Channel
		if err := db.Where("user_id = ?", c.GetUint("userID")).Order("id ASC").Find(&rows).Error; err != nil {
			response.ErrorInternal(c, "读取渠道失败")
			return
		}
		out := make([]gin.H, 0, len(rows))
		for _, ch := range rows {
			out = append(out, channelView(db, ch))
		}
		response.Success(c, out)
	}
}

type prefRequest struct {
	EventKey string `json:"event_key"`
	Channel  string `json:"channel"`
	Enabled  *bool  `json:"enabled"`
}

func handleListPrefs(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var rows []Prefs
		if err := db.Where("user_id = ?", c.GetUint("userID")).Find(&rows).Error; err != nil {
			response.ErrorInternal(c, "读取偏好失败")
			return
		}
		response.Success(c, rows)
	}
}

func handleUpsertPref(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req prefRequest
		if err := c.ShouldBindJSON(&req); err != nil || req.EventKey == "" || req.Channel == "" || req.Enabled == nil {
			response.ErrorBadRequest(c, "请求体不对：event_key、channel、enabled 必填")
			return
		}
		pref := Prefs{UserID: c.GetUint("userID"), EventKey: req.EventKey, Channel: req.Channel, Enabled: *req.Enabled}
		if err := db.Where("user_id = ? AND event_key = ? AND channel = ?", pref.UserID, pref.EventKey, pref.Channel).
			FirstOrCreate(&pref).Error; err != nil {
			response.ErrorInternal(c, "保存偏好失败")
			return
		}
		pref.Enabled = *req.Enabled
		if err := db.Model(&pref).Update("enabled", pref.Enabled).Error; err != nil {
			response.ErrorInternal(c, "保存偏好失败")
			return
		}
		response.Success(c, pref)
	}
}
