# Fungo 发布与推送口径

本仓库是**公开库**（GitHub `TechFunWay/fungo`，MIT），同时是家族所有新应用的依赖来源。
发布链路一旦做错，影响的是全部下游应用，所以这些规矩是硬的。

## 双远端

| 远端 | 地址 | 角色 |
|---|---|---|
| `origin` | 内网 Gitea 仓（`techfunway/fungo`，地址不公开） | **主仓**，日常提交推送都在这里 |
| `github` | `https://github.com/TechFunWay/fungo.git` | **发版库**，公开可见 |

提交身份固定 `techfunway / techfunway@wycto.cn`（`git config --local`，不要用全局）：
公网仓库不得出现个人身份信息，内网提交身份会随双推泄露到公网。

## 什么时候才动 GitHub

- **非发版绝不往 GitHub 提交或推送**；日常改动只推 `origin`。
- **两条链的提交哈希不同，不能直接推**：2026-12-26 首次建公开仓时，为不让内网提交身份与
  内网地址进公开历史，GitHub/Gitee 链是按 Gitea 内容做了一次脱敏重写后的副本（作者统一为
  `techfunway`，旧提交里的 LICENSE 署名、RELEASE.md 内网地址、本机路径示例已换掉），
  因此 `github/main` 与 `origin/main` 树相同但哈希不同；Gitee 是 GitHub 的镜像。
- **必须经过本机 GitHub 发版库目录提交推送**（2026-12-26 用户明确）：
  本机固定位置是 `~/develop/github/TechFunWay/fungo`（`origin` 指向 GitHub、提交身份
  `techfunway`）。不直接从 Gitea 开发库推到 GitHub，也不临时克隆推。
- 发版时**先把 Gitea 改动同步到该目录仓库、在该仓库提交并推送**，不改写已发布历史、不 `--force`：
  ```bash
  cd ~/develop/github/TechFunWay/fungo
  git fetch --no-tags <Gitea 主仓地址> main       # 取最新提交；别带 --tags，公开链已有标签（哈希不同）会报拒绝
  git format-patch v<上一版>..v<新版本> --stdout | git am   # 在 main 上逐个应用
  git diff --stat v<新版本>^{tree} main          # 必须无差异，有差异先查脱敏改写
  git tag -a v<新版本> -m "<说明>"
  git push origin main v<新版本>                 # GitHub
  git push git@gitee.com:TechFunWay/fungo.git main v<新版本>  # Gitee 只从 GitHub 链镜像
  ```
  不许直接推 Gitea 链覆盖、不许 `--force`；Gitee 只能从 GitHub 链推，不能从 Gitea 直推。

## tag 即版本，且不可变

- Go 模块版本必须不可变：**已推出去的 tag 一律不移动、不删除、不重打**。
- 打 tag 前先跑完发布门禁（下一节）；tag 之后不再往该版本塞改动，改动进下一个版本。
- 打 tag 后要双推：`git push origin --tags` 与 `git push github --tags`（分支同理，但 GitHub 分支只在发版时推）。

## 发布门禁（按顺序，全部通过才打 tag）

```bash
make fmt-check vet build
make tidy-check
make test-race            # 竞态是硬门槛
make test-web             # 前端公共模块与门禁
GOLDEN_REF=../medcare/fnpack make golden   # 只允许「模板有意领先」，出现别的漂移先解释清楚
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./core/update ./core/daemon
GOOS=darwin  GOARCH=arm64  CGO_ENABLED=0 go build ./...
GOOS=linux   GOARCH=arm64  CGO_ENABLED=0 go build ./...
# 用真实消费者验一次公网拉取（零配置）
cd /tmp && mkdir -p libcheck && cd libcheck && go mod init x && go get github.com/TechFunWay/fungo@v<新版本>
```

外网脱敏（父仓库口径，公开库尤其重要）：内网 IP、主机名、真实家目录路径、令牌、
数据库与备份文件、`.fpk` 一律不许进 GitHub。CI 有一条 grep 门禁兜底，**发布前仍要人工看一眼 diff**。

## 打 tag 之后必做

1. `CHANGELOG.md` 的「未发布（拟 vX.Y.Z）」小节改成 `## vX.Y.Z` 并补日期；
2. **同步 `scripts/new-app.sh` 的 `LIB_VERSION=vX.Y.Z`**（父仓库审查保留项 #7：
   不同步的话新应用起仓永远拉旧底座，未发版改动形同不存在）；
3. 确认 `proxy.golang.org` 已收录（`go get github.com/TechFunWay/fungo@vX.Y.Z` 实测，
   首次可能几分钟）；
4. 在父仓库更新 `docs/fungo-features.md` 与 `.agents/memory/fungo-library.md` 的版本与包数口径。

## 应用侧要用未发版的底座能力

按父仓库记忆 `fungo-library.md` 的口径，在应用仓库临时用本地 replace：

```
replace github.com/TechFunWay/fungo => ../fungo
```

（脚手架 `APPFORGE_LOCAL=<fungo 目录> bash scripts/new-app.sh ...` 会自动写上这条并注明来源。）
**replace 行不许提交进应用仓库**，发版时改成正式版本号引用。

## 飞牛签名材料

库本身不打飞牛包，但派生出去的 fnpack 模板要打**签名**包才可上架：
证书在本父仓库 `fnos-signing/`（新机器 `./fnos-signing/import-cert.sh`），
fnpack 需 1.3.3+；私钥绝不许进本仓库、任何应用仓库或 `.fpk` 包内。

