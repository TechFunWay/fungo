package sysconfig

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/TechFunWay/appforge/core/database"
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
		row := database.SystemConfig{UserID: 0, Key: def.Key, Value: value, Public: def.Public}
		if err := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "key"}},
			DoNothing: true,
		}).Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

func GetPublicConfigs(db *gorm.DB) (map[string]string, error) {
	var configs []database.SystemConfig
	if err := db.Where("public = ?", true).Find(&configs).Error; err != nil {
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
	Key         string    `json:"key"`
	Scope       Scope     `json:"scope"`
	Type        ValueType `json:"type"`
	Value       string    `json:"value"`
	Default     string    `json:"default"`
	Public      bool      `json:"public"`
	Group       string    `json:"group"`
	Label       string    `json:"label"`
	Description string    `json:"description"`
	Options     []string  `json:"options,omitempty"`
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
		Label:       def.Label,
		Description: def.Description,
		Options:     def.Options,
	}
}
