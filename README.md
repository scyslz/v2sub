# v2sub

从 Gately STUN API 拉取规则，按 **本机 v2ray/xray 的 inbounds 端口 == 规则 `targetPort`** 自动匹配，把匹配到的规则发布为订阅，并把服务端配置写到输出目录。**只读代理配置，不启停 v2ray/xray。** 支持 vless-reality 与 shadowsocks 链接、二维码、每订阅独立 UUID、临时移除（端口仍匹配则刷新后自动加回）。

## 运行

```bash
go build -trimpath -o bin/v2sub ./cmd/v2sub
export GATELY_TOKEN=gtl_xxx          # Gately API 令牌（stun:read）
export SUB_TOKEN=$(openssl rand -hex 16)
cp config.example.yaml config.yaml   # 按需修改
./bin/v2sub -config config.yaml
```

校验配置：`./bin/v2sub -config config.yaml -check`；版本：`./bin/v2sub -version`。

## 配置（config.yaml）

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `listen` | `127.0.0.1:8080` | HTTP 监听，示例为 `0.0.0.0:8080` |
| `data_dir` / `output_dir` | `./data` / `./out` | 状态持久化 / 服务端配置输出 |
| `refresh_interval` | `1m` | 上游刷新间隔 |
| `token` | 空 | 下游访问令牌；空 = 不鉴权并警告 |
| `admin_prefix` / `sub_prefix` | `/api` / `/sub` | 管理与订阅路由前缀，前端自动跟随 |
| `discover_server_ports` | `false` | 启用端口发现（auto_match 下应开） |
| `config_files` / `config_dirs` | 空 | 显式指定代理配置文件 / 目录（*.json） |
| `discover_processes` | `false` | 从运行中 v2ray/xray 的 `-config` 参数补充发现 |
| `auto_match` | `false` | 自动匹配模式（当前实际使用的模式） |
| `provider` | — | 单个上游：`name/url/headers/timeout` |
| `v2ray.template_file` | — | 含 `{PORT}` 的 JSON 模板 |

示例见 `config.example.yaml`；令牌用 `${ENV}` 注入。

## 自动匹配

以本机代理配置里的每个 inbound 为源，遍历其 `port`，到 Gately 规则里找 `targetPort == 该端口` 的规则；命中且规则 `enable=true`、`state.status=ok` 且有公网映射时，自动发布为订阅：

- 客户端链接端口 = 规则 `state.publicAddr` 的公网端口（会变）；
- 服务端配置端口 = 发现的 inbound 端口（固定，对应 Gately 转发目标）；
- 链接参数（uuid / 密码 / reality publicKey / shortId / sni）从代理配置读取并推导（publicKey 由 privateKey 经 X25519 推导）。

失配（端口变、规则停用、STUN 关闭）的项保留在列表并标记原因；可在面板临时移除，若端口仍匹配，下次刷新自动加回。

代理配置（`config_files` / `config_dirs` / 进程发现）在运行时热重载：每次定时刷新与 `POST /v1/refresh` 都会按文件内容指纹检测变化，仅在变化时重新读取并重新生成订阅与 `combined.json`；文件被原子替换、删除、新增或目录内容变化都能感知，内容未变则不会重复写入。最近一次重载时间与错误可通过 `/healthz` 与刷新响应的 `config_reloaded_at` / `config_reload_error` 查看。

## 接口

| 路径 | 鉴权 | 说明 |
| --- | --- | --- |
| `GET /` | 否 | 只读面板（静态内嵌） |
| `GET /healthz` / `GET /_config` | 否 | 健康状态 / 路由前缀（前端用） |
| `GET /qr?text=<url>` | 否 | 文本转 PNG 二维码（无状态） |
| `GET /sub/<uuid>/<name>` / `GET /sub/<all-uuid>` | token | 单订阅 / 全部订阅（旧路径兼容） |
| `GET <admin_prefix>/v1/subscriptions` | token | 订阅元数据 |
| `GET <admin_prefix>/v1/automatch` | token | 自动匹配列表 |
| `POST <admin_prefix>/v1/refresh` | token（Header） | 立即刷新 |
| `POST <admin_prefix>/v1/uuid/rotate[/<name>]` | token（Header） | 重置 UUID |
| `DELETE <admin_prefix>/v1/automatch/<name>` | token（Header） | 临时移除匹配项 |

鉴权：`Authorization: Bearer <token>`；订阅端点也可 `?token=`。

## 反向代理

`sub_prefix`（默认 `/sub`）与 `/qr` 放行给客户端；`admin_prefix`（默认 `/api`）、首页与 `/*` 其他操作挂通用认证。令牌只从服务端环境变量注入，不放到配置或 URL 日志里。

## 测试

```bash
go test ./...
```
