package sysconfig

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TechFunWay/fungo/core/database"
)

func generateJWTSecret() (string, error) {
	b := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("generate JWT secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// InitDefaultConfigs seeds one row per registered system-scope config.
// Existing rows are never touched, so admin edits survive restarts.
func InitDefaultConfigs(db *gorm.DB) error {
	for _, def := range ListConfigs(ScopeSystem) {
		value := def.DefaultValue()
		if def.Key == "jwt_secret" {
			var err error
			value, err = generateJWTSecret()
			if err != nil {
				return err
			}
		}
		// 默认值也按类型规范化：多选/JSON 等类型注册时写错默认值要在这里暴露，
		// 而不是等管理员打开页面看到一个存不进库的初始值。
		normalized, err := Normalize(def, value)
		if err != nil {
			return fmt.Errorf("sysconfig: 配置 %q 的默认值不合法: %w", def.Key, err)
		}
		row := database.SystemConfig{UserID: 0, Key: def.Key, Value: normalized, Public: def.Public}
		if err := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "key"}},
			DoNothing: true,
		}).Create(&row).Error; err != nil {
			return err
		}
		// Public 是代码侧属性，不是管理员可改字段：已有行要跟随注册定义同步，
		// 否则新版本把配置改为私有后，老库 public=true 仍会从公开接口泄露。
		var stored database.SystemConfig
		if err := db.Where(map[string]interface{}{"user_id": 0, "key": def.Key}).First(&stored).Error; err != nil {
			return err
		}
		if stored.Public != def.Public {
			if err := db.Model(&database.SystemConfig{}).Where("id = ?", stored.ID).
				UpdateColumn("public", def.Public).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func GetPublicConfigs(db *gorm.DB) (map[string]string, error) {
	var configs []database.SystemConfig
	if err := db.Where(map[string]interface{}{"user_id": 0, "public": true}).Find(&configs).Error; err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for _, c := range configs {
		// 以当前注册定义为真源与数据库 public 列取交集：未注册的旧 key、
		// 已改为非公开或内部项的配置都不能从公开接口暴露。
		def, ok := GetConfigDef(c.Key)
		if !ok || def.Scope != ScopeSystem || !def.Public || def.Internal {
			continue
		}
		result[c.Key] = c.Value
	}
	return result, nil
}

func GetSystemConfigs(db *gorm.DB) (map[string]string, error) {
	var configs []database.SystemConfig
	if err := db.Where("user_id = ?", 0).Find(&configs).Error; err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for _, c := range configs {
		if isInternalKey(c.Key) {
			continue
		}
		result[c.Key] = c.Value
	}
	return result, nil
}

func GetUserConfigs(db *gorm.DB, userID uint) (map[string]string, error) {
	var configs []database.SystemConfig
	if err := db.Where("user_id = ?", userID).Find(&configs).Error; err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for _, c := range configs {
		result[c.Key] = c.Value
	}
	return result, nil
}

func GetConfig(db *gorm.DB, key string, userID uint) (string, error) {
	var config database.SystemConfig
	// map 条件由 GORM 按方言给列名加引号：key 是 MySQL 保留字，
	// 裸写 "key = ?" 在 MySQL 上直接 1064（本轮真机实测），反引号写法在 PG 上又必炸。
	if err := db.Where(map[string]interface{}{"user_id": userID, "key": key}).First(&config).Error; err != nil {
		return "", err
	}
	return config.Value, nil
}

func UpdateConfig(db *gorm.DB, key string, value string, userID uint) error {
	config := database.SystemConfig{UserID: userID, Key: key, Value: value}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Create(&config).Error
}

// ConfigMeta is the API view of a registered config definition joined with
// its effective value.
type ConfigMeta struct {
	Key         string      `json:"key"`
	Scope       Scope       `json:"scope"`
	Type        ValueType   `json:"type"`
	Value       string      `json:"value"`
	Default     string      `json:"default"`
	Public      bool        `json:"public"`
	Group       string      `json:"group"`
	Sort        int         `json:"sort"`
	Label       string      `json:"label"`
	Description string      `json:"description"`
	Options     []string    `json:"options,omitempty"`
	Min         *int        `json:"min,omitempty"`
	Max         *int        `json:"max,omitempty"`
	JSONMode    string      `json:"json_mode,omitempty"`
	JSONFields  []JSONField `json:"json_fields,omitempty"`
}

// ConfigGroup 是配置分组的展示信息：分组名 + 组内条目数。
// 前端按返回顺序渲染分区标题，不再自己硬编码分组清单。
type ConfigGroup struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// ConfigMetaResponse 是 meta 接口的返回体：items 按 Sort、Key 排好，
// groups 按首次出现顺序汇总，两边顺序一致。
type ConfigMetaResponse struct {
	Items  []ConfigMeta  `json:"items"`
	Groups []ConfigGroup `json:"groups"`
}

// BuildConfigGroups 按 metas 的出现顺序汇总分组；metas 必须已经排好序。
func BuildConfigGroups(metas []ConfigMeta) []ConfigGroup {
	groups := make([]ConfigGroup, 0, 4)
	index := make(map[string]int, 4)
	for _, meta := range metas {
		if at, ok := index[meta.Group]; ok {
			groups[at].Count++
			continue
		}
		index[meta.Group] = len(groups)
		groups = append(groups, ConfigGroup{Name: meta.Group, Count: 1})
	}
	return groups
}

func buildConfigMeta(def ConfigDef, value string) ConfigMeta {
	return ConfigMeta{
		Key:         def.Key,
		Scope:       def.Scope,
		Type:        def.Type,
		Value:       value,
		Default:     def.DefaultValue(),
		Public:      def.Public,
		Group:       def.Group,
		Sort:        def.Sort,
		Label:       def.Label,
		Description: def.Description,
		Options:     def.Options,
		Min:         def.Min,
		Max:         def.Max,
		JSONMode:    def.JSONMode,
		JSONFields:  def.JSONFields,
	}
}
