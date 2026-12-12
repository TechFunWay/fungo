# AppForge 发布与推送口径

本仓库是**公开库**（GitHub `TechFunWay/appforge`，MIT），同时是家族所有新应用的依赖来源。
发布链路一旦做错，影响的是全部下游应用，所以这些规矩是硬的。

## 双远端

| 远端 | 地址 | 角色 |
|---|---|---|
| `origin` | `内网 Gitea 仓（地址不公开）` | **主仓**，日常提交推送都在这里 |
| `github` | `https://github.com/TechFunWay/appforge.git` | **发版库**，公开可见 |

提交身份固定 `techfunway / techfunway@wycto.cn`（`git config --local`，不要用全局）：
公网仓库不得出现个人身份信息，内网提交身份会随双推泄露到公网。

## 什么时候才动 GitHub

- **非发版绝不往 GitHub 提交或推送**；日常改动只推 `origin`。
- 发版时把当前版本的全部改动**合并**进 GitHub 链：
  `git fetch github --no-tags` → 在 `github/main` 上 `merge` Gitea 的发版提交 → 推 `github`。
  保留双方历史，**不许直接推 Gitea 链覆盖，更不许 `--force`**（2026-11-30 用户更正过这一点，
  当时用 `--force-with-lease` 对齐过一次，属错误做法，之后按合并口径走）。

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
cd /tmp && mkdir -p libcheck && cd libcheck && go mod init x && go get github.com/TechFunWay/appforge@v<新版本>
```

外网脱敏（父仓库口径，公开库尤其重要）：内网 IP、主机名、真实家目录路径、令牌、
数据库与备份文件、`.fpk` 一律不许进 GitHub。CI 有一条 grep 门禁兜底，**发布前仍要人工看一眼 diff**。

## 打 tag 之后必做

1. `CHANGELOG.md` 的「未发布（拟 vX.Y.Z）」小节改成 `## vX.Y.Z` 并补日期；
2. **同步 `scripts/new-app.sh` 的 `LIB_VERSION=vX.Y.Z`**（父仓库审查保留项 #7：
   不同步的话新应用起仓永远拉旧底座，未发版改动形同不存在）；
3. 确认 `proxy.golang.org` 已收录（`go get github.com/TechFunWay/appforge@vX.Y.Z` 实测，
   首次可能几分钟）；
4. 在父仓库更新 `docs/appforge-features.md` 与 `.agents/memory/appforge-library.md` 的版本与包数口径。

## 应用侧要用未发版的底座能力

按父仓库记忆 `appforge-library.md` 的口径，在应用仓库临时用本地 replace：

```
replace github.com/TechFunWay/appforge => ../appforge
```

（脚手架 `APPFORGE_LOCAL=<appforge 目录> bash scripts/new-app.sh ...` 会自动写上这条并注明来源。）
**replace 行不许提交进应用仓库**，发版时改成正式版本号引用。

## 飞牛签名材料

库本身不打飞牛包，但派生出去的 fnpack 模板要打**签名**包才可上架：
证书在本父仓库 `fnos-signing/`（新机器 `./fnos-signing/import-cert.sh`），
fnpack 需 1.3.3+；私钥绝不许进本仓库、任何应用仓库或 `.fpk` 包内。

