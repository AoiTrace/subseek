<div align="center">
  <img src="frontend/public/images/logo.svg" alt="Subseek Logo" width="96" height="96" />
  <h1>Subseek</h1>
  <p>轻量级多服务器代理编排、套餐拼车计费、可视化转发画布与多端订阅管理平台（MIT 开源）</p>
  <p>
    <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/License-MIT-0EA5E9.svg" /></a>
    <a href="https://github.com/AoiTrace/subseek/releases"><img alt="Releases" src="https://img.shields.io/github/v/release/AoiTrace/subseek?color=6366F1" /></a>
    <a href="https://github.com/AoiTrace/subseek/pkgs/container/subseek"><img alt="GHCR" src="https://img.shields.io/badge/GHCR-aoitrace%2Fsubseek-2496ED?logo=docker&logoColor=white" /></a>
  </p>
</div>

---

## 项目简介

**Subseek** 是一个基于 **Go + React 19 + 纯 Go SQLite（`modernc.org/sqlite`，WAL 模式）** 构建的自托管分布式节点编排与多客户端订阅管理平台。项目以 **MIT License** 完全开源，**无任何许可证验签门控、无服务器/节点/用户数量限制、无第三方遥测追踪脚本**，单二进制内嵌前端静态资源，开箱即用。

Subseek 采用轻量解耦的双仓库架构（外围扩展模块均为**按需开关驱动，未启用时零后台轮询协程与零额外常驻开销**）：

| 仓库 | 定位 | 许可证 |
| :--- | :--- | :--- |
| **[AoiTrace/subseek](https://github.com/AoiTrace/subseek)**（本仓库） | Master 控制面（Web 控制台、多端订阅转换、套餐计费、8 维账本、ACME 证书、转发画布、探针、TG Bot、联邦与 MCP） | MIT |
| **[AoiTrace/subseek-agent](https://github.com/AoiTrace/subseek-agent)** | 受控节点 Agent（内嵌扩展 Xray 内核、零拷贝热限速、三引擎端口转发、TOA/UOA 真实 IP 透传、反向隧道与网络质量探测） | MIT（外部依赖见 `THIRD_PARTY_NOTICES.md`） |

> **开源声明**：本项目为独立社区开源项目（非官方分支），订阅基础层演进自 [iluobei/miaomiaowu](https://github.com/iluobei/miaomiaowu)（MIT），完整保留原始版权声明，与原项目无官方隶属关系。

---

## 核心特性全景

### 1. 多服务器 Master-Agent 管控与 41 种协议组合向导
- **3 种连接模式 & 高可用回退**：支持 `WebSocket`、`HTTP`、`Pull` 三模式自动重连，HMAC-SHA256 请求防重放校验，最多 5 个备用主控地址与独立 Agent 通信域名。
- **3 种服务器角色**：`完整节点 (full)`、`仅监控/转发节点 (monitor_only)`、`精简落地节点 (lite_landing，适配 128MB NAT/家宽小鸡)`。
- **内嵌 / 外置 Xray 在线热切换**：配合 `subseek-agent` 原生支持 **VLESS（含 Reality / XHTTP 上下行分离）、VMess、Trojan、Shadowsocks / SS2022、Hysteria2、AnyTLS（含 Reality）、Snell（v4–v6）、Mieru（TCP/UDP）、Naive、SSH、WireGuard、SOCKS5、HTTP** 等 41 种合法协议组合，三步可视化向导实时预览配置。
- **高级路由与自偷编排**：内置共享 REALITY 优选域名池（16 并发批量延迟探测）、Reality「偷自己」Unix Socket 回落、整节点落地、按 `rule.user` 分流的虚拟**路由出站**，以及 `/user-exits` 用户独享出口批量绑定。
- **ACME 自动证书与流式运维**：支持 Let's Encrypt / ZeroSSL（DNS-01 泛域名 6 大 DNS 服务商 / Standalone / Webroot）自动签发续期并原子部署至远程 Nginx；支持 SSE 实时终端进度展示。

### 2. 零拷贝实时热限速、套餐拼车与 8 维流量账本
- **两级实时限速 & 动态自动限速（SpeedMonitor）**：支持「套餐默认 + 单用户/单节点覆写」下载带宽、最大并发连接数、最大同时在线 IP 数（`reject` / `kick_oldest`）WebSocket 热推送即时生效（已建立长连接中途热调速；XTLS-RPRX-VISION 未限速时保持 Linux `splice` 零拷贝直通）；支持 `sustained`（持续超速）与 `burst`（窗口突发）自动阶梯限速与冷却恢复。
- **多套餐拼车与秒级断权**：单用户多套餐实例、单/双向（`×1/×2`）与单节点倍率计费、自然日/固定日重置；到期或超额**秒级推送 `delta.remove_users` 移除节点凭据**或自动降级备用套餐；内置防双花兑换码核销（`/redeem-codes`）。
- **流量大盘与 8 维日账本（`/traffic-ledger`）**：仪表盘/用户/节点 Treemap/服务器配额耗尽散点预测与 60 天续费日历 4 视图；支持按服务器、用户、节点、连接 IP（离线 `ip2region` 归属地）、网速峰值、转发、逐跳转发链、未归属对账 8 维查询与安全 CSV 导出。

### 3. DAG 可视化转发画布、用户自助转发与真实 IP 透传
- **双模式编排**：支持 `/forward` 经典三段式与 `/forward/canvas/new` **DAG 拖拽连线画布**（端口段批量映射、环路/角色静态拓扑校验、Cloudflare/Webhook 入口 DNS 联动、逐跳延迟探测与 `iperf3` / 内置 TCP 吞吐测速）。
- **三引擎回退与真实 IP 透传**：`nftables → iptables → relay` 自动降级（规则热同步无损保留未上报流量增量），支持 PROXY Protocol Sticky IP 连接保持、TCP `PROXY v1/v2` / `TOA` 及 UDP `UOA ("SSUO")` 客户端真实来源 IP 逐跳透传，以及反向隧道接入精简落地。
- **自助转发配额（`/my-forward`）**：可按套餐授权普通用户自助创建端口转发，限制可用入口链、规则条数、带宽上限与 `0.1x–100x` 转发计费倍率。

### 4. 伪装/独立探针、三网回程与 24 项流媒体/AI 解锁矩阵
- **伪装与外置探针**：支持 `/probe` 伪装探针模式（可隐蔽原 `/login` 登录入口，支持 `?unlock=1` 解锁），以及 `X-Subseek-Probe-Token` 常量时间鉴权的 `/api/public/probe-servers`、`probe-ws`、`probe-series` 脱敏接口（零真实 IP/端口泄露），含 3D 地球、7 项高级洞察与多跳拓扑延迟图。
- **网络质量与解锁巡检**：按需调度电信/联通/移动三网 Ping 矩阵与 P50/P95 抖动丢包告警、三网回程 ASN 线路识别、**24 项流媒体/AI/平台解锁检测**（Netflix、Disney+、YouTube、ChatGPT、Gemini、Claude、TikTok、Steam 等）及多源共识节点被墙/恢复自动公告。

### 5. 多端订阅引擎、测速工作台、TG MiniApp、联邦与 AI MCP
- **12+ 客户端订阅与模板 Diff**：自动输出 Clash/Mihomo、Surge、Loon、Quantumult X、Shadowrocket、sing-box、Stash、Egern、V2Ray 等格式；支持 V2/V3 模板、原始模板 vs 渲染成品 **Diff 对比预览**、聚合订阅、规则集缓存与 `goja` JS 覆写脚本。
- **悬浮多线程测速工作台**：支持主控本机与反向 WSS 家用测速端、`1/8/16/32/64` 线程、`1M–16M` 包大小、Cloudflare 204 去冷启动延迟、出口 IP 回显与历史测速曲线。
- **内置 TG Bot & Mini App（`/tg-app`）**：WebApp `initData` HMAC 鉴权，支持自助查流量/订阅、`/start <code>` 兑换、`7/3/1` 天临期 TG+SMTP 提醒、续费申请审批与定向脱敏公告。
- **X25519 ECDH 跨主控联邦（`/federation`）**：Owner-Consumer 分享服务器与共享套餐，基于 `HTTPS + X25519 ECDH + HKDF-SHA256 + AES-256-GCM + 全方法请求签名` 保护 `/api/child/*` 白名单网关，支持固定入站前缀隔离与多维配额约束。
- **按需 Headscale 组网 & `/mcp` AI 运维接口**：内置按需托管的 Headscale + DERP 异地组网（`/mesh`）；支持签发细粒度 `ssk_*` Scoped Token（含 IP 白名单）并通过 `/mcp` Streamable HTTP 一键接入 Claude Code / Cursor / Codex。
- **自定义品牌、高级黑金/液态玻璃主题与远程 CSS（`/branding`）**：首屏零闪烁品牌注入、毛玻璃/壁纸透明度调节及防 SSRF / 防 CSS-XSS 的多配置自定义 CSS；内置一键从旧版数据库无损导入并自动认领远程 Xray 入站向导（`/migrate-legacy`）。

---

## 快速部署

### 方式 1：Docker Compose（推荐）

```bash
curl -fsSLO https://raw.githubusercontent.com/AoiTrace/subseek/main/docker-compose.yml
docker compose up -d
```

### 方式 2：Docker 单命令

```bash
docker run -d \
  --name subseek \
  --restart unless-stopped \
  -p 8080:8080 \
  -e TZ=Asia/Shanghai \
  -v $(pwd)/data:/app/data \
  -v $(pwd)/subscribes:/app/subscribes \
  -v $(pwd)/rule_templates:/app/rule_templates \
  ghcr.io/aoitrace/subseek:latest
```

常用环境变量：

| 环境变量 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `PORT` | `8080` | HTTP 监听端口 |
| `DATABASE_PATH` | `data/traffic.db`（容器内 `/app/data/traffic.db`） | 纯 Go SQLite 数据库文件路径（自动启用 WAL） |
| `LOG_LEVEL` | `info` | 日志级别（`debug` / `info` / `warn` / `error`） |
| `SUBSEEK_MASTER_KEY` | 自动生成于 `data/.subseek.key` | 敏感凭据落盘加密主密钥（AES-256-GCM） |
| `SUBSEEK_MASTER_URL` | 空（可在面板设置） | 主控对外访问 URL（用于生成 Agent 安装命令与 MCP 配置） |

### 方式 3：Linux 一键安装脚本（systemd，支持 `amd64` / `arm64`）

```bash
# 安装并启动服务
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/install.sh | sudo bash

# 在线升级（保留全部数据）
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/install.sh | sudo bash -s update

# 卸载服务
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/install.sh | sudo bash -s uninstall
```

受控端服务器可在主控面板「服务管理 → 添加服务器」中生成专属一键安装命令，自动部署 [subseek-agent](https://github.com/AoiTrace/subseek-agent)。

---

## 本地开发与构建

### 环境要求
- Go 1.26+（已在 Go 1.27 Linux 环境下完整验证，`CGO_ENABLED=0`）
- Node.js 20+（npm / pnpm）

```bash
# 1. 构建前端静态资源（自动输出至 internal/web/dist）
cd frontend
npm ci
npm run build
cd ..

# 2. 编译单二进制主控
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o subseek ./cmd/server

# 3. 运行全量竞态与端到端测试
go test -race ./...
```

---

## 模块化目录结构

```text
.
├── cmd/server/              # 主控启动入口、路由装配与双进程 E2E 测试
├── docs/ARCHITECTURE.md     # Master ↔ Agent 跨仓通信协议与架构契约
├── frontend/                # React 19 + Vite 7 + TanStack Router + TailwindCSS 4 前端
│   └── src/features/        # 按领域拆分的独立前端模块 (forward/probe/tgbot/speedbench/federation/mesh/mcp/branding)
├── internal/
│   ├── acme/                # Let's Encrypt / ZeroSSL ACME v2 签发与 6 大 DNS-01 适配
│   ├── agenthub/            # WS/HTTP/Pull Agent 控制中心、HMAC 鉴权与 SSE 流式运维
│   ├── auth/                # 会话令牌、TOTP 双因素与 Passkey (WebAuthn)
│   ├── backupstore/         # WebDAV / S3 / Google Drive 自动加密备份
│   ├── billing/             # 多套餐拼车、倍率计费、秒级断权/降级与防双花兑换码
│   ├── branding/            # 首屏无闪烁品牌注入、黑金/液态玻璃主题与安全自定义 CSS
│   ├── federation/          # X25519 ECDH + AES-256-GCM 跨主控分享服务器与共享套餐网关
│   ├── forward/             # 经典/DAG 画布转发编排、拓扑校验、DNS 联动与自助转发配额
│   ├── handler/             # HTTP API、多端订阅下发与跨模块窄接口装配
│   ├── ledger/              # 流量大盘 4 视图、离线 ip2region 与 8 维流量日账本
│   ├── mcp/                 # Scoped API Token (ssk_*) 与 MCP Streamable HTTP 服务端
│   ├── mesh/                # 按需启停的 Headscale + DERP 异地组网托管（关闭零开销）
│   ├── notify/              # Telegram / SMTP / 飞书 / 钉钉 / Bark / Server酱 事件分发
│   ├── probe/               # 伪装/外置探针、7 项高级洞察、三网监控与被墙共识检测
│   ├── ratelimit/           # 两级限速推送与 sustained/burst 动态自动限速状态机
│   ├── scriptengine/        # goja JavaScript 订阅覆写引擎
│   ├── speedbench/          # 多线程测速工作台调度、反向 WSS 测速端与模板渲染 Diff
│   ├── storage/             # 纯 Go SQLite (WAL + 外键约束 + AES-256-GCM) 存储与旧库无损迁移
│   ├── tgbot/               # 内置 Telegram Bot、Mini App WebApp 鉴权、续费审批与定向公告
│   ├── web/                 # //go:embed 静态资源托管与动态 PWA 注入
│   └── xraywizard/          # 41 种协议组合构建器、Reality 域名池、偷自己与路由/专属出站
├── proxy_groups/            # 预置代理组模板
└── rule_templates/          # 内置 V3 规则模板
```

---

## 许可证与致谢

本项目基于 **[MIT License](LICENSE)** 开源，第三方依赖说明详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)（如适用）及 [LICENSE](LICENSE)。

- 基线致谢：`iluobei/miaomiaowu`（MIT）与 `github.com/MMWOrg/mmwX-plugins/proxyparser`（MIT）
- 规则集致谢：`MetaCubeX/meta-rules-dat`、`Aethersailor/Custom_OpenClash_Rules`、`blackmatrix7/ios_rule_script`
