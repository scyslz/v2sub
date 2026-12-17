# Web UI（最小可用只读订阅面板）

> 对应规格 §3.6（SPEC v0.4，由用户在「关键方案：由你拍板」中选择并行开工 Web UI）。

## 访问方式

启动服务后，用浏览器打开 `listen` 地址即可，例如 `http://127.0.0.1:8080/`：

```bash
go run ./cmd/v2sub -config config.yaml
# 浏览器打开 http://127.0.0.1:8080/
```

- 代码默认监听 `127.0.0.1:8080`，示例配置改为 `0.0.0.0:8080`；如需从其他机器访问请使用 `0.0.0.0` 并**务必配置 `token`**（未配置 token 时后端与面板都不鉴权，启动日志会给出警告），且放在反向代理/TLS 之后。
- 页面为单页静态资源（`index.html` / `style.css` / `app.js`），由 `internal/webui` 通过 `go:embed` 打包进二进制，无前端构建步骤、无第三方 JS/CSS 依赖。
- 路由前缀可通过 `admin_prefix`（默认 `/api`）与 `sub_prefix`（默认 `/sub`）配置；面板启动时会请求公开的 `GET /_config` 获取这两个前缀并自动跟随，因此下表中的 `/api/...`、`/sub/...` 均为默认路径，改配置后实际路径随之变化。

## 功能清单

| 区域 | 内容 | 依赖接口 |
| --- | --- | --- |
| 顶栏 | 运行状态徽标（运行正常 / 降级 / 启动中 / 服务不可达）、「立即刷新」按钮 | `GET /healthz`、`POST /api/v1/refresh` |
| 访问令牌 | 填写 token（回车或离开输入框即自动保存）/ 清除令牌（仅在已保存时显示）；保存在浏览器 `localStorage`，作为 `Authorization: Bearer` 发送 |
| 重置订阅 UUID | 令牌卡片下方「重置订阅 UUID」重置全部（带确认）；每个订阅行内「重置此 UUID」只重置该订阅，其他订阅链接不受影响；重置后对应旧地址/二维码失效 | `POST /api/v1/uuid/rotate`、`POST /api/v1/uuid/rotate/<name>` |
| 概况 | 订阅总数、当前可用、当前不可用、最近刷新时间 | `GET /api/v1/subscriptions`、`GET /healthz` |
| 订阅列表 | 名称、可用/陈旧状态、端口、Provider、格式、版本号、更新时间、不可用原因 `error`、提示 `warning` | `GET /api/v1/subscriptions` |
| 单个订阅 | 仅两个操作：「查看」展开 Base64 订阅内容、节点链接列表、JSON（各段点标题旁的「复制」即可复制，节点链接点击即复制）；「复制订阅地址」直接复制可导入客户端的地址 | `GET /sub/<name>`、`GET /sub/<name>?format=json` |
| 全部订阅 | 仅两个操作：「查看全部」展开合并的 Base64 与 JSON 数组；「复制全部订阅地址」 | `GET /sub/all`、`GET /sub/all?format=json` |
| 二维码 | 展开单个或全部订阅后显示「导入二维码」，内容为带 token 的完整订阅地址，手机扫码即可导入客户端 | `GET /qr?text=<订阅地址>` |
| Provider 状态 | 每个上游的 鉴权失败/无数据/陈旧/正常、地址、最近拉取/尝试时间、HTTP 状态码、最近错误、下次刷新时间 | `GET /api/v1/providers` |
| v2ray 输出状态 | 同步/待更新/失败、模式、输出目录、生成文件、最近应用时间、最近刷新错误 | `GET /healthz`（`v2ray` 字段） |

说明：

- 不可用（503）的订阅会以虚线卡片展示原因，查看/复制按钮禁用；`/sub/all` 只合并当前可用的订阅。
- 复制的订阅地址在填写了 token 时会附带 `?token=<token>`，可直接粘贴进 v2ray 客户端导入；面板复制/扫码的单订阅地址使用 `/sub/<该订阅uuid>/<name>`，每个订阅的 uuid 独立，用别的订阅 uuid 会 404；「全部订阅」用独立的 `/sub/<all-uuid>`。uuid 由服务端随机生成并持久化，旧路径 `/sub/<name>` 仍可用。展开面板内的复制操作通过带 `Authorization` 头的请求获取内容。
- 页面每 30 秒静默刷新一次列表与状态；当展开的面板打开或标签页不可见时不自动刷新，避免打断查看，也不会改变任何订阅版本。
- 页面只读：「立即刷新」是唯一会触发状态变更的动作，且仍受后端 token 鉴权保护。

## 安全设计

- 所有动态数据（订阅名、错误原因、上游 URL、节点链接等）只用 `textContent` / `createTextNode` 写入 DOM，不使用 `innerHTML`，避免上游数据导致的 XSS。
- 静态页面本身公开（仅包含页面骨架与脚本，不含任何订阅数据或 token）；所有数据接口保持原有鉴权逻辑不变。
- 原有安全响应头（`X-Content-Type-Options: nosniff`、`Cache-Control: no-store`）对静态资源同样生效。
- 不新增 CORS 配置，不引入第三方来源资源。

## 验证

```bash
go test ./internal/httpserver/ -run TestWebUI -v
```

`internal/httpserver/server_test.go` 中的 `TestWebUI*` 用例用本地 mock Gately 上游启动真实 service 与 HTTP 服务，验证：

1. `GET /`、`/style.css`、`/app.js` 返回 200 且内容类型正确，不遮蔽 `/sub/*`、`/api/v1/*`、`/healthz`；
2. 面板依赖的全部接口返回结构与预期一致（订阅列表元数据、单订阅 Base64/JSON、503 原因、全订阅仅合并可用项、Provider 与 `/healthz` 的 `v2ray` 字段）；
3. 配置 token 时静态页可访问、数据接口无/错 token 返回 401、正确 token（Header 或 `?token=`）返回 200；
4. 面板轮询用到的只读接口并发调用不会改变订阅版本。

另用本地 mock 上游 + 真实服务进程在无头 Chromium（Playwright，1280×900 与 390×844 两种宽度）中打开页面，验证通过：不带 token 时出现 401 提示、填写 token 后加载 4 条订阅（2 可用 / 2 不可用，不可用项原因与按钮禁用正确）、快速连续切换 token 不丢刷新、单个订阅面板显示 Base64/节点链接/JSON、复制订阅地址得到带 `?token=` 的绝对地址、全部订阅面板显示 2 个节点、手动刷新 toast「刷新完成」、移动宽度无横向溢出、无 JS 报错。（本机无中文字体，截图中文显示为方框，属验证环境字体缺失，不影响页面逻辑。）

## 文件

- `internal/webui/webui.go`：`go:embed static` 导出静态资源。
- `internal/webui/static/index.html`：页面骨架。
- `internal/webui/static/style.css`：样式（浅色/深色自适应，无外部字体/资源）。
- `internal/webui/static/app.js`：数据加载与交互（原生 JS，无依赖）。
- `internal/httpserver/server.go`：在 `Handler()` 中注册 `GET /` 静态文件服务。
- `internal/httpserver/server_test.go`：接口与页面测试。
