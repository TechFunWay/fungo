// templates_db.go：自定义权限模板的可选落库（表 authz_templates）。
//
// 为什么是「可选」：authz 的判定核心保持纯内存零依赖。沿用 businessconfig
// 的教训——不用本件的应用零负担：不在 init() 里自动 RegisterModels，
// 只有应用显式调 authz.RegisterModels()（建议放 init）或调用本文件任何
// 函数（内部兜底 AutoMigrate）时，authz_templates 才会建表。只 import
// core/authz 用守卫的存量应用升级底座后，库里不会凭空多一张表。
//
// GORM tag 的坑（教训见 core/database UpgradeRecord 注释）：唯一索引写在
// tag 里只在这张「全新表、零存量行」上安全——若表已有重复数据，
// AutoMigrate 补建索引会启动即炸。authz_templates 由本文件独占读写，
// Key 唯一索引与业务一一对应，不存在老库回填问题。
//
// 与内存注册表（template.go）的一致性口径：
//   - SaveTemplate 先落库、成功后 ReplaceTemplate 同步内存——库是权威，
//     内存只是渲染缓存；库写失败内存绝不动；
//   - LoadTemplates 在启动 AutoMigrate 之后调用，把库里的模板回灌进内存，
//     管理员在界面改过的模板（库版）覆盖代码里同名的 RegisterTemplate 版本；
//   - 内置模板不落库（Save/Delete 一律拒绝内置键）。
package authz

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/TechFunWay/appforge/core/database"
	"github.com/TechFunWay/appforge/core/logger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AuthzTemplate 是 authz_templates 表的一行。Caps 存登记时的能力键
// JSON 数组文本（旧键保留原样，展开仍由矩阵在读取时做——
// 与成员 permissions 列同构，升级能力清单时不用回刷本表）。
type AuthzTemplate struct {
	ID          uint      `gorm:"primarykey" json:"id"`
	Key         string    `gorm:"size:64;not null;uniqueIndex:idx_authz_templates_key" json:"key"`
	DisplayName string    `gorm:"size:100;not null" json:"display_name"`
	Caps        string    `gorm:"type:text;not null" json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TableName 固定表名（不带应用前缀——authz_templates 是底座自有表，
// 与 spaces / space_members 同一档口径；每应用各持一个库文件，互不冲突）。
func (AuthzTemplate) TableName() string { return "authz_templates" }

// modelsOnce 保证 database.RegisterModels 只执行一次
// （RegisterModels 显式调用与 ensureTemplateTable 兜底都会触发）。
var modelsOnce sync.Once

// RegisterModels 把 authz_templates 表登记进底座 AutoMigrate 名单。
// 应用的 init() 调一次即可（多次调用无副作用）：
//
//	func init() { authz.RegisterModels() }
//
// 不调也没关系：SaveTemplate / DeleteTemplate / LoadTemplates 内部会兜底
// 对当前库 AutoMigrate，忘接线的最大代价只是表建得晚，不会写坏数据。
func RegisterModels() {
	modelsOnce.Do(func() {
		database.RegisterModels(&AuthzTemplate{})
	})
}

// ensureTemplateTable 兜底建表（幂等）。
func ensureTemplateTable(db *gorm.DB) error {
	RegisterModels()
	return db.AutoMigrate(&AuthzTemplate{})
}

// SaveTemplate 保存（新建或按 key 覆盖）一份自定义模板并同步内存注册表。
//
// 调用时机：管理员在界面保存勾选方案、或跨空间克隆出新模板时。
// 与 RegisterTemplate 的区别是带库、可覆盖：同 key 直接更新显示名与能力集
// （upsert 语义，界面「改这个模板」不必先删后建；重试幂等）。
//
// 失败语义：key 撞内置模板 / 形状非法返回校验错误；建表或写入的数据库
// 错误原样返回，并且绝不改内存（内存领先库一步只会多存在一瞬——下次
// LoadTemplates 归位；反过来改内存不落库会丢数据，这条路封死）。
func SaveTemplate(db *gorm.DB, key, displayName string, caps []string) error {
	t, err := compileTemplate(key, displayName, caps)
	if err != nil {
		return err
	}
	if err := ensureTemplateTable(db); err != nil {
		return err
	}
	raw, err := json.Marshal(t.Caps)
	if err != nil {
		return fmt.Errorf("%w：模板 %q 能力键序列化失败 %v", ErrTemplateInvalid, t.Key, err)
	}
	now := time.Now()
	row := AuthzTemplate{Key: t.Key, DisplayName: t.DisplayName, Caps: string(raw), CreatedAt: now, UpdatedAt: now}
	res := db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "key"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"display_name": row.DisplayName,
			"caps":         row.Caps,
			"updated_at":   now,
		}),
	}).Create(&row)
	if res.Error != nil {
		return res.Error
	}
	return ReplaceTemplate(t.Key, t.DisplayName, t.Caps)
}

// DeleteTemplate 删除自定义模板（库 + 内存）。
//
// 失败语义：内置模板报错；库里与内存都没有该 key → 报「不存在」；
// 只存在于一处（如启动后代码 RegisterTemplate、从未落库）也照常清干净。
func DeleteTemplate(db *gorm.DB, key string) error {
	if IsBuiltinTemplate(key) {
		return fmt.Errorf("%w：%s", ErrTemplateBuiltin, key)
	}
	if err := ensureTemplateTable(db); err != nil {
		return err
	}
	res := db.Where(map[string]interface{}{"key": key}).Delete(&AuthzTemplate{})
	if res.Error != nil {
		return res.Error
	}
	_, inMemory := GetTemplate(key)
	if res.RowsAffected == 0 && !inMemory {
		return fmt.Errorf("%w：%s", ErrTemplateNotFound, key)
	}
	removeMemoryTemplate(key)
	return nil
}

// LoadTemplates 启动装配时把库里的自定义模板回灌进内存注册表。
//
// 调用时机：AutoMigrate 之后、路由开始服务之前（应用在自己的 Migrate
// 钩子或 main 里调一次即可）。返回 (成功回灌数, 错误)；只有建表/查询
// 本身失败才返回错误。
//
// 行为：库里合法的行覆盖内存同 key 模板（管理员改过的以库为准）；
// 脏行（caps 不是合法 JSON 数组、键形状非法、撞内置键）跳过并记 WARN——
// 一条坏数据不拖垮整个模板表（与「脏 permissions 跟随角色默认」同一哲学）。
func LoadTemplates(db *gorm.DB) (int, error) {
	if err := ensureTemplateTable(db); err != nil {
		return 0, err
	}
	var rows []AuthzTemplate
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		return 0, err
	}
	loaded := 0
	for _, r := range rows {
		var caps []string
		if r.Caps != "" {
			if err := json.Unmarshal([]byte(r.Caps), &caps); err != nil {
				logger.Warn("authz: 模板 %q 的 caps 无法解析，已跳过该行: %v", r.Key, err)
				continue
			}
		}
		if err := ReplaceTemplate(r.Key, r.DisplayName, caps); err != nil {
			logger.Warn("authz: 模板 %q 非法（键名损坏或撞内置键），已跳过该行: %v", r.Key, err)
			continue
		}
		loaded++
	}
	return loaded, nil
}

// removeMemoryTemplate 静默移除（DeleteTemplate 专用：内存有没有都清）。
func removeMemoryTemplate(key string) {
	tplMu.Lock()
	defer tplMu.Unlock()
	delete(tplUser, key)
	for i, k := range tplOrder {
		if k == key {
			tplOrder = append(tplOrder[:i], tplOrder[i+1:]...)
			break
		}
	}
}
