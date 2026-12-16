# Go 订阅端口映射服务 · 需求规格（草案 v0.3）

> 状态：**待用户最终确认**。本文件只定义需求与接口草案，不包含实现代码。
> 工作目录：/home/hq/workspace/v2ray-server-dynmic
> v0.3 变更：确认上游为 **Gately 的 STUN API**；**先不做 Web UI**（核心交付仅 Go 后端）；先在 **debian** 本机验证。
> v0.4 变更（用户拍板）：并行开工，**启用最小可用 Web UI**（内嵌只读订阅查看页，见 §3.6 与 docs/WEBUI.md）；其余规格不变。

## 1. 背景与一句话描述

从 Gately 的 STUN API 拉取规则列表（JSON），按「规则 name + JSON 路径」取出 STUN 穿透得到的公网端口，把端口填入带 {PORT} 占位符的 v2ray 服务端配置模板；同时对下游**发布订阅**：客户端可以拉取**单个订阅**或**所有订阅**的 v2ray 节点信息。

## 2. 已确认结论（来自用户）

| 编号 | 问题 | 结论 |
| --- | --- | --- |
| Q1 | “sutn”具体指什么 | **Gately 的 STUN API**（https://gately.cn ，管理 API）。样例/数据**无需脱敏**。 |
| Q2 | 上游鉴权方式 | **API 请求 Header 授权**：Gately 管理 API 使用 `Authorization: Bearer gtl_xxxx`（令牌在 Gately「API 令牌」页创建，需 `stun:read` 权限）。 |
| Q3 | 上游响应结构 | 见 §3.1（`GET /api/stun/rules` 返回规则数组，带运行状态 `state`）。 |
| Q4 | 是否需要 Web UI | ~~先不做~~ → v0.4 用户拍板 **启用**：内嵌只读 Web UI（`GET /`），展示订阅列表/单订阅/全订阅/状态，复用现有 API，不新增写接口 |
| Q5 | 跨主机部署/验证 | **先在本地 debian 主机验证和构建**，不做跨主机部署。 |

## 3. 功能范围

### 3.1 上游数据源：Gately STUN API

**接口（已核实）**：`GET {base_url}/api/stun/rules`，请求头 `Authorization: Bearer <token>`。
- `base_url` 为 Gately 实例管理地址，默认端口 `16680`（例：`http://192.168.1.2:16680`）。
- 权限：令牌需要 `stun:read`；错误统一返回 `{"error": "说明"}`；令牌缺失/无效返回 401，权限不足返回 403，模块关闭返回 403。
- Gately 管理 API 文档未提及分页与限流；客户端仍按可配置超时/重试/最小拉取间隔处理。

**响应样例（来自 Gately `internal/modules/stun/module.go`，RuleView = Rule + state）**：

```json
[
  {
    "key": "s-abc123",
    "name": "nas",
    "group": "",
    "enable": true,
    "protocol": "tcp",
    "localPort": 50443,
    "targetAddresses": ["192.168.1.21"],
    "targetPort": 443,
    "remark": "",
    "state": {
      "status": "ok",
      "publicAddr": "203.0.113.10:45678",
      "localAddr": "192.168.1.2:50443",
      "stunServer": "stun.example.com:3478",
      "since": "2026-12-15T10:00:00Z",
      "mapping": "...",
      "stats": {}
    }
  }
]
```

**取值要点**：
- 规则以数组返回，`name` 字段为规则名（如 `nas`），`state.publicAddr` 为 `IP:端口` 形式的公网映射地址；`state.status` 为 `ok`（已穿透）等状态，未穿透时 `publicAddr` 为空。
- 本服务的「name」即 Gately STUN 规则名 `name`（若存在重名规则：按首次匹配并输出警告；也可选按 `key` 匹配，见 §3.2）。
- 取不到端口（规则不存在、未启用、状态非 ok、`publicAddr` 为空、无端口部分）→ 该订阅视为当前不可用：不计入 `/sub/all`，单独请求 `/sub/<name>` 返回 503 并在状态中给出原因；不崩溃。
- 仍然保留通用性：provider 的 `url`、`headers` 可配置，JSON 路径可配置；默认配置即适配 Gately。

### 3.2 按 name 取值的 JSON 路径语法

- 点路径：`a.b.c`，从根对象开始；支持**数组下标** `a.b[0].c`（非负整数）与**通配数组** `[*]`。
- **`{name}` 占位符**：路径中可写 `{name}` 作为对象键（读取时替换为查询 name）。
- **数组选择器**（适配 Gately 的规则数组）：
  - `selector: "[*]"`（或 `"rules[*]"` 等路径到数组）
  - `name_field: "name"`（或 `"key"`），`value_field: "state.publicAddr"`
  - 语义：在数组元素中查找 `name_field == name` 的元素，取 `value_field`。
- **`value_field` 取值解析**：
  - 若值为数字或数字字符串：直接作为端口（1–65535）。
  - 若值为 `IP:端口` 或 `[IPv6]:端口` 形式（Gately 的 `publicAddr`）：取冒号后的端口部分；端口非法 → 取值为错误。
  - 若配置了 `status_field` + `status_ok`（可选，默认 Gately 用 `state.status` == `ok`），状态不符时视为不可用。
- 可选额外取值：需要生成配置里的公网 IP 时，可用 `ip_field`（如 `state.publicAddr` 的主机部分）或模板中只替换端口；v1.0 仅强制端口，IP 字段作为可选占位符 {IP} 提供（见 §3.3）。
- 路径不存在/类型不符/非法端口 → 返回清晰错误（provider、路径、name），不崩溃。

### 3.3 动态 {PORT} 与 v2ray 服务端配置生成

- 提供 v2ray **server 端配置模板**（JSON 文本），模板内任意字符串位置出现 `{PORT}` 替换为解析出的端口；同时支持 `{NAME}`（映射名）、可选 `{IP}`（若 provider 值提供）及 `{KEY}`。
- 端口校验：1 ≤ port ≤ 65535；同一份合并配置内端口冲突视为配置错误。
- 生成模式：
  1. `combined`（默认）：所有可用映射合并为一份完整的 v2ray server 配置（单进程），可选 reload。
  2. `per_mapping`：每个映射生成独立的 v2ray server 配置文件（各自端口），适合多实例。
- `apply`：`write_only`（仅原子写文件，默认）| `reload_cmd` | `restart_cmd`（外部命令由部署方提供，不内置特权操作）。
- 写入 `output_dir`，原子写（临时文件 + rename），保留上一版备份；即使模板校验失败也不破坏上一份有效输出。

### 3.4 发布 / 订阅语义

- **发布内容**：对每个可用订阅生成 v2ray 客户端可导入的订阅文本：
  - 默认：v2ray 分享链接（由映射配置的 `client` 段落渲染：protocol、host、port、uuid、alter_id、network、tls 等，`{PORT}` 同样替换），多链接换行后整体 Base64。
  - `?format=json`（或配置 `format: json`）：返回结构化 JSON（name、port、地址、client 字段、版本等）。
- **自动发布**：后台定时（`refresh_interval`）刷新上游并重新渲染；内容变化时版本号 +1（内容哈希），返回 `ETag` / `Last-Modified`。
- **单个订阅**：`GET /sub/<name>` → 该 name 的订阅内容。
- **所有订阅**：`GET /sub/all` → 全部可用订阅合并（Base64 文本每行一个链接；JSON 为数组）。
- 未知 name → 404；name 非法（非 `[A-Za-z0-9._-]`）→ 400；订阅存在但当前不可用 → 503。
- 可选访问令牌 `token`：`?token=xxx` 或 `Authorization: Bearer xxx`；未配置 token 时不做鉴权并给出启动警告。常量时间比较。

### 3.5 管理/状态接口

- `GET /api/v1/subscriptions`：所有订阅元数据（name、port、version、updated_at、stale/可用性、来源 provider、错误原因）。
- `GET /api/v1/subscriptions/<name>`：单个元数据。
- `GET /api/v1/providers`：各 provider 上次拉取时间、状态码、错误、下次刷新时间、是否 stale。
- `POST /api/v1/refresh`：手动触发一次刷新（需 token，若配置）。
- `GET /healthz`：存活与最近刷新时间。

### 3.6 Web UI（v0.4 启用，最小可用只读面板）

- 由 `internal/webui` 以 `go:embed` 内嵌静态资源（`index.html` / `style.css` / `app.js`），注册在 `GET /`，无模板渲染、无前端构建步骤、无第三方依赖。
- 复用既有接口，不新增后端写接口：`GET /api/v1/subscriptions`、`GET /api/v1/subscriptions/<name>`、`GET /api/v1/providers`、`GET /healthz`、`GET /sub/<name>`、`GET /sub/all`、`POST /api/v1/refresh`。
- 功能：
  - 概况：订阅总数、可用数、不可用数、最近刷新时间、运行状态徽标；
  - 订阅列表：名称、可用/陈旧状态、端口、provider、格式、版本号、更新时间、不可用原因与警告；
  - 单个订阅：查看 Base64 内容、查看 JSON、复制订阅地址、复制内容、复制 JSON 地址、复制 JSON；不可用时按钮禁用并显示原因；
  - 全部订阅：查看/复制全部 Base64 与 JSON、复制 `/sub/all` 与 `/sub/all?format=json` 地址；
  - 状态：上游 Provider 表格（鉴权失败/陈旧/无数据、HTTP 状态码、错误、下次刷新）与 v2ray 配置输出状态（模式、目录、文件、最近应用/错误）；
  - 手动刷新按钮调用 `POST /api/v1/refresh`。
- 令牌：静态页面本身公开；数据请求与「立即刷新」使用浏览器 `localStorage` 中保存的 token，经 `Authorization: Bearer` 发送（401 时页面给出填写令牌的提示）。复制出的订阅地址附带 `?token=` 以便客户端导入。
- 安全：所有动态数据仅用 `textContent` 写入 DOM（不使用 `innerHTML`）；静态页面只读，所有状态变更仍走受 token 保护的原有接口；不新增 CORS。

## 4. 配置格式草案（YAML）

```yaml
listen: "127.0.0.1:8080"
data_dir: "./data"
output_dir: "./out"
refresh_interval: "1m"
token: ""                      # 订阅/API 访问令牌，空=不鉴权

providers:
  - name: gately
    url: "http://192.168.1.2:16680/api/stun/rules"
    headers:
      Authorization: "Bearer ${GATELY_TOKEN}"   # Gately API 令牌，需 stun:read
      Accept: "application/json"
    timeout: "10s"
    retries: 2
    min_interval: "5s"
    cache_ttl: "30s"

subscriptions:
  - name: nas                       # 对应 Gately STUN 规则 name
    provider: gately
    port:
      selector: "[*]"
      name_field: "name"
      value_field: "state.publicAddr"
      status_field: "state.status"
      status_ok: "ok"
    client:
      protocol: vmess
      host: "vpn.example.com"
      uuid: "00000000-0000-0000-0000-000000000000"
      alter_id: 0
      network: tcp
      tls: false
      remark: "nas-{PORT}"

v2ray:
  template_file: "./template.json"
  mode: combined                # combined | per_mapping
  apply: write_only             # write_only | reload_cmd | restart_cmd
  reload_cmd: ""
  restart_cmd: ""
```

v2ray 模板示例（template.json，仅示意）：

```json
{
  "log": {"loglevel": "warning"},
  "inbounds": [
    {
      "listen": "0.0.0.0",
      "port": {PORT},
      "protocol": "vmess",
      "settings": {"clients": [{"id": "00000000-0000-0000-0000-000000000000"}]},
      "tag": "{NAME}"
    }
  ],
  "outbounds": [{"protocol": "freedom"}]
}
```

## 5. 验收标准（后续步骤逐条对照）

1. `go build ./...` 与 `go test ./...` 通过；单元测试覆盖：JSON 路径（点路径、数组下标、`{name}`、数组选择器按 name 匹配、`IP:端口` 解析、缺失/非法值/状态非 ok）、`{PORT}` 替换、端口校验、冲突检测、订阅渲染、单订阅/全订阅、token 鉴权、上游失败保留旧快照。
2. 用本地 mock Gately 上游（`GET /api/stun/rules`，校验 `Authorization: Bearer` 请求头）启动服务后：
   - `GET /sub/<name>` 返回该 name 的 Base64 订阅，端口等于 `state.publicAddr` 的端口；
   - `GET /sub/all` 返回全部可用订阅合并结果；
   - 未知 name 404、非法 name 400、token 错误 401、规则未穿透/缺失 503；
   - 上游端口变化后，`refresh_interval` 内或 `POST /api/v1/refresh` 后订阅内容与生成的 v2ray 配置更新，版本号变化；
   - 上游故障（超时/非 2xx/坏 JSON）时继续提供最后一次成功快照，状态接口标记 stale；上游 401/403 时明确报鉴权错误。
3. 生成的 v2ray server 配置文件为合法 JSON，所有 `{PORT}` 已替换，combined 模式端口不冲突。
4. 示例配置、模板与 README（快速开始、Gately 令牌与权限、配置说明、接口说明）齐全。
5. 独立审查步骤通过（正确性、边界、安全、可维护性）。

## 6. 非目标

- ~~不做 Web UI~~；v0.4 起仅做**最小可用只读订阅查看页**（内嵌静态资源，无前端框架、无构建链），不做用户注册/编辑配置/批量管理等后台功能。
- 不实现 v2ray 内核，不管理 TLS 证书/域名/DNS；仅生成配置并可选调用外部 reload 命令。
- 不做跨主机部署；仅在本机 debian 验证和构建。
- 不改动 Gately（不调用其写接口）；只读拉取 `/api/stun/rules`。
- 不做多租户、用户注册、计费、RBAC；不做上游分页、过滤表达式、递归下降。
- 不内置任何密钥；`${GATELY_TOKEN}` 从环境变量注入，不提交密钥。

## 7. 验证环境

- 已配对主机：仅本机 `debian`（在线，linux，工作目录 /home/hq/workspace/v2ray-server-dynmic）。
- 本机具备：Go 1.27.4、Docker、systemd；**未安装** v2ray/xray 二进制。
- 验证方式：本机 `go test` + `go build`；用本地 mock 上游联调；生成的 v2ray 配置做 JSON 合法性与占位符检查（如 Docker 可拉取 v2ray 镜像则追加 `v2ray test -c`）。
- 如后续要接真实 Gately 实例：设置 `GATELY_URL` 与 `GATELY_TOKEN`（stun:read）即可，无需改代码。
