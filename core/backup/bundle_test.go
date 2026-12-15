package backup

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TechFunWay/fungo/core/config"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/TechFunWay/fungo/core/version"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// bundleTestEnv 是一套可控的底座数据目录：主库在 <dir>/db/bundle-test.db，
// 上传目录在 <dir>/uploads，整目录能力已打开，进程退出钩子被替换成空操作。
type bundleTestEnv struct {
	t       *testing.T
	dataDir string
	dbPath  string
	uploads string
	db      *gorm.DB
	router  *gin.Engine
	exits   chan struct{}
}

func bundleSetup(t *testing.T) *bundleTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dataDir := t.TempDir()
	dbDir := filepath.Join(dataDir, "db")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dbDir, "bundle-test.db")
	db, err := database.InitDB(dbPath)
	if err != nil {
		t.Fatalf("init db: %v", err)
	}
	if err := database.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := sysconfig.InitDefaultConfigs(db); err != nil {
		t.Fatalf("init configs: %v", err)
	}
	if err := sysconfig.UpdateConfig(db, bundleEnabledKey, "true", 0); err != nil {
		t.Fatalf("enable bundle: %v", err)
	}
	uploads := filepath.Join(dataDir, "uploads")
	if err := os.MkdirAll(uploads, 0o755); err != nil {
		t.Fatal(err)
	}

	env := &bundleTestEnv{t: t, dataDir: dataDir, dbPath: dbPath, uploads: uploads, db: db}
	preserveBundleGlobals(t, dbPath, uploads)
	preserveBundleRegistry(t)

	oldExit := bundleExitHook
	exitCh := make(chan struct{}, 8)
	bundleExitHook = func() {
		select {
		case exitCh <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() { bundleExitHook = oldExit })
	env.exits = exitCh

	router := gin.New()
	RegisterRoutes(router.Group("/api"), db, dataDir)
	env.router = router
	t.Cleanup(func() { _ = database.CloseDB(db) })
	return env
}

// preserveBundleGlobals 记录并恢复 config 与包内运行时依赖，避免测试互相污染。
func preserveBundleGlobals(t *testing.T, dbPath, uploads string) {
	t.Helper()
	oldDBPath, oldUploads := config.C.DBPath, config.C.UploadDir
	oldDB, oldData := dbRef, dataRef
	config.C.DBPath, config.C.UploadDir = dbPath, uploads
	t.Cleanup(func() {
		config.C.DBPath, config.C.UploadDir = oldDBPath, oldUploads
		dbRef, dataRef = oldDB, oldData
	})
}

// preserveBundleRegistry 快照并恢复注册表（目录、必需表、引用规则）。
func preserveBundleRegistry(t *testing.T) {
	t.Helper()
	bundleMetaMu.RLock()
	dirs := append([]BundleDirSpec(nil), bundleRegisteredDirs...)
	tables := append([]string(nil), bundleRegisteredTables...)
	bundleMetaMu.RUnlock()
	bundleReferenceMu.RLock()
	rules := append([]BundleReferenceRule(nil), bundleReferenceList...)
	bundleReferenceMu.RUnlock()
	t.Cleanup(func() {
		bundleMetaMu.Lock()
		bundleRegisteredDirs = append([]BundleDirSpec(nil), dirs...)
		bundleRegisteredTables = append([]string(nil), tables...)
		bundleMetaMu.Unlock()
		bundleReferenceMu.Lock()
		bundleReferenceList = append([]BundleReferenceRule(nil), rules...)
		bundleReferenceMu.Unlock()
	})
}

// writeBundleTestFile 在指定路径写一个文件（自动建父目录），返回写入路径。
func writeBundleTestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// seedBundleMarker 把 site_title 写成标记值，用于验证恢复后库内容回到打包时点。
func seedBundleMarker(t *testing.T, db *gorm.DB, value string) {
	t.Helper()
	if err := sysconfig.UpdateConfig(db, "site_title", value, 0); err != nil {
		t.Fatalf("set marker %q: %v", value, err)
	}
}

func readBundleMarker(t *testing.T, db *gorm.DB) string {
	t.Helper()
	v, err := sysconfig.GetConfig(db, "site_title", 0)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	return v
}

// doBundleRequest 发一个 JSON 请求并返回 recorder。
func doBundleRequest(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

// uploadBundleArchive 把磁盘上的包按 multipart 上传到上传接口。
func uploadBundleArchive(t *testing.T, h http.Handler, path, filename string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/backups/bundle/upload", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

// createBundleViaAPI 走 HTTP 打一个包，返回包名。
func createBundleViaAPI(t *testing.T, env *bundleTestEnv, body string) string {
	t.Helper()
	resp := doBundleRequest(t, env.router, http.MethodPost, "/api/backups/bundle", body)
	if resp.Code != http.StatusOK {
		t.Fatalf("打包接口返回 %d: %s", resp.Code, resp.Body.String())
	}
	var payload struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v body=%s", err, resp.Body.String())
	}
	if !bundleNamePattern.MatchString(payload.Data.Name) {
		t.Fatalf("包名不合规: %q", payload.Data.Name)
	}
	return payload.Data.Name
}

// assertNoBundleScratch 断言打包/恢复过程没有在工作目录留下暂存或事务残留。
func assertNoBundleScratch(t *testing.T, dataDir string) {
	t.Helper()
	for _, pattern := range []string{".bundle-stage-*", ".bundle-restore-*"} {
		matches, err := filepath.Glob(filepath.Join(dataDir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Fatalf("%s 有残留: %v", pattern, matches)
		}
	}
	for _, pattern := range []string{".bundle-work-*", ".bundle-upload-*"} {
		matches, err := filepath.Glob(filepath.Join(Dir(dataDir), pattern))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Fatalf("%s 有残留: %v", pattern, matches)
		}
	}
}

// fileSHA256 计算磁盘文件的 SHA256（与包内清单同算法，可逐字节比对）。
func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// rebuildBundleZip 按原样复制归档，同时让 mutate 决定每个条目的去留与内容改写。
// 只用于测试：造出「SHA 被篡改 / 少文件 / 多越界条目」这几类坏包。
func rebuildBundleZip(t *testing.T, archive string, mutate func(name string, content []byte) (bool, []byte)) string {
	t.Helper()
	in, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	dst := filepath.Join(t.TempDir(), "rebuilt.zip")
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	for _, entry := range in.File {
		rc, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		keep, content := mutate(entry.Name, raw)
		if !keep {
			continue
		}
		w, err := zw.Create(entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return dst
}

// ---------- 打包与清单 ----------

func TestBundleCreateManifestFields(t *testing.T) {
	env := bundleSetup(t)
	aPath := writeBundleTestFile(t, filepath.Join(env.uploads, "2026", "12", "a.png"), "alpha-bytes")
	bPath := writeBundleTestFile(t, filepath.Join(env.uploads, "b.bin"), strings.Repeat("x", 4096))
	seedBundleMarker(t, env.db, "packed-marker")

	name := createBundleViaAPI(t, env, "")
	manifest, err := ReadBundleManifest(filepath.Join(Dir(env.dataDir), name))
	if err != nil {
		t.Fatalf("读清单: %v", err)
	}
	if manifest.Format != BundleFormat || manifest.FormatVersion != BundleFormatVersion {
		t.Fatalf("格式字段不符: %+v", manifest)
	}
	if manifest.App.Name != version.AppName || manifest.App.Version == "" {
		t.Fatalf("应用身份不符: %+v", manifest.App)
	}
	if manifest.CreatedAt.IsZero() {
		t.Fatal("created_at 为空")
	}
	wantDBName := filepath.Base(env.dbPath)
	if manifest.Database.FileName != wantDBName {
		t.Fatalf("库文件名 = %q, want %q", manifest.Database.FileName, wantDBName)
	}
	if manifest.Database.Path != "database/"+wantDBName {
		t.Fatalf("库归档路径 = %q", manifest.Database.Path)
	}
	if manifest.Database.IntegrityCheck != "ok" {
		t.Fatalf("integrity_check = %q", manifest.Database.IntegrityCheck)
	}
	if manifest.Database.TableCount < 2 {
		t.Fatalf("表数量 = %d", manifest.Database.TableCount)
	}
	for _, want := range []string{"users", "system_configs"} {
		if !strings.Contains(fmt.Sprint(manifest.Database.RequiredTables), want) {
			t.Fatalf("必备表清单缺 %s: %v", want, manifest.Database.RequiredTables)
		}
	}
	if len(manifest.Trees) != 1 || manifest.Trees[0].Name != "uploads" || manifest.Trees[0].FileCount != 2 {
		t.Fatalf("目录统计不符: %+v", manifest.Trees)
	}
	if len(manifest.Files) != 2 {
		t.Fatalf("文件条目数 = %d", len(manifest.Files))
	}
	byName := map[string]string{"files/uploads/2026/12/a.png": aPath, "files/uploads/b.bin": bPath}
	for _, entry := range manifest.Files {
		disk, ok := byName[entry.Path]
		if !ok {
			t.Fatalf("意外的归档路径: %s", entry.Path)
		}
		if entry.SHA256 != fileSHA256(t, disk) {
			t.Fatalf("%s 的 SHA256 与磁盘不一致", entry.Path)
		}
		stat, err := os.Stat(disk)
		if err != nil || stat.Size() != entry.Size {
			t.Fatalf("%s 大小不符: %+v %v", entry.Path, entry, err)
		}
	}
	if manifest.Database.SHA256 == "" || len(manifest.Database.SHA256) != 64 {
		t.Fatalf("库 SHA256 不合规: %q", manifest.Database.SHA256)
	}
	// 数据包不得混进单库备份的列表与文件名正则。
	if legacy, err := List(env.dataDir); err != nil || len(legacy) != 0 {
		t.Fatalf("单库备份列表被数据包污染: %+v %v", legacy, err)
	}
	items, err := ListBundles(env.dataDir)
	if err != nil || len(items) != 1 || !items[0].ManifestValid {
		t.Fatalf("数据包列表不符: %+v %v", items, err)
	}
}

// ---------- 端到端闭环：打包 → 下载 → 上传 → 恢复 → 重开库数据回来 ----------

func TestBundleEndToEndDownloadUploadRestore(t *testing.T) {
	env := bundleSetup(t)
	aPath := filepath.Join(env.uploads, "2026", "12", "a.png")
	writeBundleTestFile(t, aPath, "original-bytes")
	seedBundleMarker(t, env.db, "packed-marker")

	name := createBundleViaAPI(t, env, "")
	archive := filepath.Join(Dir(env.dataDir), name)

	// 1. 下载：模拟管理员把包拿到本机。
	download := doBundleRequest(t, env.router, http.MethodGet, "/api/backups/bundle/"+name+"/download", "")
	if download.Code != http.StatusOK || !bytes.HasPrefix(download.Body.Bytes(), []byte("PK")) {
		t.Fatalf("下载失败: %d %s", download.Code, download.Body.String())
	}
	localPath := filepath.Join(t.TempDir(), "本地 备份.zip")
	if err := os.WriteFile(localPath, download.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. 破坏现场：改库、改文件、再加一个包里没有的新文件。
	seedBundleMarker(t, env.db, "damaged-after")
	writeBundleTestFile(t, aPath, "changed-bytes")
	newPath := writeBundleTestFile(t, filepath.Join(env.uploads, "new-after-pack.txt"), "should-disappear")
	_ = newPath

	// 3. 删掉服务器上的原包：恢复用的必须是「上传回来的那份」。
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreBundle(env.dataDir, name); err == nil || !strings.Contains(err.Error(), "数据包不存在") {
		t.Fatalf("原包已删还允许恢复: %v", err)
	}

	// 4. 上传（带中文名与空格，服务端必须重命名）
	upload := uploadBundleArchive(t, env.router, localPath, "本地 备份.zip")
	if upload.Code != http.StatusOK {
		t.Fatalf("上传失败: %d %s", upload.Code, upload.Body.String())
	}
	var uploaded struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(upload.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if !bundleNamePattern.MatchString(uploaded.Data.Name) || uploaded.Data.Name == "本地 备份.zip" {
		t.Fatalf("上传后的包名不合规: %q", uploaded.Data.Name)
	}

	// 5. 恢复
	preBundle := restoreBundleViaAPI(t, env, uploaded.Data.Name)
	select {
	case <-env.exits:
	case <-time.After(5 * time.Second):
		t.Fatal("恢复成功后没有安排进程退出")
	}

	// 6. 重开库：数据回到打包时点
	restored, err := database.InitDB(env.dbPath)
	if err != nil {
		t.Fatalf("重开库: %v", err)
	}
	defer database.CloseDB(restored)
	if got := readBundleMarker(t, restored); got != "packed-marker" {
		t.Fatalf("恢复后 site_title = %q, want packed-marker", got)
	}

	// 7. 文件目录一起回来了，且打包之后新增的文件不见了（证明整目录被换过）
	if raw, err := os.ReadFile(aPath); err != nil || string(raw) != "original-bytes" {
		t.Fatalf("uploads 里的文件没有回到打包时点: %q %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(env.uploads, "new-after-pack.txt")); !os.IsNotExist(err) {
		t.Fatalf("打包之后新增的文件仍在，说明目录没被整体换掉: %v", err)
	}

	// 8. 恢复前自动留了整目录快照；现场无残留
	if !bundleNamePattern.MatchString(preBundle) {
		t.Fatalf("恢复前快照名不合规: %q", preBundle)
	}
	if raw, err := os.ReadFile(filepath.Join(Dir(env.dataDir), preBundle)); err != nil || len(raw) == 0 {
		t.Fatalf("恢复前快照不存在或为空: %v", err)
	}
	manifest, err := ReadBundleManifest(filepath.Join(Dir(env.dataDir), preBundle))
	if err != nil {
		t.Fatalf("读恢复前快照清单: %v", err)
	}
	if manifest.Reason != "pre_restore" {
		t.Fatalf("恢复前快照 reason = %q", manifest.Reason)
	}
	assertNoBundleScratch(t, env.dataDir)
}

// restoreBundleViaAPI 调恢复接口并断言成功，返回恢复前快照名。
func restoreBundleViaAPI(t *testing.T, env *bundleTestEnv, name string) string {
	t.Helper()
	resp := doBundleRequest(t, env.router, http.MethodPost, "/api/backups/bundle/"+name+"/restore", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("恢复接口返回 %d: %s", resp.Code, resp.Body.String())
	}
	var payload struct {
		Data struct {
			OK        bool   `json:"ok"`
			PreBundle string `json:"pre_bundle"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Data.OK {
		t.Fatalf("恢复响应 ok=false: %s", resp.Body.String())
	}
	return payload.Data.PreBundle
}

// ---------- 空目录与配置 ----------

func TestBundleEmptyUploadsDir(t *testing.T) {
	env := bundleSetup(t)
	seedBundleMarker(t, env.db, "empty-marker")
	name := createBundleViaAPI(t, env, "")
	manifest, err := ReadBundleManifest(filepath.Join(Dir(env.dataDir), name))
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Trees) != 1 || manifest.Trees[0].FileCount != 0 || manifest.Trees[0].TotalBytes != 0 {
		t.Fatalf("空 uploads 应该是一棵 0 文件的树: %+v", manifest.Trees)
	}
	if len(manifest.Files) != 0 {
		t.Fatalf("空目录不该有文件条目: %+v", manifest.Files)
	}

	// 空包也要能完整恢复一遍：库回来了、目录仍是空。
	seedBundleMarker(t, env.db, "later")
	writeBundleTestFile(t, filepath.Join(env.uploads, "stray.txt"), "stray")
	pre := restoreBundleViaAPI(t, env, name)
	if pre == "" {
		t.Fatal("空包恢复没留快照")
	}
	select {
	case <-env.exits:
	case <-time.After(5 * time.Second):
		t.Fatal("没有安排退出")
	}
	restored, err := database.InitDB(env.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.CloseDB(restored)
	if got := readBundleMarker(t, restored); got != "empty-marker" {
		t.Fatalf("site_title = %q, want empty-marker", got)
	}
	entries, err := os.ReadDir(env.uploads)
	if err != nil {
		t.Fatalf("uploads 目录不存在: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("空包恢复后 uploads 不为空: %+v", entries)
	}
	assertNoBundleScratch(t, env.dataDir)
}

func TestBundleRequestExtraDirs(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.txt"), "aa")
	writeBundleTestFile(t, filepath.Join(env.dataDir, "attachments", "c.txt"), "cc")
	name := createBundleViaAPI(t, env, `{"dirs":["attachments"],"reason":"upgrade"}`)
	manifest, err := ReadBundleManifest(filepath.Join(Dir(env.dataDir), name))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Reason != "upgrade" {
		t.Fatalf("reason = %q", manifest.Reason)
	}
	names := make([]string, 0, len(manifest.Trees))
	for _, tree := range manifest.Trees {
		names = append(names, tree.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "attachments") || !strings.Contains(strings.Join(names, ","), "uploads") {
		t.Fatalf("目录集合不符: %v", names)
	}
}

func TestBundleDisabledByDefault(t *testing.T) {
	r, db, dir := setup(t)
	if bundleEnabled(db) {
		t.Fatal("整目录数据包必须默认关闭")
	}
	def, ok := sysconfig.GetConfigDef(bundleEnabledKey)
	if !ok || def.Default != "false" || def.Group != "备份" {
		t.Fatalf("开关配置不符: %+v %v", def, ok)
	}
	resp := doBundleRequest(t, r, http.MethodGet, "/api/backups/bundle", "")
	if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), bundleEnabledKey) {
		t.Fatalf("关闭时应该 403 并说明开关名: %d %s", resp.Code, resp.Body.String())
	}
	create := doBundleRequest(t, r, http.MethodPost, "/api/backups/bundle", "")
	if create.Code != http.StatusForbidden {
		t.Fatalf("关闭时打包应该 403: %d", create.Code)
	}
	// 既有单库接口行为不变
	legacy := doBundleRequest(t, r, http.MethodGet, "/api/backups", "")
	if legacy.Code != http.StatusOK || !strings.Contains(legacy.Body.String(), `"items"`) {
		t.Fatalf("单库备份接口回归失败: %d %s", legacy.Code, legacy.Body.String())
	}
	// 打开后立即可用（增量能力靠配置）
	if err := sysconfig.UpdateConfig(db, bundleEnabledKey, "true", 0); err != nil {
		t.Fatal(err)
	}
	if !bundleEnabled(db) {
		t.Fatal("开关打开后仍判定为关闭")
	}
	if items, err := ListBundles(dir); err != nil || len(items) != 0 {
		t.Fatalf("空目录列表应为空: %+v %v", items, err)
	}
}

// ---------- 校验：篡改、缺文件、越界 ----------

func TestBundleTamperedSHA256Rejected(t *testing.T) {
	env := bundleSetup(t)
	aPath := writeBundleTestFile(t, filepath.Join(env.uploads, "a.png"), "abcdef")
	seedBundleMarker(t, env.db, "marker-before-tamper")
	name := createBundleViaAPI(t, env, "")
	archive := filepath.Join(Dir(env.dataDir), name)

	// 同长度改一字节：大小对得上，只有 SHA256 能抓到它。
	tampered := rebuildBundleZip(t, archive, func(entryName string, content []byte) (bool, []byte) {
		if entryName != "files/uploads/a.png" {
			return true, content
		}
		flipped := append([]byte(nil), content...)
		flipped[0] = flipped[0] ^ 0xFF
		return true, flipped
	})
	if _, err := verifyBundleArchive(tampered); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("改一个字节必须被 SHA256 抓到: %v", err)
	}
	upload := uploadBundleArchive(t, env.router, tampered, "tampered.zip")
	if upload.Code != http.StatusBadRequest || !strings.Contains(upload.Body.String(), "数据包校验失败") {
		t.Fatalf("篡改包上传应该 400: %d %s", upload.Code, upload.Body.String())
	}

	// 追加一字节：大小先对不上。
	extended := rebuildBundleZip(t, archive, func(entryName string, content []byte) (bool, []byte) {
		if entryName != "files/uploads/a.png" {
			return true, content
		}
		return true, append(append([]byte(nil), content...), '!')
	})
	if _, err := verifyBundleArchive(extended); err == nil || !strings.Contains(err.Error(), "大小与 manifest 不符") {
		t.Fatalf("多一个字节必须被大小校验抓到: %v", err)
	}

	// 篡改主库也一样抓得住。
	tamperedDB := rebuildBundleZip(t, archive, func(entryName string, content []byte) (bool, []byte) {
		if !strings.HasPrefix(entryName, "database/") {
			return true, content
		}
		flipped := append([]byte(nil), content...)
		flipped[len(flipped)-10] = flipped[len(flipped)-10] ^ 0xFF
		return true, flipped
	})
	if _, err := verifyBundleArchive(tamperedDB); err == nil || !strings.Contains(err.Error(), "database/") {
		t.Fatalf("主库篡改必须报错并指出条目: %v", err)
	}

	// 失败路径：不进列表、不留临时文件、库与文件都没被动过。
	if items, err := ListBundles(env.dataDir); err != nil || len(items) != 1 || items[0].Name != name {
		t.Fatalf("坏包进了列表: %+v %v", items, err)
	}
	assertNoBundleScratch(t, env.dataDir)
	if raw, err := os.ReadFile(aPath); err != nil || string(raw) != "abcdef" {
		t.Fatalf("上传坏包竟然改了文件: %q %v", raw, err)
	}
	if err := env.db.Exec("SELECT 1").Error; err != nil {
		t.Fatalf("上传坏包不该关主库: %v", err)
	}
	if got := readBundleMarker(t, env.db); got != "marker-before-tamper" {
		t.Fatalf("site_title 被改动: %q", got)
	}
}

func TestBundleMissingEntryRejected(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.png"), "abcdef")
	writeBundleTestFile(t, filepath.Join(env.uploads, "b.png"), "uvwxyz")
	seedBundleMarker(t, env.db, "marker-entries")
	name := createBundleViaAPI(t, env, "")
	archive := filepath.Join(Dir(env.dataDir), name)

	// 少一个文件（清单里还写着它）：整包必须被拒。
	missing := rebuildBundleZip(t, archive, func(entryName string, content []byte) (bool, []byte) {
		return entryName != "files/uploads/b.png", content
	})
	if _, err := verifyBundleArchive(missing); err == nil || !strings.Contains(err.Error(), "缺少 manifest 声明的条目") {
		t.Fatalf("缺文件必须被拒: %v", err)
	}
	upload := uploadBundleArchive(t, env.router, missing, "missing.zip")
	if upload.Code != http.StatusBadRequest {
		t.Fatalf("缺文件的包上传应该 400: %d %s", upload.Code, upload.Body.String())
	}
	assertNoBundleScratch(t, env.dataDir)
}

func TestBundleTraversalEntryRejected(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "a.png"), "abcdef")
	name := createBundleViaAPI(t, env, "")
	archive := filepath.Join(Dir(env.dataDir), name)

	// 越界条目名：路径校验必须拦住（清单里也没有它）。
	traversal := addBundleEntry(t, archive, "../evil.txt", []byte("evil"))
	if _, err := verifyBundleArchive(traversal); err == nil || !strings.Contains(err.Error(), "归档条目名") {
		t.Fatalf("越界条目必须被拒: %v", err)
	}

	// 路径合法但清单没声明：按「未声明条目」拒。
	undeclared := addBundleEntry(t, archive, "files/uploads/extra.txt", []byte("extra"))
	if _, err := verifyBundleArchive(undeclared); err == nil || !strings.Contains(err.Error(), "未声明") {
		t.Fatalf("清单外条目必须被拒: %v", err)
	}

	// 解包侧独立成防：就算校验被绕过，extract 也不能把文件写到暂存目录之外。
	manifest, err := ReadBundleManifest(archive)
	if err != nil {
		t.Fatal(err)
	}
	staging, err := os.MkdirTemp(t.TempDir(), "stage-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := extractBundleArchive(traversal, staging, manifest); err == nil || !strings.Contains(err.Error(), "归档条目名") {
		t.Fatalf("解包必须拒绝越界条目: %v", err)
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "evil.txt")); err == nil {
		t.Fatal("解包把文件写到了暂存目录外")
	}
}

// addBundleEntry 复制归档并追加一个条目（原 manifest 保持不变），用于造坏包。
func addBundleEntry(t *testing.T, archive, entryName string, content []byte) string {
	t.Helper()
	in, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var manifestRaw []byte
	entries := make([][]byte, 0, len(in.File))
	names := make([]string, 0, len(in.File))
	for _, entry := range in.File {
		rc, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name == BundleManifestPath {
			manifestRaw = raw
			continue
		}
		names = append(names, entry.Name)
		entries = append(entries, raw)
	}
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for i, name := range names {
		e, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Write(entries[i]); err != nil {
			t.Fatal(err)
		}
	}
	e, err := w.Create(entryName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Write(content); err != nil {
		t.Fatal(err)
	}
	m, err := w.Create(BundleManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Write(manifestRaw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "tampered-entry.zip")
	if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return out
}

// ---------- 库内引用与包内文件必须一致 ----------

// 旧版本打的包里没有新模块的表/列，新版本新增的引用规则不能拿"包里没有目录树"
// 把旧备份直接判死：先跳过不存在的表/列，再要求目录树存在。
func TestListBundlesSortsSameSecondSuffixes(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"bundle_20260101_120000.zip",
		"bundle_20260101_120000-1.zip",
		"bundle_20260101_120000-2.zip",
		"bundle_20260101_120000-10.zip",
		"bundle_20260101_130000.zip",
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(Dir(dir), name), []byte("x"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	items, err := ListBundles(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"bundle_20260101_130000.zip",
		"bundle_20260101_120000-10.zip",
		"bundle_20260101_120000-2.zip",
		"bundle_20260101_120000-1.zip",
		"bundle_20260101_120000.zip",
	}
	if len(items) != len(want) {
		t.Fatalf("items = %d, want %d", len(items), len(want))
	}
	for i, name := range want {
		if items[i].Name != name {
			t.Fatalf("order[%d] = %s, want %s", i, items[i].Name, name)
		}
	}
}

func TestBundleRestoreSkipsReferenceRulesForNewerModules(t *testing.T) {
	env := bundleSetup(t)
	seedBundleMarker(t, env.db, "legacy-marker")
	if err := env.db.Exec(`CREATE TABLE legacy_items (id INTEGER PRIMARY KEY)`).Error; err != nil {
		t.Fatal(err)
	}
	// 一条指向旧包不存在的表，一条指向存在表里不存在的列；两者都引用未打包的 attachments 树。
	RegisterBundleReferenceRule(BundleReferenceRule{
		Table: "new_module_files", Column: "file_path", Tree: "attachments",
	})
	RegisterBundleReferenceRule(BundleReferenceRule{
		Table: "legacy_items", Column: "new_col", Tree: "attachments",
	})
	name := createBundleViaAPI(t, env, "")
	pre := restoreBundleViaAPI(t, env, name)
	if pre == "" {
		t.Fatal("旧包恢复不该缺少恢复前快照")
	}
	select {
	case <-env.exits:
	case <-time.After(5 * time.Second):
		t.Fatal("没有安排退出")
	}
}

func TestBundleRestoreRejectsMissingReferencedFile(t *testing.T) {
	env := bundleSetup(t)
	writeBundleTestFile(t, filepath.Join(env.uploads, "2026", "12", "a.png"), "present")
	// 业务表：一条引用能对上，一条对不上（uploads/gone.png 包里根本没有）
	if err := env.db.Exec(`CREATE TABLE t_files (id INTEGER PRIMARY KEY AUTOINCREMENT, file_path TEXT)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Exec(`INSERT INTO t_files (file_path) VALUES (?)`, "2026/12/a.png").Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Exec(`INSERT INTO t_files (file_path) VALUES (?)`, "/uploads/gone.png").Error; err != nil {
		t.Fatal(err)
	}
	RegisterBundleReferenceRule(BundleReferenceRule{
		Table: "t_files", Column: "file_path", Tree: "uploads", Prefixes: []string{"/uploads/"},
	})
	seedBundleMarker(t, env.db, "marker-ref-check")
	name := createBundleViaAPI(t, env, "")

	_, err := RestoreBundle(env.dataDir, name)
	if err == nil || !strings.Contains(err.Error(), "包内文件缺失") {
		t.Fatalf("缺被引用的文件必须拒绝恢复: %v", err)
	}
	if !strings.Contains(err.Error(), "gone.png") || !strings.Contains(err.Error(), "t_files") {
		t.Fatalf("报错要指到具体表与文件: %v", err)
	}
	// 校验阶段就失败：库没关、数据没换、附件没动、快照也没白做。
	if err := env.db.Exec("SELECT 1").Error; err != nil {
		t.Fatalf("校验失败不应该关闭主库: %v", err)
	}
	if got := readBundleMarker(t, env.db); got != "marker-ref-check" {
		t.Fatalf("site_title 被改动: %q", got)
	}
	if raw, err := os.ReadFile(filepath.Join(env.uploads, "2026", "12", "a.png")); err != nil || string(raw) != "present" {
		t.Fatalf("附件被动过: %q %v", raw, err)
	}
	if bundles, err := ListBundles(env.dataDir); err != nil || len(bundles) != 1 {
		t.Fatalf("失败的恢复不该留恢复前快照: %+v %v", bundles, err)
	}
	assertNoBundleScratch(t, env.dataDir)

	// 把缺的文件补进包里再恢复就能成功（同一规则、只改数据不改代码）。
	writeBundleTestFile(t, filepath.Join(env.uploads, "gone.png"), "restored")
	name2 := createBundleViaAPI(t, env, "")
	pre := restoreBundleViaAPI(t, env, name2)
	if pre == "" {
		t.Fatal("没有恢复前快照")
	}
	select {
	case <-env.exits:
	case <-time.After(5 * time.Second):
		t.Fatal("没有安排退出")
	}
	restored, err := database.InitDB(env.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.CloseDB(restored)
	if got := readBundleMarker(t, restored); got != "marker-ref-check" {
		t.Fatalf("site_title = %q", got)
	}
}
