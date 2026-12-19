# ntfy-bridge

Android 后台 ntfy 订阅守护进程（Magisk 模块）。以 root 身份常驻运行，为任意 app 维持到 ntfy server 的 SSE 订阅，把收到的推送经 `am start-foreground-service` 显式投递给目标 app，由 **app 自身** 弹出系统通知——不依赖 ntfy 官方 app，也不依赖 FCM。

设计原则：

1. **daemon 不感知具体 app** — app 主动注册订阅，daemon 纯转发
2. **多 app 复用、单 app 多订阅** — 任何 app 都可以通过 HTTP API 注册；一个 app 可同时注册多条订阅（v0.3.0 起），daemon 为每条订阅独立维护 SSE 连接
3. **多 ntfy server** — 每个订阅可指向不同的 ntfy server（自建或公共）
4. **普通投递零配置** — 需要 Root 主动唤醒、应用回执时，由设备所有者单独授权订阅
5. **显式投递** — `am start-foreground-service -n pkg/receiver`，精确投递，其他 app 无法截获

## 架构

```
ntfy Server(s)
     │
     │ SSE（每订阅一条 /json 长连接，指数退避重连）
     ▼
┌─────────────────────────────────────┐
│  Android Device                     │
│                                     │
│  ntfy-bridged（Go, root）           │
│  127.0.0.1:9595（仅 loopback）      │
│    POST   /subscribe  ← app 注册    │
│    DELETE /subscribe  ← app 注销    │
│    POST   /ack        ← app 回执    │
│    GET    /status     ← app 查询    │
└──────────────┬──────────────────────┘
               │ am start-foreground-service -n pkg/receiver（显式）
               ▼
     app 的前台 Service 弹系统通知
     点击打开 app（click_url 可用于深链）
```

## 与 zclaudia-gateway 配合

ntfy-bridge 与 gateway 之间没有直接依赖，只通过 ntfy server 的 topic 松耦合。完整链路：

```
backend ──ws push_notification_request──► zclaudia-gateway
        │ 事件: {name, severity, title, body, tags?, clickUrl?}
        ▼
gateway ──HTTP POST {ntfy_url}/{topic}──► ntfy server
        │ headers: Title / Priority / Tags / Click（+ 发布认证）
        ▼
ntfy server ──SSE /{topic}/json──► ntfy-bridge daemon
        ▼
am start-foreground-service ──► app 系统通知
```

gateway 侧通知配置（环境变量，见 zclaudia-gateway `src/index.ts`）：

| 变量 | 说明 |
|---|---|
| `NTFY_ENABLED` | 总开关 |
| `NTFY_URL` / `NTFY_TOPIC` | ntfy server 地址与 topic |
| `NTFY_AUTH_MODE` | `none` / `bearer` / `basic` |
| `NTFY_PUBLISH_TOKEN` | gateway → ntfy 发布凭证（bearer） |
| `NTFY_SUBSCRIBE_TOKEN` | app → ntfy 订阅凭证（bearer），缺省同发布凭证 |
| `NTFY_USERNAME` / `NTFY_PASSWORD` | basic 认证凭证 |
| `NTFY_EVENT_ALLOWLIST` / `NTFY_EVENT_DENYLIST` | 事件名过滤（逗号分隔，支持 `a.b` 前缀匹配） |
| `NTFY_MIN_SEVERITY` | 最低严重度（info/success/warning/error） |

对齐要点：

- **发布/订阅凭证分离**：gateway 用 `NTFY_PUBLISH_TOKEN` 发布，app 注册 ntfy-bridge 时把 `NTFY_SUBSCRIBE_TOKEN` 填进 `auth_token`（`auth_mode=bearer`）。
- **per-backend topic（订阅路由）**：gateway 把每个 backend 的事件发布到 `${NTFY_TOPIC}-${backendId}`（backendId 为 gateway 分配的 UUID，与 app 注册表、深链 `?backendId=` 同源）。app 为自己**已订阅**的每个 backend 注册一条 ntfy-bridge 订阅，topic 按 同一公式推导，订阅 id 建议用 `${packageId}:${backendId}`。这样手机只收到自己订阅的后端的推送。注意 ntfy topic 上限 64 字符，UUID 后缀占 37，**base topic 需 ≤27 字符**（gateway 启动时校验）。
- **severity → priority 映射**：gateway 把 `info/success → default(3)`、`warning → high(4)`、`error → urgent(5)`；daemon 归一化为 `default` / `high` / `max` 后广播。
- **事件名契约**：`event.name` 只用于 gateway 侧 allow/denylist 过滤，**不会**随通知下发；只有 `event.tags` 会进入 ntfy。app 侧若要按事件类型路由或去重，需要 backend 把事件名放进 `tags`。
- **深链**：`event.clickUrl` 经 ntfy `Click` header 下发，daemon 校验后以 `click_url` extra 转发（见下）。
- **测试通知**：`POST /api/notifications/test` 可带 body `{"backendId": "..."}`，gateway 会发到对应派生 topic（不带则发 base topic，仅旧客户端订阅 base topic 时可见）。

## Daemon HTTP API

固定地址 `http://127.0.0.1:9595`（Magisk service.sh 启动参数，仅监听 loopback）。

### POST /subscribe

```json
{
  "id": "com.example.app",
  "ntfy_url": "https://ntfy.example.com",
  "topic": "my-alerts",
  "auth_mode": "bearer",
  "auth_token": "tk_subscribe",
  "package": "com.example.app",
  "receiver": ".NotificationRenderService"
}
```

字段约束：

- `id` 必填，1-128 字符，仅 `字母/数字/./_/:/-`；**同一 app 多订阅时建议 `${packageId}:${backendId}`**（重复注册同 `id` 会停掉旧 SSE 连接并替换）
- `ntfy_url` 必填，≤512 字符，仅 `http`/`https`，不允许 path/query/fragment
- `topic` 必填，≤128 字符，`[A-Za-z0-9._-]`
- `package` 必填，Android 包名格式；仅作为投递目标与 `/status` 中的过滤键，**不再要求等于 `id`**
- `receiver` 必填，≤128 字符，`.ClassName`（相对包名）或完整类名；必须是 manifest 中注册的 **Service**（daemon 用 `start-foreground-service` 拉起）
- `auth_mode`：`none`（默认）/ `bearer`（需 `auth_token` ≤512）/ `basic`（需 `username` ≤256 + `password` ≤512）
- 订阅总数上限 32 条（软保护，`too_many_subscriptions`；覆盖已有 `id` 不受限）

成功响应：

```json
{ "ok": true, "subscription": { "id": "com.example.app", "connected": false, "status": "connecting" } }
```

失败响应（HTTP 400）：

```json
{ "ok": false, "error": { "code": "invalid_receiver", "message": "..." } }
```

错误码：`invalid_json` / `missing_field` / `invalid_id` / `invalid_ntfy_url` / `invalid_topic` / `invalid_package` / `invalid_receiver` / `invalid_auth_mode` / `missing_auth_token` / `invalid_auth_token` / `missing_basic_auth` / `invalid_basic_auth` / `too_many_subscriptions` / `internal_error`

### DELETE /subscribe

```json
{ "id": "com.example.app" }
```

幂等：删除不存在的订阅返回 `200 {"ok": true, "removed": false}`，app 侧可安全重试。

### GET /status

```json
{
  "ok": true,
  "uptime": "2h35m",
  "version": "0.2.0",
  "subscriptions": {
    "com.example.app": {
      "ntfy_url": "https://ntfy.example.com",
      "topic": "my-alerts",
      "auth_mode": "bearer",
      "auth_configured": true,
      "package": "com.example.app",
      "receiver": ".NotificationRenderService",
      "status": "connected",
      "connected": true,
      "last_message_at": "2026-04-14T10:30:00Z",
      "last_connect_at": "2026-04-14T10:25:12Z",
      "last_error": "",
      "retry_in_ms": 0
    }
  }
}
```

订阅状态机：`connecting` → `connected` →（断线）`backoff`（1s 起指数退避，封顶 30s，成功打开流后重置）→ 注销后 `stopped`。握手或读取连续 120 秒无数据会关闭连接。每条订阅使用独立的 64 条内存队列，按顺序处理，终态后原子保存最后一条 ntfy ID。首次连接不请求旧消息；后续连接带 `since=<ID>`。服务端必须支持游标并缓存消息；没有首个游标、缓存已清除或代理拒绝 `since` 时不能保证补齐。队列满时重连，不把未入队的消息标成已处理。

## 0.5.0：按需唤醒和回执

`/subscribe` 不能申请 Root 唤醒。设备所有者核对 `/status` 中的订阅 ID、来源、主题与目标组件后，在手机 **Root shell** 中执行，重启守护进程或重启手机生效：

```sh
cd /data/local/ntfy-bridge
./ntfy-bridged -authorize "$ID" -target com.zclaudia.ompmobile/com.zclaudia.ompmobile.NotificationRenderService -mode ack
# 旧应用只解冻，不等待回执：使用 -mode wake
# 撤销：./ntfy-bridged -authorize "$ID" -mode off
```

`-target` 使用完整包名/完整类名。授权文件由 Root 持有，绑定订阅 ID、来源、认证信息和目标的指纹。更换凭证、主题或目标后必须重新核准。删除订阅不会删除独立的授权文件；永久撤销请使用 `off`。未授权订阅仍然走单次 shell 投递，不执行主动解冻、临时豁免或 Root 回退。

仅面向主用户的普通应用。检测到强行停止、已禁用或未安装时停止投递。已授权的独立应用 UID 可获得 15 秒临时 Doze 豁免；若进程被冻结，先尝试小米 `cmd greezer thuid UID 0`，再尝试 Android `cmd activity unfreeze` 并复查。ROM 不支持时仍尝试常规投递，不点亮屏幕，不设置永久白名单。

`ack` 模式要求应用支持幂等通知和本机回执。每次尝试使用独立、一次性的 64 位十六进制随机 `delivery_id`；不得记录或对外发送。应用在处理后 POST `http://127.0.0.1:9595/ack`，JSON 为 `{"delivery_id":"…","status":"posted"}`。成功 204，凭证无效、过期或已用 404。`posted` 仅表示系统 API 提交成功；`duplicate`、`filtered`、`expired`、`permission_denied`、`invalid` 不重试。`failed`、启动错误、5 秒内未确认时，在首次尝试后第 5、15、35 秒重试，最多 4 次。旧版应用仅记为 `dispatched`，不当作已展示。

## 投递协议（daemon → app）

daemon 对 `event=message` 的 ntfy 事件归一化后，以下列 string extras 显式投递给 `<package>/<receiver>`：

| Extra | 说明 |
|---|---|
| `bridge_version` | 协议版本，当前 `2`（v2 起提供 `click_url`） |
| `title` | 通知标题，≤120；为空时回退为包名末段 |
| `body` | 普通模式保留原 500 字节上限；ACK 模式转交完整正文（最多 8192 字节），不截断 JSON |
| `delivery_id` | 仅 ACK 模式，一次性回执凭证。未提供时不要发回执 |
| `topic` | 当前订阅 topic |
| `tags` | ntfy tags 归一化后逗号拼接，可能为空 |
| `priority` | `min` / `low` / `default` / `high` / `max`（ntfy int 1–5 与字符串均归一） |
| `message_id` | ntfy 消息 ID，缺失为空串；app 侧可据此去重 |
| `timestamp` | RFC3339，优先用 ntfy 事件时间 |
| `click_url` | http/https 且 ≤2048 时透传，否则为空串 |
| `open_payload` | 上述字段的 JSON 快照：`{message_id, topic, tags, timestamp, click_url}` |

约定：app 侧不信任 extras——所有字段给默认值和长度上限，忽略未知字段；`click_url` 非空时可用于点击通知后的深链，为空则打开 app 主入口。

## 管理控制台

daemon 在 `GET /` 内嵌了一个单文件管理页（v0.4.0 起），三种访问方式：

1. **手机浏览器**直接打开 `http://127.0.0.1:9595/`（可"添加到主屏幕"）
2. **控制台壳 APK**：`scripts/build-app.sh` 产出 `dist/ntfy-bridge-console.apk`（`com.zhvala.ntfybridge`，单 Activity WebView 加载内置页，daemon 未运行时有排障提示页）
3. **电脑调试**：`adb forward tcp:9595 tcp:9595` 后浏览器打开本机 9595

功能：

- 订阅实时状态：状态徽标（connected/connecting/backoff/stopped）、最近消息/建连时间、最近错误、backoff 倒计时、认证标记（3 秒自动刷新，后台暂停）
- `subscriptions[id].delivery`：最近心跳、游标模式、信任与 ACK、唤醒方式、耗时、投递终态及最近失败。过去 24 小时按分钟统计收到、已提交、解冻、重试、失败；守护进程重启后计数重新开始。
- 删除订阅（幂等）、新增订阅表单（含 zclaudia 预设，auth 三种模式）
- 测试消息：直接向 ntfy topic 发布（Title/Priority headers + 可选发布凭证），验证「ntfy → daemon → 目标 app 通知」整条链路

注意：控制台与 daemon API 一样无鉴权，任何本机 app 都能访问——与既有安全模型一致（见下节加固路线）。

## 构建与安装

```bash
go test ./...        # 单元测试
bash scripts/build.sh
# 产出 dist/ntfy-bridge-magisk.zip

bash scripts/build-app.sh
# 产出 dist/ntfy-bridge-console.apk（管理控制台壳，需 Android SDK）
```

- 交叉编译：`CGO_ENABLED=0 GOOS=linux GOARCH=arm64`，静态链接、零依赖（约 6–8MB）
- CA 证书：默认打包 macOS 的 `/etc/ssl/cert.pem`，可用 `CACERT_SOURCE=/path/to/cacert.pem` 覆盖；`OUT_DIR` 可改输出目录
- 安装：Magisk → 模块 → 从本地安装 zip → 重启

设备上的运行形态：

- 二进制与证书复制到 `/data/local/ntfy-bridge/`（0700，root 可读写），日志写同目录 `daemon.log`
- 订阅持久化在 `/data/local/ntfy-bridge/subs.json`（临时文件 + rename 原子写，version 字段留演进空间），重启自动恢复并重连
- daemon 同时加载系统 CA 目录与模块自带 `cacert.pem`，自建 ntfy server 换证书时更新模块内的 pem 即可
- DNS 使用纯 Go resolver，读 `net.dns1-4` 系统属性，回退 `1.1.1.1` / `8.8.8.8`

## 安全模型与已知加固项

已具备：

- daemon 只监听 `127.0.0.1:9595`，外部网络不可访问
- 显式投递到 `<package>/<receiver>`，其他 app 无法截获
- 所有字段长度与格式全量校验，订阅 id 字符集收窄（`字母/数字/./_/:/-`），总数上限 32
- 持久化目录 `/data/local/ntfy-bridge/` 仅 root 可读写

已知缺口（后续加固路线，个人自用场景优先级可接受）：

1. 本机任意 app 都能访问 9595 伪造 `package` 注册订阅 → 可引入 app token / 配对 token
2. 广播 extras 无签名，exported receiver 可被直接调起伪造通知 → 可加签名校验
3. 如演进为多用户或公开分发 → Unix domain socket + peer credential

## 开发

```bash
go vet ./...
go test ./... -race
```

标准库实现，零第三方依赖。测试覆盖：请求校验、HTTP handler、SSE 认证与断连中止、证书加载、消息归一化、投递 extras。

## 历史

源自 my-claudia monorepo 的 `ntfy-bridge` 模块（2026-10 迁出为独立项目），原始设计文档见原仓库 `docs/design/ntfy-bridge.md`。相对最初设计的实现差异：投递方式由 `am broadcast` 演进为 `am start-foreground-service`（receiver 为前台 Service）；新增订阅认证（bearer/basic）与 Android CA 证书加载；v0.2.0 起转发 ntfy `click` 字段；v0.3.0 起支持单 app 多订阅（`id` 不再强制等于 `package`，适配 per-backend topic 路由）。
