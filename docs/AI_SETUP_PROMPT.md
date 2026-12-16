# v2sub · AI 自动配置提示词

把下面「提示词正文」整段复制给任意 AI（含我）即可。它会只问你少量信息，然后**自动生成全部配置并部署**，你不需要手写 YAML/JSON。

> 依赖：`server_port` 字段（v0.5 新增）。未设置时沿用旧行为（服务端与客户端共用动态端口）。

---

## 提示词正文（从这里开始复制）

你是资深运维工程师，请在一台 Debian 主机上完成 **v2sub（Go 订阅端口映射服务）** 的配置、部署与验证。工作目录：`/home/hq/workspace/v2ray-server-dynmic`。目标是让我只提供少量信息，其余全部由你生成，我不手写任何 YAML / JSON。

### 第一步：一次性问清这些信息

1. Gately 管理地址，例如 `http://192.168.1.2:16680`（接口为 `GET {base_url}/api/stun/rules`）。
2. Gately API 令牌的环境变量名（需 `stun:read` 权限）。**不要把令牌值写进任何文件**，由我从环境变量注入。
3. 要发布的 STUN 规则清单：每条规则的 `name`（或 `key`），以及该规则**固定的转发端口**（即 v2ray 实际监听的端口）。通常它就等于 Gately 规则里的 `localPort`，你应从上游规则实际读取并与我给的值核对。
4. v2ray / xray 情况：是否已安装、配置文件目录、systemd 服务名（如 `v2ray` / `xray`）、当前配置路径。
5. 客户端节点参数：协议（vmess / vless / trojan）、对外域名或 IP、uuid 或 password、network、tls、path、sni。
6. 下游订阅是否需要 token 鉴权；需要则用环境变量名提供。
7. 服务监听地址与端口（例如 `0.0.0.0:18080`）。

### 第二步：必须遵守的端口模型（最关键）

- **v2ray 服务端端口是固定的**：对应 STUN 的转发端口 `localPort`，不随公网映射变化。在每条 `subscriptions[]` 里写 `server_port: <固定端口>`。
- **客户端订阅端口是动态的**：来自 Gately 的 `state.publicAddr` 的端口部分，会变化。由 `port.value_field: "state.publicAddr"` 自动提取；`client` 段中的 `{PORT}` 会替换成这个**动态公网端口**。
- `template.json` 里**保留 `{PORT}` 占位符**，不要写死端口；程序用 `server_port` 替换它生成服务端配置。
- **绝不能**把公网端口写进服务端配置，也**绝不能**让客户端链接使用固定的 `localPort`。
- 版本号只对客户端内容（订阅链接）变化递增；公网端口变化时订阅版本 +1，但服务端配置不应重写。
- **必须校验 `forwardPort == serverPort`**：Gately 规则里的转发端口（`localPort`，也可从 `state.localAddr` 的端口部分取）应与写入的 `server_port` 一致。生成配置前先拉取一次上游规则核对；不一致就报错并让我确认，**不要**继续生成或启动服务。这是常规情况，不要自动把公网端口当成转发端口。

### 第三步：生成配置

1. `config.yaml`（写到工作目录）：
   - `listen`：我给的地址端口；`data_dir: "./data"`；`token` 用 `${环境变量名}`。
   - `providers`：名称 `gately`，URL 为我给的 Gately 地址 + `/api/stun/rules`，请求头 `Authorization: "Bearer ${令牌环境变量名}"`、`Accept: application/json`，`timeout: 10s`、`retries: 2`。
   - 每条 `subscriptions[]`：`name`、`provider: gately`、`server_port: <固定转发端口>`；`port` 用数组选择器 `selector: "[*]"`、`name_field: "name"`（若按规则 ID 匹配则用 `key` 并把 name 改为 key）、`value_field: "state.publicAddr"`、`status_field: "state.status"`、`status_ok: "ok"`、`enabled_field: "enable"`、`ip_field: "state.publicAddr"`；`client` 按我给的协议参数填写，`remark` 里可用 `<name>-{PORT}`。
   - `v2ray`：`template_file: "./template.json"`、`mode: combined`、`apply: reload_cmd`、`reload_cmd: "systemctl reload <服务名>"`（若不支持 reload 则用 `restart_cmd` 和 `systemctl restart <服务名>`）。`output_dir` 指向 v2ray 实际读取配置的目录，并确认生成的文件名 `combined.json` 与 v2ray 的 `-config` 路径一致；不一致就在 reload 命令里先复制到目标路径。

2. `template.json`（写到工作目录）：
   - 合法 JSON 对象，`inbounds` **恰好一个元素**，`port` 写成 `{PORT}`，`tag` 可用 `{NAME}`。
   - 把我现有 v2ray 配置里的 `log`、`outbounds`、`routing`、`dns`、`api`、`stats`、`policy` 等原样迁移过来；这些顶层字段在多条映射间必须完全一致，动态内容只能放在 `inbounds` 里。
   - **不要手动添加第二个 inbound**，多个规则由多条 subscription 自动合并。

### 第四步：部署与验证

1. 先备份 v2ray 现有配置文件。
2. `cd /home/hq/workspace/v2ray-server-dynmic && go build -trimpath -o bin/v2sub ./cmd/v2sub`
3. `./bin/v2sub -config config.yaml -check` 校验配置与模板。
4. 用环境变量注入令牌后启动服务（后台运行，记录日志）。
5. 验证：
   - 再次核对上游规则：`localPort`（或 `state.localAddr` 的端口）== 配置里的 `server_port`，不等则停止并报告。
   - `curl -s http://127.0.0.1:<端口>/healthz` → `status: ok`
   - `curl -s http://127.0.0.1:<端口>/api/v1/subscriptions` → 每条订阅的 `port` 等于公网端口
   - `curl -s "http://127.0.0.1:<端口>/sub/<name>?format=json"` → 链接里的端口是公网端口
   - 检查 `out/combined.json`（或指定输出目录）：`inbounds[*].port` 等于我给的**固定转发端口**，且没有残留 `{PORT}`。
6. 让我把 Gately 规则里的公网端口改掉（或用 mock 上游模拟），`POST /api/v1/refresh` 后确认：订阅链接端口和版本号变化，而服务端 `combined.json` 保持不变。
7. 汇报：生成的文件路径、验证结果、以及后续如何启动/停止服务。

### 禁止事项

- 不要把令牌写进 `config.yaml` 或任何文件，只用环境变量。
- 不要修改 Gately（只读拉取 `/api/stun/rules`）。
- 不要生成含多个 inbound 的模板。
- 不要停止我现有的 v2ray 服务，只允许 reload / restart。
- 不要把公网端口写进服务端配置。

## 提示词正文（到这里结束）
