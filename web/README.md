# AppForge 前端公共模块

这里只放**无框架、无 DOM 依赖**的纯策略与传输模块，不复制各应用的 Vue/Pinia 组件或弹窗 UI。

## support-policy.js

- `createSupportPromptPolicy({appID, storage, legacy})`：永久“已支持”与“当前版本已提示”分离；关闭、暂不支持、手动打开只记当前版本；升级后可再次自动提示。
- `createVersionedDismissal({appID, channel, storage})`：按目标版本关闭升级提醒，关闭 v1 不影响 v2。
- 所有键带 `appforge:<appID>:` 命名空间；旧 `supported_version` 可显式迁移为永久支持，旧 dismissed/seen 不会被误认为已支持；存储异常安全降级。

## sse-client.js

- `parseSSEStream(stream, onEvent, {signal})`：解析任意字节拆包、UTF-8 中文、CRLF/LF/CR、注释、多行 data、event/id/retry。
- `connectSSE({url, headers, credentials, query, onEvent, onState, retry})`：可取消连接，401/403 不重试，网络错误/5xx/流中断按指数退避，默认最多重试 5 次。

## 测试

```bash
node --test web/*.test.mjs
# 或
npm --prefix web test
```
