// Package task 是异步任务内核件：任务落库、后台执行、进度、取消、产物下载与过期清理。
//
// 典型用法（导出报表、打包数据、批量导入）：
//
//	task.Register("export.bills", func(ctx context.Context, run *task.Run) error {
//	    for i, row := range rows {
//	        if err := ctx.Err(); err != nil { return err } // 响应取消
//	        run.Progress(i*100/len(rows), "生成中")
//	    }
//	    return run.WriteArtifact("bills.xlsx", data)
//	})
//
// 业务只注册 handler 与发起任务；HTTP 面（列表、取消、下载）由本件统一提供。
package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/feature"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/model"
	"github.com/TechFunWay/fungo/core/scheduler"

	"gorm.io/gorm"
)

// 任务状态。
const (
	StatusPending   = "pending"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCanceled  = "canceled"
)

// Task 是一条异步任务记录。Payload 是发起方给的 JSON 参数，
// ResultPath/ResultName 是产物在任务目录内的文件名。
type Task struct {
	ID         uint       `gorm:"primarykey" json:"id"`
	UserID     uint       `gorm:"index;not null" json:"user_id"`
	SpaceID    uint       `gorm:"index" json:"space_id"`
	Kind       string     `gorm:"size:40;not null;index" json:"kind"`
	Title      string     `gorm:"size:200" json:"title"`
	Status     string     `gorm:"size:20;not null;index" json:"status"`
	Progress   int        `gorm:"default:0" json:"progress"`
	Message    string     `gorm:"type:text" json:"message"`
	Payload    string     `gorm:"type:text" json:"-"`
	ResultPath string     `gorm:"size:255" json:"result_path,omitempty"`
	ResultName string     `gorm:"size:200" json:"result_name,omitempty"`
	Error      string     `gorm:"type:text" json:"error,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// Handler 是一个任务执行体。必须定期检查 ctx.Err() 以响应取消。
type Handler func(ctx context.Context, run *Run) error

// Run 是 handler 的执行现场。
type Run struct {
	Task    *Task
	DB      *gorm.DB
	Dir     string // 任务产物目录（已创建）
	Payload []byte // 发起时的 JSON 参数
	m       *Manager
}

// Progress 更新进度（0-100）与提示文案。
func (r *Run) Progress(percent int, message string) {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	r.m.update(r.Task.ID, map[string]interface{}{"progress": percent, "message": message})
}

// WriteArtifact 把产物写到任务目录并登记为可下载文件。
func (r *Run) WriteArtifact(name string, data []byte) error {
	safe, err := safeArtifactName(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return fmt.Errorf("创建产物目录失败: %w", err)
	}
	if err := os.WriteFile(filepath.Join(r.Dir, safe), data, 0o600); err != nil {
		return fmt.Errorf("写入产物失败: %w", err)
	}
	r.m.update(r.Task.ID, map[string]interface{}{"result_path": safe, "result_name": safe})
	return nil
}

// Options 是任务管理器的可调参数。
type Options struct {
	Workers   int
	QueueSize int
	Retention time.Duration
}

func (o Options) withDefaults() Options {
	if o.Workers <= 0 {
		o.Workers = 2
	}
	if o.QueueSize <= 0 {
		o.QueueSize = 64
	}
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	return o
}

// Manager 负责队列、执行、取消与状态落库。
type Manager struct {
	db   *gorm.DB
	dir  string
	opts Options

	queue  chan uint
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	runMu   sync.Mutex
	running map[uint]context.CancelFunc
}

// NewManager 创建任务管理器；Start 之前不会执行任务。
func NewManager(db *gorm.DB, dataDir string, opts Options) *Manager {
	opts = opts.withDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		db: db, dir: filepath.Join(dataDir, "tasks"), opts: opts,
		queue: make(chan uint, opts.QueueSize), ctx: ctx, cancel: cancel,
		running: map[uint]context.CancelFunc{},
	}
}

// Start 恢复上次中断的任务并启动 worker。
func (m *Manager) Start() {
	m.recoverInterrupted()
	for i := 0; i < m.opts.Workers; i++ {
		m.wg.Add(1)
		go m.worker()
	}
}

// Stop 取消所有执行中的任务并等待 worker 退出。
func (m *Manager) Stop() {
	m.cancel()
	m.runMu.Lock()
	for _, cancel := range m.running {
		cancel()
	}
	m.runMu.Unlock()
	m.wg.Wait()
}

func (m *Manager) worker() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case id := <-m.queue:
			m.runOne(id)
		}
	}
}

func (m *Manager) recoverInterrupted() {
	if err := m.db.Model(&Task{}).
		Where("status IN ?", []string{StatusRunning, StatusPending}).
		Updates(map[string]interface{}{
			"status": StatusFailed, "error": "服务重启中断，请重新发起",
			"finished_at": time.Now(),
		}).Error; err != nil {
		logger.Error("task: 恢复中断任务失败: %v", err)
	}
}

// Enqueue 创建并排队一个任务。未知 kind 与队列满都会返回错误。
func (m *Manager) Enqueue(userID, spaceID uint, kind, title string, payload interface{}) (*Task, error) {
	if _, ok := lookupHandler(kind); !ok {
		return nil, fmt.Errorf("未注册的任务类型：%s", kind)
	}
	var raw string
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("任务参数不是合法 JSON: %w", err)
		}
		raw = string(b)
	}
	t := &Task{UserID: userID, SpaceID: spaceID, Kind: kind, Title: title,
		Status: StatusPending, Payload: raw}
	if err := m.db.Create(t).Error; err != nil {
		return nil, fmt.Errorf("创建任务失败: %w", err)
	}
	select {
	case m.queue <- t.ID:
	default:
		m.update(t.ID, map[string]interface{}{
			"status": StatusFailed, "error": "任务队列已满，请稍后重试", "finished_at": time.Now(),
		})
		return t, errors.New("任务队列已满，请稍后重试")
	}
	return t, nil
}

// Cancel 取消当前用户的任务：待执行直接标记取消，执行中通知 handler。
func (m *Manager) Cancel(userID, taskID uint) error {
	for attempt := 0; attempt < 3; attempt++ {
		var t Task
		if err := m.db.Where("id = ? AND user_id = ?", taskID, userID).First(&t).Error; err != nil {
			return err
		}
		switch t.Status {
		case StatusPending, StatusRunning:
			// 按读到的原状态做条件更新，避免把并发中刚变成 running 的任务
			// 直接改 canceled 却没通知 handler context。
			res := m.db.Model(&Task{}).
				Where("id = ? AND user_id = ? AND status = ?", taskID, userID, t.Status).
				Updates(map[string]interface{}{
					"status": StatusCanceled, "message": "已取消", "finished_at": time.Now(),
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				continue
			}
			// worker 在认领前就已把 cancel 注册进 running（见 runOne），
			// 因此只要这次条件更新命中，就能拿到对应的 cancel 并终止 handler。
			m.runMu.Lock()
			cancel := m.running[taskID]
			m.runMu.Unlock()
			if cancel != nil {
				cancel()
			}
			return nil
		default:
			return fmt.Errorf("任务已结束，不能取消")
		}
	}
	return fmt.Errorf("任务状态变化过快，请稍后重试")
}

func (m *Manager) runOne(id uint) {
	var t Task
	if err := m.db.First(&t, id).Error; err != nil {
		return
	}
	if t.Status != StatusPending {
		return
	}
	// 先创建 ctx 并登记 cancel，再原子认领状态：保证任何时刻 status=running
	// 的任务都能被 Cancel 找到 cancel 函数。
	ctx, cancel := context.WithCancel(m.ctx)
	m.runMu.Lock()
	if _, exists := m.running[id]; exists {
		m.runMu.Unlock()
		cancel()
		return
	}
	m.running[id] = cancel
	m.runMu.Unlock()
	defer func() {
		cancel()
		m.runMu.Lock()
		delete(m.running, id)
		m.runMu.Unlock()
	}()
	// 原子认领，避免取消与 worker 同时改状态。
	now := time.Now()
	res := m.db.Model(&Task{}).
		Where("id = ? AND status = ?", id, StatusPending).
		Updates(map[string]interface{}{"status": StatusRunning, "started_at": now, "progress": 0})
	if res.Error != nil || res.RowsAffected == 0 {
		return
	}
	if err := m.db.First(&t, id).Error; err != nil {
		return
	}
	if ctx.Err() != nil {
		// 认领前后被取消（或服务正在停止），不再执行 handler。
		m.finish(id, StatusFailed, "服务停止或已取消，任务未执行")
		return
	}
	handler, ok := lookupHandler(t.Kind)
	if !ok {
		m.finish(id, StatusFailed, "任务类型未注册："+t.Kind)
		return
	}
	dir := filepath.Join(m.dir, fmt.Sprint(id))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		m.finish(id, StatusFailed, "创建任务目录失败")
		return
	}
	run := &Run{Task: &t, DB: m.db, Dir: dir, Payload: []byte(t.Payload), m: m}
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("任务执行 panic: %v", r)
			}
		}()
		return handler(ctx, run)
	}()

	// handler 自己可能已经调过 Cancel，状态以库里为准。
	var current Task
	if err := m.db.First(&current, id).Error; err == nil && current.Status == StatusCanceled {
		return
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		m.finish(id, StatusCanceled, "已取消")
	case err != nil:
		m.finish(id, StatusFailed, err.Error())
	default:
		m.finish(id, StatusSucceeded, "已完成")
	}
}

func (m *Manager) finish(id uint, status, message string) {
	fields := map[string]interface{}{
		"status": status, "message": message, "finished_at": time.Now(),
	}
	if status == StatusFailed {
		fields["error"] = message
	}
	m.updateResult(id, fields)
}

func (m *Manager) update(id uint, fields map[string]interface{}) {
	if err := m.db.Model(&Task{}).Where("id = ?", id).Updates(fields).Error; err != nil {
		logger.Error("task: 更新任务 %d 失败: %v", id, err)
	}
}

// updateResult 只更新仍在执行/待执行的任务，结束态不被覆盖。
func (m *Manager) updateResult(id uint, fields map[string]interface{}) error {
	return m.db.Model(&Task{}).
		Where("id = ? AND status IN ?", id, []string{StatusPending, StatusRunning}).
		Updates(fields).Error
}

// ---- handler 注册表 ----

var (
	handlerMu sync.RWMutex
	handlers  = map[string]Handler{}
	kindRE    = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,39}$`)
)

// Register 注册一种任务类型。kind 只允许小写字母、数字、点、下划线与短横线，
// 重复注册直接 panic（装配错误当场炸）。
func Register(kind string, handler Handler) {
	if !kindRE.MatchString(kind) {
		panic("task.Register: 非法任务类型 " + kind)
	}
	if handler == nil {
		panic("task.Register: handler 不能为空")
	}
	handlerMu.Lock()
	defer handlerMu.Unlock()
	if _, exists := handlers[kind]; exists {
		panic("task.Register: 任务类型重复注册 " + kind)
	}
	handlers[kind] = handler
}

// Registered 返回已注册的任务类型快照。
func Registered() []string {
	handlerMu.RLock()
	defer handlerMu.RUnlock()
	out := make([]string, 0, len(handlers))
	for kind := range handlers {
		out = append(out, kind)
	}
	return out
}

func lookupHandler(kind string) (Handler, bool) {
	handlerMu.RLock()
	defer handlerMu.RUnlock()
	h, ok := handlers[kind]
	return h, ok
}

// ---- 默认管理器与可插拔件 ----

var (
	mgrMu sync.RWMutex
	mgr   *Manager
)

func setManager(m *Manager) {
	mgrMu.Lock()
	mgr = m
	mgrMu.Unlock()
}

func currentManager() *Manager {
	mgrMu.RLock()
	defer mgrMu.RUnlock()
	return mgr
}

func init() {
	database.RegisterModels(&Task{})
	model.Register(model.Spec{Table: "tasks", Owner: "task", Bundle: model.BundleAdvisory, Comment: "异步任务"})
	feature.Register(feature.Feature{
		ID:   "task",
		Name: "异步任务",
		Mount: func(ctx *feature.Context) {
			// 双入口会给直连与网关各建一套路由，Mount 因此执行两次；
			// 任务管理器与清理任务只能有一份，已有管理器时只补挂路由。
			m := currentManager()
			if m == nil {
				m = NewManager(ctx.DB, ctx.DataDir, Options{})
				setManager(m)
				m.Start()
				scheduler.Register(scheduler.Job{
					Name:  "task_cleanup",
					Daily: "04:10",
					Run:   func() { cleanup(ctx.DB, m.dir, m.opts.Retention) },
				})
			}
			RegisterRoutes(ctx.Auth, ctx.DB, m)
		},
		Shutdown: func(ctx *feature.Context) {
			if m := currentManager(); m != nil {
				m.Stop()
			}
		},
	})
}

// cleanup 删除超过保留期的结束任务与产物目录。
func cleanup(db *gorm.DB, dir string, retention time.Duration) {
	cutoff := time.Now().Add(-retention)
	var expired []Task
	if err := db.Where("status IN ? AND updated_at < ?",
		[]string{StatusSucceeded, StatusFailed, StatusCanceled}, cutoff).
		Limit(200).Find(&expired).Error; err != nil {
		logger.Error("task: 查询过期任务失败: %v", err)
		return
	}
	for _, t := range expired {
		if err := os.RemoveAll(filepath.Join(dir, fmt.Sprint(t.ID))); err != nil {
			logger.Warn("task: 删除任务产物失败 %d: %v", t.ID, err)
			continue
		}
		if err := db.Delete(&Task{}, t.ID).Error; err != nil {
			logger.Error("task: 删除任务记录失败 %d: %v", t.ID, err)
		}
	}
}

func safeArtifactName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("产物文件名不能为空")
	}
	base := filepath.Base(name)
	if base != name || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return "", errors.New("产物文件名不合法")
	}
	if len([]rune(base)) > 120 {
		return "", errors.New("产物文件名过长")
	}
	return base, nil
}
