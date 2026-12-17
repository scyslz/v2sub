# v2sub · Go 订阅端口映射服务

从 **Gately 的 STUN API** 拉取穿透规则，按规则 `name` + JSON 路径取出动态公网端口，把端口填入带 `{PORT}` 占位符的 **v2ray 服务端配置模板**，并把可用的节点作为 **v2ray 订阅**发布出去：支持拉取单个订阅、拉取全部订阅，也带一个只读的 Web 面板。

- 规格：[docs/SPEC.md](docs/SPEC.md)（v0.4）；Web 面板说明：[docs/WEBUI.md](docs/WEBUI.md)
- 纯 Go 实现，第三方依赖仅 `gopkg.in/yaml.v3`（配置解析）与 `rsc.io/qr`（二维码 PNG，BSD）；无前端构建链。

## 快速开始

```bash
# 1. 环境：Go 1.27+（开发时使用 1.27.4）

# 2. 准备配置（示例已适配 Gately）
cp config.example.yaml config.yaml
#    把 url 改成你的 Gately 实例地址，例如 http://192.168.1.2:16680/api/stun/rules

# 3. 注入令牌并启动（令牌只从环境变量读，不要写进文件）
export GATELY_TOKEN=gtl_xxxxxxxx          # Gately「API 令牌」页创建，需勾选 stun:read
export SUB_TOKEN=$(openssl rand -hex 16)  # 下游访问令牌；不需要鉴权就删掉 config.yaml 里的 token 行
go run ./cmd/v2sub -config config.yaml

# 4. 验证
curl -s http://127.0.0.1:8080/healthz
curl -s http://127.0.0.1:8080/api/v1/subscriptions
curl -s "http://127.0.0.1:8080/sub/nas?token=$SUB_TOKEN" | base64 -d
curl -s -X POST "http://127.0.0.1:8080/api/v1/refresh" -H "Authorization: Bearer $SUB_TOKEN"
```

打开 `http://127.0.0.1:8080/` 可以看到只读订阅面板（见 [docs/WEBUI.md](docs/WEBUI.md)）。

其他命令：

```bash
go build ./...                          # 构建
go build -trimpath -o bin/v2sub ./cmd/v2sub   # 构建可执行文件
go test ./...                           # 全部单元测试（加 -race 亦可）
go run ./cmd/v2sub -config config.yaml -check   # 只校验配置与模板
go run ./cmd/v2sub -config config.yaml -version
bash scripts/e2e.sh                     # 端到端联调：自动构建 + 本地 mock Gately 上游跑 35 项检查
```

`scripts/e2e.sh` 只依赖 `python3`、`curl`、`base64`、`go`，在临时目录中启动 `scripts/mock_gately.py`（校验 `Authorization: Bearer`，模拟 401/403/500/坏 JSON 与端口变化）和真实二进制，覆盖单订阅/全订阅/token/401/404/400/503/ETag/版本/备份/自动刷新/故障保持快照/重启恢复/Web 面板静态资源等检查，不会改动工作目录里的 `data/`、`out/`。

未配置 `token` 时服务会打印警告：所有接口都不鉴权，请只监听本机或放在反向代理/TLS 后面。

## Gately 令牌与权限

- 上游接口：`GET {base_url}/api/stun/rules`，请求头 `Authorization: Bearer gtl_xxxx`。
- 在 Gately 的「API 令牌」页创建令牌，勾选 **`stun:read`** 权限；STUN 模块被关闭时上游返回 403。
- 错误码语义：401 令牌缺失/无效；403 权限不足或模块关闭。本服务遇到 401/403 **不重试**，在 `/api/v1/providers` 里标记 `auth_error: true` 和明确的中文错误，并继续提供最后一次成功的快照（标记为 `stale`）。
- 上游返回是规则数组，规则名在 `name`（规则 ID 在 `key`），公网映射在 `state.publicAddr`（`IP:端口`），状态在 `state.status`（`ok` 才算穿透成功），启用标志在 `enable`。
- 凭证只通过 `${ENV}` 环境变量引用；环境变量缺失或为空时启动直接失败，不会把空令牌发给上游。

## 配置说明（config.yaml）

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `listen` | `127.0.0.1:8080`（代码默认值）/ 示例配置为 `0.0.0.0:8080` | HTTP 监听地址；`0.0.0.0` 便于局域网客户端拉取，但务必配合 token 与反向代理/TLS |
| `data_dir` | `./data` | 持久化目录：`state.json` 保存上次成功快照、版本号与输出哈希；空字符串表示不落盘。文件权限 0600 |
| `output_dir` | `./out` | 生成的 v2ray 服务端配置输出目录 |
| `refresh_interval` | `1m` | 后台刷新间隔（须为正数） |
| `token` | 空 | 下游访问令牌；可用 `${ENV}` 引用。空 = 不鉴权并警告。支持 `Authorization: Bearer` 或 `?token=`，常量时间比较 |
| `format` | `base64` | 订阅默认格式：`base64` / `json`，请求可用 `?format=` 覆盖；单订阅也可用 `format` 字段覆盖 |
| `admin_prefix` | `/api` | 管理/列表/刷新/重置 UUID 接口前缀（反代时挂到通用认证后） |
| `sub_prefix` | `/sub` | 订阅接口前缀（`/sub/<uuid>/<name>` 等，反代时放行） |
| `discover_server_ports` | `false` | 自动发现 v2ray/xray 的 inbounds 端口作为服务端端口（按 tag == 订阅名匹配，优先级低于显式 `server_port`） |
| `config_files` / `config_dirs` | 空 | 显式指定要扫描的代理配置文件/目录（目录内 `*.json`）；读 JSON（含 JSONC 注释），绝不启停代理进程 |
| `discover_processes` | `false` | 为 `true` 时额外从运行中 v2ray/xray 进程的 `-config` 参数发现配置路径（扫 `/proc`） |
| `auto_match` | `false` | 自动匹配模式：以 v2ray/xray inbounds 为源，按 `inbound.port == STUN 规则.targetPort` 命中即自动发布订阅（支持 vless-reality / shadowsocks）；失配项保留标记；面板可临时移除，若端口仍匹配下次刷新会自动加回 |
| `providers[].name/url` | — | 上游名称（`[A-Za-z0-9._-]`）与地址（http/https，支持 `${ENV}`） |
| `providers[].headers` | — | 请求头，值支持 `${ENV}`；默认加 `Accept: application/json` |
| `providers[].timeout` | `10s` | 单次请求超时 |
| `providers[].retries` | `0` | 对网络错误 / 5xx / 429 的重试次数（200ms 线性退避）；4xx（除 429）与坏 JSON 不重试 |
| `providers[].min_interval` | 0 | 两次上游请求的最小间隔（后台刷新遵守，手动刷新立即拉取并重置计时） |
| `providers[].cache_ttl` | 0 | 后台刷新复用最近成功快照的时间；手动刷新忽略 |
| `subscriptions[].name` | — | 订阅名，`[A-Za-z0-9._-]{1,128}`，不能是保留字 `all`，不能重复 |
| `subscriptions[].provider` | — | 引用 `providers[].name` |
| `subscriptions[].port` | — | 取值方式，见下 |
| `subscriptions[].client` | — | 订阅链接的客户端参数，见下 |
| `v2ray.template_file` | — | v2ray 服务端配置模板（JSON 文本，必须含 `{PORT}`） |
| `v2ray.mode` | `combined` | `combined` 所有可用映射合并成一份 `combined.json`；`per_mapping` 每个映射一个 `<name>.json` |
| 操作代理进程 | — | v2sub 只写配置文件，**不启动/停止/reload v2ray/xray**；进程管理由部署方负责 |

### 按 name 取值的 JSON 路径语法

**两种模式，二选一：**

1. **数组选择器（Gately 默认）**：

   ```yaml
   port:
     selector: "[*]"               # 或 "rules[*]" 等指向数组的路径
     name_field: "name"            # 与订阅 name 比较的字段；可改为 "key" 按规则 ID 匹配
     value_field: "state.publicAddr"
     status_field: "state.status"  # 可选，与 status_ok 成对出现
     status_ok: "ok"
     enabled_field: "enable"       # 可选，false 视为不可用
     ip_field: "state.publicAddr"  # 可选，提供 {IP} 占位符（取主机部分）
   ```

   在数组里找第一个 `name_field == 订阅名` 的元素，检查启用与状态，再取 `value_field`；存在重名时按首次匹配并输出 `warning`。

2. **路径模式**：`path: "a.b[0].c"` 或 `path: "ports.{name}"`。

   - 点路径从根开始；`a.b[0].c` 数组下标（非负整数）；`[*]` 通配数组（取第一个匹配；数组选择器里也允许 `rules[*]`）；
   - `{name}` 作为对象键，读取时替换为订阅 name；
   - 只支持 `{name}` 一个占位符，路径非法会在启动时直接报错。

**取值解析**（两种模式相同）：

- 数字或纯数字字符串 → 直接作为端口（必须是 1–65535 的整数，`12.5`、`1e3` 不合法）；
- `IP:端口` 或 `[IPv6]:端口` 字符串 → 取最后一段端口，主机部分保留为 `{IP}` 候选；
- 取不到端口 → 该订阅当前**不可用**（不崩溃）：不计入 `/sub/all`，单独请求返回 503 并给出原因。原因分类：`not_found`（规则不存在）、`unavailable`（未启用 / 状态非 ok / 值为空）、`invalid_value`（端口非法）、`provider_no_data`（上游从未成功拉取）。

### 动态 `{PORT}` 与 v2ray 服务端模板

模板是 JSON 文本，模板中**任意字符串（以及未加引号的 `{PORT}` 位置）** 都会替换占位符：

| 占位符 | 含义 |
| --- | --- |
| `{PORT}` | 动态端口（必填，必须出现在 `inbounds[0].port`） |
| `{NAME}` | 订阅名（映射名） |
| `{IP}` | `publicAddr` 的主机部分（无则为空字符串） |
| `{KEY}` | 规则 `key`（数组选择器模式下有，否则空字符串） |

模板约束（启动时校验）：

- 必须是合法 JSON 对象，`inbounds` 恰好一个元素，`inbounds[0].port` 渲染后必须等于该映射的端口（即写成 `{PORT}`）。

生成规则：

- **combined**：每个可用映射先独立渲染模板成完整配置，再取首个映射的配置为底，把其余映射的 `inbounds[0]` 追加到 `inbounds` 数组。除 `inbounds` 外，各映射渲染出的顶层字段必须一致（例如 `log`、`outbounds` 不能含 `{NAME}` 等动态值）。
- **端口冲突**：同一份输出里同一个端口只能出现一次（映射之间冲突，或与非 `inbounds` 里的固定 `port` 数字冲突）→ 视为配置错误，**保留上一份有效输出**，错误写入 `/healthz` 的 `v2ray.last_error`。
- **per_mapping**：每个可用映射写一个 `<name>.json`；映射从可用变为不可用时，对应的旧文件会被删除。切回 combined 时旧的 per-mapping 文件也会被删除（通过输出目录里的 `.v2sub-manifest.json` 记录）。注意：`per_mapping` 模式同样会检查**不同映射之间的端口冲突**（避免每个映射生成的服务配置监听同一端口），冲突时保留上一份输出并在 `v2ray.last_error` 报错。
- 所有文件**原子写**（同目录临时文件 + fsync + rename），已有文件先备份为 `<文件>.bak`；生成的 JSON 都会重新解析校验，不合法绝不落盘。
- 当前没有任何可用映射时，保留上一份输出不变并在状态中标错。

### client 段（订阅链接）

支持 `protocol: vmess | vless | trojan`。字段：`host`（必填，支持占位符）、`uuid`（vmess/vless 必填；trojan 可改用 `password`）、`alter_id`、`network`（默认 `tcp`）、`tls`、`path`、`sni`、`remark`（默认 `<name>-<port>`）、`flow`、`security`、`password`。所有字符串字段都支持 `{PORT}` `{NAME}` `{IP}` `{KEY}`。

- vmess：`vmess://<base64(JSON)>`（v2rayN 格式：`v/ps/add/port/id/aid/scy/net/type/host/path/tls/sni`）；
- vless：`vless://uuid@host:port?encryption=none&security=...&type=...&path=...&sni=...&flow=...#remark`；
- trojan：`trojan://password@host:port?sni=...#remark`。

## 接口说明

| 方法与路径 | 鉴权 | 说明 |
| --- | --- | --- |
| `GET /` | 否 | 只读 Web 面板（静态资源内嵌，见 docs/WEBUI.md） |
| `GET /sub/<name>` / `GET /sub/<uuid>/<name>` | token | 单个订阅。每个订阅有**独立 uuid**（首次启动随机生成并写入 `data_dir/state.json`），`/sub/<该订阅uuid>/<name>` 用别的订阅 uuid 会 404；旧路径 `/sub/<name>` 保留兼容。默认返回 Base64 编码的分享链接（`text/plain`）；`?format=json` 返回结构化 JSON（name、port、ip、version、updated_at、content_hash、link、client）。未知 404，非法名 400，不可用 503（带 `reason`、`error_kind`） |
| `GET /sub/all` / `GET /sub/<all-uuid>` | token | 所有**可用**订阅合并（all 有独立 uuid，`/sub/<all-uuid>` 或 `/sub/<all-uuid>/all`）：Base64 文本（多个链接换行后整体编码）或 `?format=json` 数组。没有可用订阅时 503 |
| `GET /api/v1/subscriptions` | token | 所有订阅元数据数组：`name/provider/available/stale/version/format/updated_at`，可用时含 `port/ip`，不可用时含 `error/error_kind`，重名等含 `warning`。不返回链接和密钥 |
| `GET /api/v1/subscriptions/<name>` | token | 单个订阅元数据（同上） |
| `GET /api/v1/providers` | token | 各上游：`has_data/fetched_at/last_attempt_at/last_status_code/last_error/auth_error/stale/next_refresh_at`；URL 会去掉 query 与 userinfo |
| `POST /api/v1/refresh` | token | 立即触发一次刷新（忽略 `cache_ttl` / `min_interval`），返回状态、providers、v2ray |
| `POST /api/v1/uuid/rotate` | token（仅 Header） | 重置**全部**订阅 UUID 与 all UUID（随机生成并持久化）。返回新 `all_uuid` |
| `POST /api/v1/uuid/rotate/<name>` | token（仅 Header） | 只重置指定订阅的 UUID，其他订阅链接保持有效。返回新 `uuid` |
| `GET /qr?text=<url>` | 否 | 把任意文本（通常是带 token 的订阅地址）编码成 PNG 二维码，供手机客户端扫码导入；无状态、不含服务端数据，文本上限 2048 字节 |
| `GET /healthz` | 否 | `status`（`ok` / `degraded` / `starting`）、`last_refresh_at`、`last_refresh_error`、`stale_providers`、`available_subscriptions`、`total_subscriptions`、`v2ray` 输出状态。不返回任何种子/令牌 |
| `GET /_config` | 否 | 仅返回 `admin_prefix`/`sub_prefix`，供静态面板自动跟随自定义路由前缀；不含任何敏感数据 |

**鉴权方式**：`Authorization: Bearer <token>`，或订阅端点上的 `?token=<token>`（方便填进只支持 URL 的客户端）。`/healthz` 与静态面板本身不做鉴权、也不含敏感数据；`POST /api/v1/refresh` 只接受 Header（不接受 query token，避免令牌进入日志/Referer）。

**缓存与版本**：

- 每个订阅的内容哈希（可用时是分享链接，不可用时是固定串）变化时 `version` 加 1、`updated_at` 更新；端口变化才会变版本，上游失败/恢复不改变版本。
- `/sub/<name>` 与 `/sub/all` 返回 `ETag`（强校验，支持 `If-None-Match` → 304）与 `Last-Modified`；`/sub/<name>` 额外返回 `Profile-Update-Interval`（小时，供客户端参考）。

**状态语义**：

- `stale`：该订阅依赖的 provider 最近一次拉取失败，当前内容来自上一次成功快照（或 provider 从未成功拉取）。
- `available`：当前快照里能取到合法端口并渲染出订阅链接。

## 行为要点（实现时的默认决定）

- **启动顺序**：加载配置 → 校验模板 → 读取 `data_dir/state.json` 恢复上次快照与版本号 → 立即刷新一次上游（超时 2 分钟）→ 写入状态/输出 → 开始监听。刷新失败不阻止启动，旧快照继续服务并标记 `stale`。
- **默认已验证假设**：用户确认过「path 中间有段 uuid 可以换 uuid 也可继续用」，因此订阅链接中的 `client.uuid/password/host` 由你在配置里自由填写。Gately 上游按 `name` 匹配规则；若你的实例里规则名不唯一或不稳定，把 `name_field` 改成 `"key"` 并把订阅名改为规则 key。
- **Gately 规则未启用**：示例配置额外检查了 `enable`（规格只要求 `status ok`），如不希望检查可删掉 `enabled_field`。
- **重名规则**：首次匹配并输出警告（规格 §3.1）。
- **暂无 Web 写入能力**：面板只读；刷新按钮是唯一会触发动作的入口，且受 token 保护。

## 目录结构

```
cmd/v2sub/              入口（-config / -check / -version）
internal/config/        YAML 配置解析与校验、${ENV} 展开
internal/extract/       JSON 路径解析、数组选择器、端口值解析
internal/provider/      上游拉取（超时/重试/401·403 识别/缓存/最小间隔）
internal/sharelink/     vmess/vless/trojan 链接渲染、订阅 Base64 编码
internal/v2ray/         模板渲染、combined 合并、端口冲突检测、原子写/备份/外部命令
internal/service/       刷新状态机、版本、持久化、应用输出
internal/httpserver/    HTTP 路由、鉴权、ETag
internal/webui/         go:embed 静态面板
docs/                   SPEC.md、WEBUI.md
config.example.yaml     示例配置
template.json           示例 v2ray 服务端模板
bin/v2sub               本机构建的可执行文件（linux/amd64，`go build -trimpath -o bin/v2sub ./cmd/v2sub`）
scripts/                端到端联调脚本（mock_gately.py、e2e.sh、e2e-config.yaml）
```

## 测试

```bash
go test ./...           # 单元测试
go test -race ./...     # 竞态检测
```

覆盖点：JSON 路径（点路径、数组下标、`{name}`、通配、数组选择器、重名、缺失/非法/未启用/状态非 ok）、`IP:端口`/`[IPv6]:端口` 解析与端口范围、`{PORT}` 替换与模板校验、combined 合并与端口冲突（含固定端口）、per_mapping、原子写/备份/命令失败、vmess/vless/trojan 链接、订阅编码、token 鉴权（Header/query/常量时间）、未知 404/非法名 400/不可用 503/错误 token 401、上游失败保留旧快照与 stale、401/403 鉴权错误、版本只在内容变化时递增、重启后从 `state.json` 恢复、Web 面板与只读接口。
