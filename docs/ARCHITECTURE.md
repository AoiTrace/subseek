# Subseek 双仓架构与接口契约规格书

> 本文档为 `Subseek` 主控端（`github.com/AoiTrace/subseek`）与受控端（`github.com/AoiTrace/subseek-agent`）的权威架构契约，用于指导多个并发 Worker 零冲突并行开发 Steps 1–3 全部能力。

- **许可证策略**：两个仓库所有自研源码 **100% 为纯 MIT License**；无任何许可证验签、槽位或功能配额限制。第三方外部模块保持各自原始开源许可证，并统一通过 `THIRD_PARTY_NOTICES.md` 声明。
  - `subseek/LICENSE`：保留 `iluobei (miaomiaowu v0.10.1)` 与 `Sat Naing (shadcn-admin)` 原始 MIT Copyright 声明，并追加 `Copyright (c) 2026 AoiTrace and Subseek Contributors`（第三方依赖清单见 `subseek/THIRD_PARTY_NOTICES.md`）。
  - `subseek-agent/LICENSE`：`Copyright (c) 2026 AoiTrace and Subseek Contributors`。
  - `github.com/iluobei/Xray-core-mmwx`（MPL-2.0）仅在 `subseek-agent` 中作为**未修改的外部 Go Module 依赖**通过 `replace` 引入，严禁复制或修改其源码入库（详见 `subseek-agent/THIRD_PARTY_NOTICES.md`）。
- **构建与验证环境**：所有后端编译、`go test -race ./...`、前端 `tsc` / `vite build` 及双端实机联调均统一在 **WSL2 `kali-linux`（工作区根目录 `subseek/` 与 `subseek-agent/`，Go `1.27.4` + Node `v24.24.0` + pnpm `12.30.1`）** 执行，不在 Windows 宿主直接构建。

---

## 1. 双仓目录结构与无冲突模块分片边界

### 1.1 主控端仓库 `subseek/`

模块名：`github.com/AoiTrace/subseek`（远端 `origin`: `https://github.com/AoiTrace/subseek.git`；上游 `upstream`: `https://github.com/iluobei/miaomiaowu.git`，push 已禁用为 `no_push`）。

> [!NOTE]
> 基线 `v0.10.1` 根目录存在一个上游误提交的 46MB Mach-O arm64 二进制 `server`（非源码），后续清理/品牌 Worker 可 `git rm server` 并确认 `.gitignore` 忽略构建产物。

| 模块分片（并发 Worker 归属） | 独占目录 / 文件边界 | 职责说明 |
| :--- | :--- | :--- |
| **W1: 品牌替换与 MIT 合规** | `frontend/index.html`, `frontend/site.json`, `frontend/SITE_CONFIG.md`, `frontend/public/images/**`（新 Subseek SVG 图标）, `frontend/src/components/layout/**`, `frontend/src/components/mmwx-dialog.tsx`（移除或替换）, `internal/web/pwa.go`, `internal/web/handler.go`（占位符 `MMW_*` → `SUBSEEK_*`）, `internal/notify/channel_*.go`（品牌文案）, `internal/handler/two_factor.go`（Issuer 文案）, `internal/auth/token_store.go`（`contextKey`）, `internal/handler/traffic_summary.go`（UA）, `README.md`, `install.sh`, `quick-install.sh`, `build.sh`, `scripts/**`, `rule_templates/*.yaml`, `proxy_groups/*.json` | 彻底清除上游历史品牌文案、旧统计脚本与旧图标；生成全新 `Subseek` SVG 图标并替换 favicon/logo/PWA manifest；保留 `mmwX-plugins/proxyparser` 外部 MIT 依赖引用不变（仅替换自研文案与域名）。 |
| **W2: 纯 Go SQLite (WAL) 存储层与无损迁移** | `internal/storage/traffic.go`（仅 PRAGMA `foreign_keys=ON` 挂接与 `migrate()` 调用点）, 新增 `internal/storage/schema_subseek.go`, `internal/storage/servers.go`, `internal/storage/packages.go`, `internal/storage/ratelimit.go`, `internal/storage/ledger.go`, `internal/storage/acme.go`, `internal/storage/migrate_mmw.go`, `internal/storage/*_test.go` | 唯一 SQLite 驱动 `modernc.org/sqlite`（禁用 PostgreSQL）。实现全部新表 CRUD、WAL/busy_timeout/foreign_keys 初始化、原版 `miaomiaowu` 数据库 `ATTACH DATABASE` 事务无损迁移（保持短链与 UUID 不变）。 |
| **W3: Master ↔ Agent 中心、31+ 协议向导、ACME 与转发编排** | 新增 `internal/agenthub/`（WS/HTTP/Pull 会话注册、HMAC 鉴权、心跳、SSE 运维任务转发、配置全量/增量下发、限速热推送、在线 IP 与流量聚合接收）, 新增 `internal/xraywizard/`（31+ 协议组合构建器、JSON 校验预览、Reality「偷自己」Nginx socket 回落配置、整节点落地/按用户路由出站、远程入站认领）, 新增 `internal/acme/`（Let's Encrypt / ZeroSSL + DNS-01 / Standalone / Webroot 自动签发与续期）, 新增 `internal/handler/servers.go`, `internal/handler/xray_inbounds.go`, `internal/handler/reality_domains.go`, `internal/handler/acme.go`, `internal/handler/user_exits.go`, `internal/handler/migrate_mmw.go` | 负责远程服务器（`full`/`monitor_only`/`lite_landing`）、分组、全局共享负载均衡器、流量配额、入站向导、Reality 16 并发优选域名池、ACME 证书管理及 Agent SSE 流式运维 API。 |
| **W4: 套餐拼车、实时/自动限速、兑换码与 8 维账本** | 新增 `internal/billing/`（多套餐实例生命周期、单/双向与节点倍率计费、到期/超额断权与自动降级调度器）, 新增 `internal/ratelimit/`（两级优先级合并器 + `SpeedMonitor` `sustained`/`burst` 自动限速状态机）, 新增 `internal/ledger/`（8 维日账本聚合、`ip2region` 接口扩展、配额耗尽预测、CSV 导出）, 新增 `internal/handler/packages.go`, `internal/handler/ratelimit.go`, `internal/handler/redeem_codes.go`, `internal/handler/traffic_ledger.go` | 套餐创建/绑定/凭据同步、自动移除过期用户 Xray 凭据、实时限速推送、自动限速审计、兑换码管理、流量大盘 4 视图与 8 维明细接口。 |
| **W5: 前端页面与路由集成** | `frontend/`（建议 W1 完成后或按目录分片：`src/routes/` 新增 `xray-servers.tsx`, `packages.tsx`, `traffic-ledger.tsx`, `certificates.tsx`, `user-exits.tsx`, `redeem-codes.tsx`, `migrate-from-mmw.tsx`；`src/components/servers/`, `src/components/packages/`, `src/components/xray-wizard/`, `src/components/ledger/`, `src/components/certificates/`；`src/lib/api/` 新增对应客户端） | 基于既有 React 19 + TanStack Router v1 + TanStack Query v5 + Radix UI + Tailwind v4 + Recharts v3 构建新页面，并同步更新 `cmd/server/main.go` 的 `reservedFrontendRoutes`（防短链暴力探测误封新路由）。 |
| **共享胶水点（串行合入 / 主架构师统筹）** | `cmd/server/main.go`（路由挂载、后台调度器启动、`reservedFrontendRoutes`）, `frontend/src/routeTree.gen.ts`（自动生成）, `go.mod` / `go.sum` | 各 Worker 在各自包内暴露 `RegisterRoutes(mux, deps)` 或标准 `http.Handler` 构造函数，最后由集成步骤统一在 `cmd/server/main.go` 接线，避免多 Worker 冲突编辑。 |

### 1.2 现有基线（`v0.10.1`）关键事实速查

- **数据库**：`internal/storage/traffic.go` 已使用纯 Go `modernc.org/sqlite v1.39.1`，`db.SetMaxOpenConns(1)`，已启用 `PRAGMA journal_mode=WAL;`、`PRAGMA busy_timeout=5000`、`PRAGMA synchronous=NORMAL`、`PRAGMA journal_size_limit=67108864`。**注意：基线尚未启用 `PRAGMA foreign_keys=ON`**，W2 接入新表时须在检查存量引用一致性后启用。
- **鉴权中间件**：`internal/auth` 提供 `auth.RequireToken(tokenStore, next)` 与 `auth.RequireAdmin(tokenStore, userRepo, next)`，支持密码（bcrypt）+ TOTP 2FA + Passkey (WebAuthn) + Turnstile。
- **路由与中间件栈**（`cmd/server/main.go`）：`withCORS` → `silentModeManager.Middleware` → `handler.OperationAuditMiddleware` → `http.ServeMux`。`reservedFrontendRoutes` 需登记所有新增单段纯字母数字 SPA 路由。
- **前端构建嵌入**：`internal/web/handler.go` 使用 `//go:embed all:dist`（`frontend/` 构建输出至 `internal/web/dist`）。仓库保留 `internal/web/dist/.gitkeep` 且内置 `fallbackIndexHTML`，干净检出无需预先执行 `npm run build` 即可直接通过 `go build ./...` 与 `go test ./...`（正式发行构建前仍应执行前端 `npm run build` 以内嵌完整 Web 控制台）。
- **既有能力**：`internal/speedtest`（mihomo 测速 + `speedtester_ws.go` 反向 WS）、`internal/notify`（6 渠道推送）、`internal/backupstore`（WebDAV/S3/GDrive 加密备份）、`internal/scriptengine`（goja JS 覆写）、`github.com/MMWOrg/mmwX-plugins/proxyparser v0.4.6`（MIT 订阅转换）。
- **无授权限制**：基线无任何 license 验签或槽位配额代码；`internal/handler/panel_wallpaper.go` 注释已明确无授权门控；`frontend/src/components/mmwx-dialog.tsx` 仅为对比弹窗 UI，交由 W1 移除/替换。

### 1.3 受控端仓库 `subseek-agent/`

模块名：`github.com/AoiTrace/subseek-agent`（远端 `origin`: `https://github.com/AoiTrace/subseek-agent.git`）。

| 模块分片 | 独占目录 / 文件边界 | 职责说明 |
| :--- | :--- | :--- |
| **A1: 协议定义与主控客户端** | `internal/protocol/`（共享 JSON 消息信封、HMAC 签名/验签、版本校验）, `internal/control/`（WS / HTTP / Pull 三模式客户端、最多 5 个备用主控地址故障转移、独立 Agent 通信域名、重连退避） | 实现与 Master `/api/agent/*` 的全双工通信、心跳、注册、指令接收与 SSE 运维回流。 |
| **A2: 运行时引擎与限速内核** | `internal/xray/`（`external` gRPC 与 `embedded` `Xray-core-mmwx` 在线热切换、confdir 合并、GeoIP/GeoSite 校验）, `internal/limiter/`（`RateWriter` 令牌桶、`VisionLimiterHook` 桥接、用户级并发连接数 & 在线 IP 追踪器、零开销直通快路径） | 内嵌 `Xray-core-mmwx`，暴露动态入站/出站/用户增删与实时限速热更新接口，定期采集流量增量与在线 IP 快照。 |
| **A3: 运维与网络执行器** | `internal/nginx/`（Nginx 安装/站点配置/TLS 证书热部署与回滚）, `internal/forward/`（`relay` 用户态 / `iptables` / `nftables` 自动回退转发引擎、真实 IP 透传配置）, `internal/probe/`（16 并发 Reality SNI 域名 TCP/TLS 延迟探测、系统指标/网卡流量 `/proc/net/dev` 采集）, `internal/ops/`（SSE 流式命令执行、Agent 自升级、Geodata 更新） | 严格限定可执行操作白名单与参数校验，防止命令注入与路径穿越。 |
| **A4: CLI 入口与配置** | `cmd/subseek-agent/main.go`, `internal/config/` | CLI 参数、配置文件加载、信号优雅关闭、模式热切换编排。 |

---

## 2. 纯 Go SQLite（WAL 模式）存储规范与完整 Schema

### 2.1 连接初始化与强制规范

- **唯一驱动**：`modernc.org/sqlite`（纯 Go，零 CGO，**严禁引入任何 PostgreSQL 驱动如 `pgx`/`lib/pq`**）。
- **连接 PRAGMA**（在 `NewTrafficRepository` 打开连接后立即执行）：
  ```sql
  PRAGMA journal_mode=WAL;
  PRAGMA busy_timeout=5000;
  PRAGMA synchronous=NORMAL;
  PRAGMA journal_size_limit=67108864;
  PRAGMA foreign_keys=ON;
  ```
- **事务与安全**：
  - 写连接池保持 `db.SetMaxOpenConns(1)` 避免 SQLite `SQLITE_BUSY` 写竞争（或读写分离只读连接池）；所有批量写入与状态转移必须使用 `tx, err := db.BeginTx(ctx, nil)`。
  - **严格参数化查询**：严禁字符串拼接 SQL；动态排序字段与列名必须经过白名单映射校验。
  - **敏感字段加密存储**：ACME 私钥、DNS API 凭据、Agent token hash（存 SHA-256 哈希，明文仅创建时返回一次）与 SSH/WireGuard 私钥均须经主密钥种子 AES-256-GCM 加密或哈希存储。

### 2.2 新增核心表 Schema（`internal/storage/schema_subseek.go`）

> 既有 `v0.10.1` 表（`users`, `sessions`, `user_tokens`, `webauthn_credentials`, `nodes`, `subscribe_files`, `user_subscriptions`, `user_settings`, `external_subscriptions`, `custom_rules`, `override_scripts`, `templates`, `rule_providers`, `proxy_provider_configs`, `speed_test_results`, `speed_testers`, `notify_channels`, `security_events`, `ip_bans`, `task_runs`, `operation_logs`, `system_config`, `system_settings`, `traffic_records`, `subscription_links`, `probe_configs`, `probe_servers`, `rule_versions`, `rule_template_owners`, `rule_template_sources`）**全部保留且列定义向后兼容**。

```sql
-- 1. 服务器分组
CREATE TABLE IF NOT EXISTS server_groups (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    sort_order  INTEGER NOT NULL DEFAULT 0,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 2. 远程服务器（支持 full / monitor_only / lite_landing 与三通信模式）
CREATE TABLE IF NOT EXISTS servers (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    name                TEXT NOT NULL,
    host                TEXT NOT NULL,
    agent_domain        TEXT NOT NULL DEFAULT '',       -- 独立 Agent 通信域名（防 80/443 封锁）
    backup_master_urls  TEXT NOT NULL DEFAULT '[]',     -- JSON 数组，最多 5 个备用主控地址
    group_id            INTEGER REFERENCES server_groups(id) ON DELETE SET NULL,
    role                TEXT NOT NULL DEFAULT 'full' CHECK (role IN ('full','monitor_only','lite_landing')),
    comm_mode           TEXT NOT NULL DEFAULT 'ws' CHECK (comm_mode IN ('ws','http','pull')),
    xray_mode           TEXT NOT NULL DEFAULT 'embedded' CHECK (xray_mode IN ('embedded','external','disabled')),
    token_hash          TEXT NOT NULL UNIQUE,           -- SHA-256(agent_token)，绝不明文入库
    token_prefix        TEXT NOT NULL DEFAULT '',       -- 前 8 位用于面板识别
    hmac_secret_enc     TEXT NOT NULL DEFAULT '',       -- AES-GCM 加密的 HMAC 密钥
    status              TEXT NOT NULL DEFAULT 'offline' CHECK (status IN ('online','offline','upgrading','error')),
    agent_version       TEXT NOT NULL DEFAULT '',
    xray_version        TEXT NOT NULL DEFAULT '',
    region              TEXT NOT NULL DEFAULT '',
    traffic_source      TEXT NOT NULL DEFAULT 'xray' CHECK (traffic_source IN ('xray','nic')),
    traffic_unit        INTEGER NOT NULL DEFAULT 1024 CHECK (traffic_unit IN (1000,1024)),
    traffic_direction   TEXT NOT NULL DEFAULT 'both' CHECK (traffic_direction IN ('up','down','both','max')),
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,     -- 0 = 不限额
    traffic_used_up     INTEGER NOT NULL DEFAULT 0,
    traffic_used_down   INTEGER NOT NULL DEFAULT 0,
    reset_cycle         TEXT NOT NULL DEFAULT 'monthly' CHECK (reset_cycle IN ('none','daily','weekly','monthly','quarterly','yearly')),
    reset_day           INTEGER NOT NULL DEFAULT 1,
    last_reset_at       DATETIME,
    last_seen_at        DATETIME,
    config_version      INTEGER NOT NULL DEFAULT 0,     -- 增量同步单调版本号
    capabilities_json   TEXT NOT NULL DEFAULT '{}',
    metrics_json        TEXT NOT NULL DEFAULT '{}',     -- 最新 CPU/内存/磁盘/网卡快照
    sort_order          INTEGER NOT NULL DEFAULT 0,
    remark              TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_servers_group ON servers(group_id);
CREATE INDEX IF NOT EXISTS idx_servers_status ON servers(status);

-- 3. 全局共享负载均衡器
CREATE TABLE IF NOT EXISTS load_balancers (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    tag             TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL,
    strategy        TEXT NOT NULL DEFAULT 'roundRobin' CHECK (strategy IN ('random','roundRobin','leastPing','leastLoad')),
    selector_json   TEXT NOT NULL DEFAULT '[]',         -- JSON 数组：outbound tag / server 匹配列表
    fallback_tag    TEXT NOT NULL DEFAULT '',
    probe_url       TEXT NOT NULL DEFAULT '',
    probe_interval  TEXT NOT NULL DEFAULT '1m',
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 4. Xray 入站（支持 31+ 协议组合、偷自己、整节点落地、认领原版入站）
CREATE TABLE IF NOT EXISTS xray_inbounds (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id           INTEGER NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    tag                 TEXT NOT NULL,
    remark              TEXT NOT NULL DEFAULT '',
    protocol            TEXT NOT NULL,                  -- vless/vmess/trojan/shadowsocks/anytls/snell/mieru/naive/hysteria/ssh/wireguard/socks/http
    transport           TEXT NOT NULL DEFAULT 'raw',    -- raw/ws/grpc/httpupgrade/xhttp/h2/kcp/quic/masque
    security            TEXT NOT NULL DEFAULT 'none',   -- none/tls/reality/shadowtls
    listen              TEXT NOT NULL DEFAULT '0.0.0.0',
    port                INTEGER NOT NULL,
    port_range          TEXT NOT NULL DEFAULT '',
    settings_json       TEXT NOT NULL DEFAULT '{}',     -- 协议 settings（不含明文私密字段或经脱敏/加密管理）
    stream_json         TEXT NOT NULL DEFAULT '{}',     -- streamSettings（含 xhttp 分离/reality/tls）
    sniffing_json       TEXT NOT NULL DEFAULT '{}',
    self_steal_domain   TEXT NOT NULL DEFAULT '',       -- Reality「偷自己」域名
    self_steal_sock     TEXT NOT NULL DEFAULT '',       -- 本机 Nginx 回落 Unix socket
    landing_server_id   INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    landing_balancer_id INTEGER REFERENCES load_balancers(id) ON DELETE SET NULL,
    traffic_multiplier  REAL NOT NULL DEFAULT 1.0,
    rate_limit_mbps     REAL NOT NULL DEFAULT 0,
    is_claimed          INTEGER NOT NULL DEFAULT 0,     -- 是否来自原版入站认领
    enabled             INTEGER NOT NULL DEFAULT 1,
    version             INTEGER NOT NULL DEFAULT 1,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(server_id, tag)
);
CREATE INDEX IF NOT EXISTS idx_inbounds_server ON xray_inbounds(server_id);
CREATE INDEX IF NOT EXISTS idx_inbounds_port ON xray_inbounds(server_id, port);

-- 5. 共享 REALITY 优选域名池
CREATE TABLE IF NOT EXISTS reality_domains (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    domain          TEXT NOT NULL UNIQUE,
    region_hint     TEXT NOT NULL DEFAULT '',
    category        TEXT NOT NULL DEFAULT 'general',
    last_latency_ms INTEGER NOT NULL DEFAULT -1,
    last_tls_ok     INTEGER NOT NULL DEFAULT 0,
    last_checked_at DATETIME,
    checked_by_srv  INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 6. ACME 证书与部署记录
CREATE TABLE IF NOT EXISTS acme_certificates (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    domain              TEXT NOT NULL,
    san_domains_json    TEXT NOT NULL DEFAULT '[]',
    provider            TEXT NOT NULL DEFAULT 'letsencrypt' CHECK (provider IN ('letsencrypt','zerossl')),
    key_type            TEXT NOT NULL DEFAULT 'ec256' CHECK (key_type IN ('ec256','ec384','rsa2048','rsa4096')),
    challenge_type      TEXT NOT NULL DEFAULT 'dns01' CHECK (challenge_type IN ('dns01','standalone','webroot')),
    dns_provider        TEXT NOT NULL DEFAULT '',       -- cloudflare/aliyun/tencent/dnspod/namesilo/godaddy
    dns_credentials_enc TEXT NOT NULL DEFAULT '',       -- AES-GCM 加密 JSON
    webroot_path        TEXT NOT NULL DEFAULT '',
    cert_pem_enc        TEXT NOT NULL DEFAULT '',       -- AES-GCM 加密或受限存储
    key_pem_enc         TEXT NOT NULL DEFAULT '',       -- AES-GCM 加密
    issuer              TEXT NOT NULL DEFAULT '',
    fingerprint_sha256  TEXT NOT NULL DEFAULT '',
    not_before          DATETIME,
    not_after           DATETIME,
    auto_renew          INTEGER NOT NULL DEFAULT 1,
    renew_before_days   INTEGER NOT NULL DEFAULT 30,
    status              TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','issued','renewing','failed','revoked')),
    last_error          TEXT NOT NULL DEFAULT '',
    deploy_targets_json TEXT NOT NULL DEFAULT '[]',     -- [{server_id, target_type:'nginx'|'xray', path_cert, path_key}]
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_acme_domain ON acme_certificates(domain);

-- 7. 套餐模板
CREATE TABLE IF NOT EXISTS packages (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    name                TEXT NOT NULL UNIQUE,
    description         TEXT NOT NULL DEFAULT '',
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,     -- 0 = 不限流量
    billing_direction   TEXT NOT NULL DEFAULT 'both' CHECK (billing_direction IN ('down','both')), -- 单向×1 / 双向×2
    duration_days       INTEGER NOT NULL DEFAULT 30,    -- 0 = 永久
    reset_mode          TEXT NOT NULL DEFAULT 'bind_day' CHECK (reset_mode IN ('none','bind_day','fixed_day')),
    reset_day           INTEGER NOT NULL DEFAULT 1,
    speed_limit_mbps    REAL NOT NULL DEFAULT 0,        -- 0 = 不限速
    device_limit        INTEGER NOT NULL DEFAULT 0,     -- 最大并发连接数，0 = 不限
    online_ip_limit     INTEGER NOT NULL DEFAULT 0,     -- 最大同时在线 IP 数，0 = 不限
    ip_exceed_action    TEXT NOT NULL DEFAULT 'reject' CHECK (ip_exceed_action IN ('reject','kick_oldest')),
    fallback_package_id INTEGER REFERENCES packages(id) ON DELETE SET NULL, -- 到期/超额降级套餐
    allow_routed_exit   INTEGER NOT NULL DEFAULT 0,
    max_routed_exits    INTEGER NOT NULL DEFAULT 0,
    allow_self_forward  INTEGER NOT NULL DEFAULT 0,
    max_forward_rules   INTEGER NOT NULL DEFAULT 0,
    forward_multiplier  REAL NOT NULL DEFAULT 1.0,
    enabled             INTEGER NOT NULL DEFAULT 1,
    sort_order          INTEGER NOT NULL DEFAULT 0,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 8. 用户套餐实例（支持单用户多套餐拼车，各自独立凭据与周期基线）
CREATE TABLE IF NOT EXISTS user_packages (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    username            TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
    package_id          INTEGER NOT NULL REFERENCES packages(id) ON DELETE RESTRICT,
    label               TEXT NOT NULL DEFAULT '',
    credential_email    TEXT NOT NULL UNIQUE,           -- Xray user.email 全局唯一身份键，格式: p<id>-<u>
    credential_uuid     TEXT NOT NULL,                  -- VLESS/VMess UUID（迁移可沿用原 UUID）
    credential_secret   TEXT NOT NULL,                  -- Trojan/AnyTLS/SS/Snell/Mieru/Naive 密码或 PSK
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','expired','exhausted','disabled','degraded')),
    traffic_limit_bytes INTEGER NOT NULL DEFAULT 0,     -- 覆盖套餐默认（0=沿用或无限）
    traffic_used_up     INTEGER NOT NULL DEFAULT 0,
    traffic_used_down   INTEGER NOT NULL DEFAULT 0,
    traffic_billed      INTEGER NOT NULL DEFAULT 0,     -- 乘以单双向及节点倍率后的计费流量
    speed_override_mbps REAL NOT NULL DEFAULT -1,       -- -1 = 继承套餐，0 = 显式不限速，>0 = 覆写
    device_override     INTEGER NOT NULL DEFAULT -1,
    online_ip_override  INTEGER NOT NULL DEFAULT -1,
    sub_short_code      TEXT NOT NULL DEFAULT '',       -- 可选独立订阅短码
    started_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at          DATETIME,                       -- NULL = 永不过期
    cycle_reset_at      DATETIME,
    degraded_to_id      INTEGER REFERENCES user_packages(id) ON DELETE SET NULL,
    credentials_synced  INTEGER NOT NULL DEFAULT 0,     -- 是否已同步到所有关联服务器入站
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_user_packages_user ON user_packages(username);
CREATE INDEX IF NOT EXISTS idx_user_packages_status_exp ON user_packages(status, expires_at);

-- 9. 套餐-入站节点绑定与独立重命名/排序/倍率
CREATE TABLE IF NOT EXISTS package_node_settings (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id          INTEGER NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    inbound_id          INTEGER NOT NULL REFERENCES xray_inbounds(id) ON DELETE CASCADE,
    custom_name         TEXT NOT NULL DEFAULT '',
    sort_order          INTEGER NOT NULL DEFAULT 0,
    multiplier_override REAL NOT NULL DEFAULT -1,       -- -1 = 继承 inbound.traffic_multiplier
    speed_override_mbps REAL NOT NULL DEFAULT -1,       -- -1 = 继承套餐
    enabled             INTEGER NOT NULL DEFAULT 1,
    UNIQUE(package_id, inbound_id)
);
CREATE INDEX IF NOT EXISTS idx_pkg_node_pkg ON package_node_settings(package_id);

-- 10. 自动限速规则（全局默认 / 套餐级 / 用户套餐实例级）
CREATE TABLE IF NOT EXISTS ratelimit_rules (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    scope               TEXT NOT NULL CHECK (scope IN ('global','package','user_package')),
    scope_id            INTEGER NOT NULL DEFAULT 0,     -- global=0, package=package_id, user_package=user_package_id
    mode                TEXT NOT NULL CHECK (mode IN ('sustained','burst')),
    threshold_mbps      REAL NOT NULL,                  -- 触发阈值 Mbps
    sustain_seconds     INTEGER NOT NULL DEFAULT 30,    -- sustained: 持续 N 秒
    window_seconds      INTEGER NOT NULL DEFAULT 60,    -- burst: 时间窗口 W 秒
    burst_count         INTEGER NOT NULL DEFAULT 3,     -- burst: 窗口内超速 K 次
    limit_mbps          REAL NOT NULL,                  -- 临时限速目标 Mbps
    duration_seconds    INTEGER NOT NULL DEFAULT 300,   -- 临时限速维持 T 秒
    cooldown_seconds    INTEGER NOT NULL DEFAULT 60,    -- 恢复冷却期
    enabled             INTEGER NOT NULL DEFAULT 1,
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(scope, scope_id, mode)
);

-- 11. 自动限速审计日志
CREATE TABLE IF NOT EXISTS speed_limit_audits (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    server_id           INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    user_package_id     INTEGER REFERENCES user_packages(id) ON DELETE SET NULL,
    username            TEXT NOT NULL,
    credential_email    TEXT NOT NULL DEFAULT '',
    rule_id             INTEGER REFERENCES ratelimit_rules(id) ON DELETE SET NULL,
    trigger_mode        TEXT NOT NULL CHECK (trigger_mode IN ('sustained','burst','manual')),
    observed_mbps       REAL NOT NULL DEFAULT 0,
    applied_limit_mbps  REAL NOT NULL DEFAULT 0,
    duration_seconds    INTEGER NOT NULL DEFAULT 0,
    action              TEXT NOT NULL CHECK (action IN ('applied','expired','released','override')),
    detail              TEXT NOT NULL DEFAULT '',
    triggered_at        DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at          DATETIME
);
CREATE INDEX IF NOT EXISTS idx_speed_audits_time ON speed_limit_audits(triggered_at DESC);
CREATE INDEX IF NOT EXISTS idx_speed_audits_user ON speed_limit_audits(username, triggered_at DESC);

-- 12. 用户专属出口 & 按用户「路由出站」
CREATE TABLE IF NOT EXISTS user_exits (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    username            TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
    user_package_id     INTEGER REFERENCES user_packages(id) ON DELETE CASCADE,
    name                TEXT NOT NULL DEFAULT '',
    server_id           INTEGER REFERENCES servers(id) ON DELETE CASCADE, -- NULL = 所有中转机生效
    exit_type           TEXT NOT NULL CHECK (exit_type IN ('socks5','http','wireguard','ss','vless','server_landing','balancer')),
    target_config_enc   TEXT NOT NULL DEFAULT '',       -- AES-GCM 加密的代理配置 JSON
    target_server_id    INTEGER REFERENCES servers(id) ON DELETE SET NULL,
    target_balancer_id  INTEGER REFERENCES load_balancers(id) ON DELETE SET NULL,
    outbound_tag        TEXT NOT NULL UNIQUE,
    silent_bind         INTEGER NOT NULL DEFAULT 1,     -- 1 = 不改订阅列表静默绑定
    enabled             INTEGER NOT NULL DEFAULT 1,
    remark              TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_user_exits_user ON user_exits(username);

-- 13. 兑换码与邀请管理
CREATE TABLE IF NOT EXISTS redeem_codes (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    code            TEXT NOT NULL UNIQUE,               -- 建议存大写规范化代码或加索引哈希
    purpose         TEXT NOT NULL CHECK (purpose IN ('register','renew','bind_package')),
    package_id      INTEGER REFERENCES packages(id) ON DELETE SET NULL,
    duration_days   INTEGER NOT NULL DEFAULT 30,
    traffic_bytes   INTEGER NOT NULL DEFAULT 0,
    max_uses        INTEGER NOT NULL DEFAULT 1,
    used_count      INTEGER NOT NULL DEFAULT 0,
    batch_tag       TEXT NOT NULL DEFAULT '',
    expires_at      DATETIME,
    created_by      TEXT NOT NULL DEFAULT '',
    used_by_json    TEXT NOT NULL DEFAULT '[]',         -- [{username, used_at, user_package_id}]
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_redeem_batch ON redeem_codes(batch_tag);

-- 14. 8 维流量账本：日聚合表
CREATE TABLE IF NOT EXISTS traffic_ledger_daily (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger_date         TEXT NOT NULL,                  -- YYYY-MM-DD (UTC)
    server_id           INTEGER NOT NULL DEFAULT 0,     -- 0 = 未归属/聚合
    username            TEXT NOT NULL DEFAULT '',
    user_package_id     INTEGER NOT NULL DEFAULT 0,
    inbound_id          INTEGER NOT NULL DEFAULT 0,
    forward_chain_id    TEXT NOT NULL DEFAULT '',       -- 转发链/逐跳标识
    uplink_bytes        INTEGER NOT NULL DEFAULT 0,
    downlink_bytes      INTEGER NOT NULL DEFAULT 0,
    billed_bytes        INTEGER NOT NULL DEFAULT 0,
    peak_up_bps         INTEGER NOT NULL DEFAULT 0,
    peak_down_bps       INTEGER NOT NULL DEFAULT 0,
    unattributed_bytes  INTEGER NOT NULL DEFAULT 0,     -- 网卡与 Xray 对账差额
    updated_at          DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, username, user_package_id, inbound_id, forward_chain_id)
);
CREATE INDEX IF NOT EXISTS idx_ledger_daily_date ON traffic_ledger_daily(ledger_date DESC);
CREATE INDEX IF NOT EXISTS idx_ledger_daily_server ON traffic_ledger_daily(server_id, ledger_date DESC);
CREATE INDEX IF NOT EXISTS idx_ledger_daily_user ON traffic_ledger_daily(username, ledger_date DESC);

-- 15. 8 维流量账本：连接 IP 与逐跳明细表
CREATE TABLE IF NOT EXISTS traffic_ledger_ip_hops (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    ledger_date     TEXT NOT NULL,
    server_id       INTEGER NOT NULL DEFAULT 0,
    username        TEXT NOT NULL DEFAULT '',
    user_package_id INTEGER NOT NULL DEFAULT 0,
    inbound_id      INTEGER NOT NULL DEFAULT 0,
    client_ip       TEXT NOT NULL,
    ip_region       TEXT NOT NULL DEFAULT '',           -- ip2region 解析归属地
    hop_index       INTEGER NOT NULL DEFAULT 0,
    hop_server_id   INTEGER NOT NULL DEFAULT 0,
    uplink_bytes    INTEGER NOT NULL DEFAULT 0,
    downlink_bytes  INTEGER NOT NULL DEFAULT 0,
    conn_count      INTEGER NOT NULL DEFAULT 0,
    peak_bps        INTEGER NOT NULL DEFAULT 0,
    first_seen_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(ledger_date, server_id, user_package_id, inbound_id, client_ip, hop_index, hop_server_id)
);
CREATE INDEX IF NOT EXISTS idx_ledger_ip_date ON traffic_ledger_ip_hops(ledger_date DESC, username);
```

> 8 维账本覆盖：① 按服务器 (`server_id`)、② 按用户 (`username`/`user_package_id`)、③ 按节点 (`inbound_id`)、④ 按连接 IP + `ip2region` (`client_ip`/`ip_region`)、⑤ 网速峰值 (`peak_up_bps`/`peak_down_bps`)、⑥ 转发流量 (`forward_chain_id`)、⑦ 逐跳转发链 (`hop_index`/`hop_server_id`)、⑧ 未归属对账差额 (`unattributed_bytes`)。支持任意维度筛选与 CSV 流式导出（注意 CSV 字段做公式注入防护：若单元格以 `=`, `+`, `-`, `@` 开头需加前导单引号转义）。

### 2.3 原版 `miaomiaowu` `ATTACH DATABASE` 无损迁移与远程 Xray 入站认领协议

1. **导入事务流程**（`internal/storage/migrate_mmw.go`）：
   - 上传或指定旧库 `.db` 路径后，先做路径安全校验（仅允许受控临时目录，禁止路径穿越）、魔数检查（`SQLite format 3\0`）及表结构白名单校验。
   - 在目标库单事务外执行 `ATTACH DATABASE ? AS legacy`（只读参数化 URI `file:<path>?mode=ro&immutable=1`），开启目标库写事务后按依赖顺序 `INSERT OR IGNORE` 导入：`users` → `user_tokens`（保留原短链/订阅 token）→ `subscribe_files` → `user_subscriptions` → `user_settings` → `nodes` → `external_subscriptions` → `custom_rules` → `override_scripts` → `templates` → `rule_providers` → `proxy_provider_configs` → `system_config`（白名单字段）。
   - **保留原短链与 UUID 不变**：从 `nodes.parsed_config` 提取原 UUID / 密码写入 `user_packages` 映射（用户选择目标迁移套餐时生效）；结束后 `COMMIT` 并 `DETACH DATABASE legacy`。
2. **远程 Xray 入站认领协议（Claim）**：
   - Master 向 Agent 下发 `xray.inbounds.scan` 命令，Agent 返回当前运行中（外置或内嵌）Xray 的全部入站摘要 `{tag, protocol, port, listen, transport, security, users:[{email, uuid_hash, level}]}`（**不回传裸私钥**，或仅在显式认领时按加密通道同步）。
   - Master 根据 `(server_id, tag)` 或 `(server_id, port)` 匹配未纳入管理的入站，前端展示冲突/认领确认列表；用户确认后写入 `xray_inbounds`（`is_claimed=1`），并将既有 `users` 与 `user_packages` 按邮箱/UUID 关联，不中断现有客户端连接。

---

## 3. Master ↔ `subseek-agent` 通信协议契约

### 3.1 连接模式、备用地址与鉴权

- **3 种通信模式**（自动重连，指数退避 `1s → 2s → 4s → ... → 60s` + 随机抖动 ±20%）：
  1. **`ws`（默认推荐）**：Agent 主动拨号 Master `wss://<host>/api/agent/ws`（优先使用 `agent_domain` 独立通信域名，规避主面板 80/443 封锁）。
  2. **`http`**：Agent 通过长轮询/定期 POST `POST /api/agent/heartbeat`、`GET /api/agent/commands`、`POST /api/agent/report` 与 Master 交互。
  3. **`pull`**：受限/纯内网环境下 Agent 按 `pull_interval_sec` 主动拉取 `GET /api/agent/config?version=<v>` 与限速快照并回传统计增量。
- **备用主控地址**：`backup_master_urls` 支持最多 **5 个**备用 URL；连续 3 次连接/心跳失败自动轮询下一个地址，恢复后可按优先级回切。
- **鉴权与防重放 Header**：
  - `X-Subseek-Agent-Token`: `<agent_token>`（Master 计算 `SHA-256` 查 `servers.token_hash`，常量时间比较 `subtle.ConstantTimeCompare`）
  - `X-Subseek-Timestamp`: Unix 秒级时间戳（允许偏差 `±300s`，防止重放）
  - `X-Subseek-Nonce`: 16 字节随机 hex（Master 内存滑动窗口防重放）
  - `X-Subseek-Signature`: `hex(HMAC-SHA256(hmac_secret, timestamp + "\n" + nonce + "\n" + method + "\n" + path + "\n" + sha256hex(body)))`
  - WebSocket 升级后，后续控制帧仍可附带 `seq` 单调序号与 `msg_id` 幂等键。

### 3.2 统一消息信封（JSON）

```json
{
  "id": "msg-uuid-v4",
  "type": "agent.register",
  "seq": 1,
  "timestamp": 1766578000,
  "server_id": 12,
  "reply_to": "",
  "payload": {}
}
```

### 3.3 核心消息类型清单

| 方向 | `type` | 关键 `payload` 字段 | 说明 |
| :--- | :--- | :--- | :--- |
| A → M | `agent.register` | `agent_version`, `role` (`full`/`monitor_only`/`lite_landing`), `xray_mode` (`embedded`/`external`/`disabled`), `xray_version`, `os`, `arch`, `hostname`, `capabilities` (`["embedded_xray","vision_limiter","nftables","iptables","relay","nginx","reality_probe"]`), `config_version` | 连接握手与能力声明；Master 回 `agent.register_ack`（含下发间隔、当前 `config_version`、服务器角色与配额配置）。 |
| A → M | `agent.heartbeat` | `uptime_sec`, `cpu_pct`, `mem_used`, `mem_total`, `disk_used`, `disk_total`, `load1`, `nic_rx_bytes`, `nic_tx_bytes`, `xray_running`, `xray_mode`, `config_version`, `active_conns`, `online_users` | 周期心跳（默认 10s）与系统指标上报。 |
| A → M | `stats.report` | `window_start`, `window_end`, `user_deltas: [{email, up_bytes, down_bytes, peak_up_bps, peak_down_bps, active_conns, online_ips: [ip]}]`, `inbound_deltas: [{tag, up_bytes, down_bytes}]`, `nic_delta: {rx, tx}` | 流量增量、活跃连接数与实时在线 IP 列表上报（默认 5–10s 一批），供 Master 计费、8 维账本与 `SpeedMonitor` 判定。 |
| M → A | `xray.mode.switch` | `target_mode` (`embedded`/`external`), `merge_confdir` (`bool`), `ensure_geodata` (`bool`), `geodata_urls` (`{geoip, geosite}`) | 在线热切换内核模式；切至 `embedded` 时自动停用外置 systemd Xray、合并 `confdir`、校验/下载 `geoip.dat` 与 `geosite.dat` 并启动内嵌 `Xray-core-mmwx`。 |
| M → A | `xray.config.sync` | `mode` (`full`/`delta`), `version`, `full_config`（全量 JSON）, `delta` (`{upsert_inbounds, remove_inbound_tags, upsert_outbounds, remove_outbound_tags, upsert_users: [{inbound_tag, email, protocol, account}], remove_users: [{inbound_tag, email}], routing_rules}`) | 配置全量或增量热同步；到期/超额断权走 `delta.remove_users`，无需重启核心。 |
| M → A | `xray.inbounds.scan` | `include_users` (`bool`) | 扫描服务器当前 Xray 入站供原版认领（Agent 回 `xray.inbounds.scan_result`）。 |
| M → A | `ratelimit.push` | `version`, `users: [{email, speed_limit_bps, device_limit, online_ip_limit, ip_exceed_action, temp_until_unix}]`, `remove_emails: [string]` | **两级实时限速热推送**（合并覆写与自动限速结果），即时更新内存限速器，零重启生效。 |
| M → A | `ops.exec` / A → M `ops.stream` | 请求：`task_id`, `op` (`xray.install`/`xray.start`/`xray.stop`/`xray.restart`/`xray.uninstall`/`nginx.install`/`nginx.reload`/`agent.upgrade`/`geodata.update`), `params`；回流：`task_id`, `seq`, `stream` (`stdout`/`stderr`/`status`), `line`, `progress` (0–100), `done`, `exit_code`, `error` | **严格白名单操作**，Master 将 `ops.stream` 透传为前端 **SSE 事件流**。 |
| M → A | `reality.probe` | `task_id`, `domains: [string]`, `concurrency`（默认 `16`，上限 `32`）, `timeout_ms`（默认 `3000`） | 16 并发批量探测目标域名的 TCP 握手延迟、TLS 1.3 + H2 支持与 ALPN（Agent 回 `reality.probe_result`）。 |
| M → A | `nginx.deploy` | `site_id`, `domain`, `config_content`, `cert_pem`, `key_pem`, `unix_sock_path`, `reload` (`bool`) | Nginx 站点配置、Reality「偷自己」回落 Socket 与 ACME 证书原子写入（先写临时文件 → `nginx -t` 校验 → 原子替换 → reload；失败自动回滚）。 |
| M → A | `forward.sync` | `version`, `preferred_engine` (`auto`/`nftables`/`iptables`/`relay`), `rules: [{id, listen_addr, listen_port, port_end, protocol, target_host, target_port, proxy_protocol, sticky_ip, speed_limit_bps, enabled}]` | 同步端口转发规则，支持 `nftables` → `iptables` → 用户态 `relay` 自动回退（Agent 回 `forward.status` 报告实际选用的引擎与字节计数）。 |

### 3.4 三种服务器角色行为矩阵

| 角色 | 运行组件 | 允许下发的指令与禁止边界 |
| :--- | :--- | :--- |
| `full` | Agent + Xray（`embedded`/`external`/`disabled`）+ Nginx（可选）+ 转发与反向隧道 | 允许全部指令（Xray 相关指令受 `xray_mode` `embedded`/`external`/`disabled` 约束）。 |
| `monitor_only` | Agent + 系统指标采集 + Nginx 部署 + 非 Xray 运维/自升级 | 允许 `agent.*`, `stats.report`（仅系统/网卡）, `nginx.deploy`, `probe.netcheck`, `forward.hop_probe`, `reality.probe`, `ops.exec`（排除 `xray.*`）；**禁止 Xray、禁止限速、禁止 `forward.sync` 与 `tunnel.sync`（及 `forward.iperf3`）**；在线降权时自动回收已有 Xray/转发/隧道运行资源。 |
| `lite_landing` | 轻量 Agent（128MB 内存友好）+ 转发与反向落地隧道 | 允许 `agent.*`, `forward.sync`, `tunnel.sync`, 低并发 `reality.probe`, `probe.netcheck`, `forward.hop_probe`, `forward.iperf3`, `ops.exec`（仅 `agent.upgrade`）；**禁止 Xray、禁止限速、禁止 `nginx.deploy`**。 |

> **关键协议与计费契约补充**：
> - **字段类型兼容**：`NginxDeployPayload.SiteID`（及对应结果回执）采用 `FlexString` 兼容字符串与数值标识；`ConfigVersion`（含 `xray.config.sync` 的 `Version`）支持 `FlexInt64`，同时兼容 JSON 数值与数字字符串。
> - **降级续存与转发权限**：处于 `degraded`（降级续存）状态的套餐实例，在对应目标套餐开启 `allow_self_forward = 1` 时按设计保留降级转发权限（未开启时阻断为 `degraded_no_self_forward`）。
> - **转发修订快照隔离**：转发流量上报携带 `Revision > 0` 但缺失对应历史规则快照时严格隔离处理，不回退扣除用户当前套餐流量。
> - **开源许可证边界**：自研源码 100% MIT；第三方外部模块（如 `Xray-core-mmwx` MPL-2.0）保持各自原始开源许可证并通过 `THIRD_PARTY_NOTICES.md` 声明，发行归档包按平台自包含 `LICENSE` 与 `THIRD_PARTY_NOTICES.md`。

---

## 4. `Xray-core-mmwx` 内嵌集成与限速精确签名（实测验证）

> 以下包名、类型与函数签名均已在 WSL2 下对 `github.com/iluobei/Xray-core-mmwx` commit `117a3a45a66484fba8b1e0e92a2a69cf7e7432df`（`2026-12-23T06:59:05Z`，Go `1.27`）源码实测验证并通过 `go mod download`。

### 4.1 `subseek-agent/go.mod` 引入方式（已验证）

上游 fork 的 `go.mod` 仍保留 `module github.com/xtls/xray-core`，因此**必须使用 `replace` 指令**：

```go
module github.com/AoiTrace/subseek-agent

go 1.27

require github.com/xtls/xray-core v0.0.0-20261223065905-117a3a45a664

replace github.com/xtls/xray-core => github.com/iluobei/Xray-core-mmwx v0.0.0-20261223065905-117a3a45a664
```

### 4.2 `VisionLimiterHook` 精确签名与防双扣语义

所在文件：`proxy/vision_limiter_hook.go`（包 `github.com/xtls/xray-core/proxy`）：

```go
// VisionLimiterFunc 是 vision splice 触发时的 conn-wrap 钩子。
// 返回 nil 或 rawConn 本身 → vision 走零拷贝直通、零开销、不限速。
// 返回新 conn → vision 后续 raw IO 全部经过该 throttling conn。
type VisionLimiterFunc func(email string, rawConn net.Conn) net.Conn

// 覆盖式注册，传 nil 表示卸载。
func SetVisionLimiterHook(fn VisionLimiterFunc)
```

- **内部触发点**：仅在 `proxy/proxy.go:292`（`VisionReader`，`clientSide = w.isUplink`）与 `proxy/proxy.go:359`（`VisionWriter`，`clientSide = !w.isUplink`）经 `maybeWrapVisionConn(ctx, conn, clientSide)` 调用。
- **防双扣关键机制**：出站侧 VLESS-Vision 连接传入 `clientSide = false`，底层自动跳过 hook。Agent 在 `limiter.ConnWrapper` 中**仅需对未处于 `speed_limit_bps == 0` 的用户返回包装后的 `net.Conn`**；不限速用户直接返回 `nil`（保持零拷贝 splice）。
- **并发安全**：`SetVisionLimiterHook` 在 `core.Instance.Start()` 之前注册一次（包级全局函数变量，避免运行期反复覆盖引发 data race），具体每用户限速值通过 `limiter.Registry` 的 `sync.RWMutex` / `sync.Map` + `atomic` 动态热更新。

### 4.3 自定义 `Dispatcher` / `Link` / `Writer` 注入机制

相关真实接口：

- `github.com/xtls/xray-core/features/routing`：
  ```go
  type Dispatcher interface {
      features.Feature
      Dispatch(ctx context.Context, dest net.Destination) (*transport.Link, error)
      DispatchLink(ctx context.Context, dest net.Destination, link *transport.Link) error
  }
  func DispatcherType() interface{}
  ```
- `github.com/xtls/xray-core/transport`：
  ```go
  type Link struct {
      Reader buf.Reader
      Writer buf.Writer
  }
  ```
- `github.com/xtls/xray-core/app/dispatcher`：
  - `type DefaultDispatcher struct { ... }`
  - `func (d *DefaultDispatcher) Init(config *Config, om outbound.Manager, router routing.Router, pm policy.Manager, sm stats.Manager) error`
  - `func WrapLink(ctx context.Context, policyManager policy.Manager, statsManager stats.Manager, link *transport.Link) *transport.Link`
  - `type SizeStatWriter struct { ... }`

**推荐零侵入注入方式**（依据 `core/xray.go` `initInstanceWithConfig` 实现）：
1. 通过 `infra/conf/serial.LoadJSONConfig(reader)` 或 `serial.BuildConfig(files)` 解析得到 `*core.Config`。
2. 在 `subseek-agent/internal/xray` 中定义本地占位配置消息（实现 `proto.Message` 或经 `common.RegisterConfig` 注册），遍历 `config.App`，将对应 `*dispatcher.Config` 的 `TypedMessage` 替换为本地 `RateLimitDispatcherConfig`。
3. 注册工厂调用 `core.RequireFeatures(ctx, func(om outbound.Manager, router routing.Router, pm policy.Manager, sm stats.Manager, dc dns.Client) error { ... })`，内部实例化并 `Init` 一个 `*dispatcher.DefaultDispatcher`，返回实现 `routing.Dispatcher` 的 `RateLimitDispatcher` 包装器。
4. 在 `Dispatch(ctx, dest)` 与 `DispatchLink(ctx, dest, link)` 中：
   - 从 `session.InboundFromContext(ctx)` 提取 `inb.User.Email` 与 `inb.Source.Address.String()`。
   - 检查 `limiter.Registry.AcquireConn(email, clientIP)`：若超过 `device_limit` 或 `online_ip_limit`（按 `reject` / `kick_oldest` 策略处理），立即拒绝并返回错误；连接结束时经 `context.AfterFunc(ctx, release)` 精确释放。
   - 若用户存在有效 `speed_limit_bps > 0`，将下行 `link.Writer`（或 `DispatchLink` 场景的对应写入端）包裹 `RateWriter`（实现 `buf.Writer` 并透传 `buf.TimeoutReader` / `common.Closable` / `common.Interruptible`）；**未限速用户不包裹，直接透传原 `Link`**。

### 4.4 `core.Instance` 启停与 `stats` / `OnlineMap` 读取

- **生命周期 API**（`github.com/xtls/xray-core/core`）：
  - `core.New(config *core.Config) (*core.Instance, error)`
  - `core.NewWithContext(ctx context.Context, config *core.Config) (*core.Instance, error)`
  - `(*core.Instance).Start() error` / `Close() error` / `IsRunning() bool`
  - `(*core.Instance).GetFeature(featureType interface{}) features.Feature`
  - `core.AddInboundHandler(server *core.Instance, config *core.InboundHandlerConfig) error`
  - `core.AddOutboundHandler(server *core.Instance, config *core.OutboundHandlerConfig) error`
- **动态增删入站/出站/用户**：
  - 直接通过 `instance.GetFeature(inbound.ManagerType()).(inbound.Manager)`（`GetHandler`/`AddHandler`/`RemoveHandler`/`ListHandlers`）与 `outbound.ManagerType()` 操作，或调用 `app/proxyman/command` 服务（`AddInbound`/`RemoveInbound`/`AlterInbound` + `AddUserOperation`/`RemoveUserOperation`），无需开启外部明文 gRPC 端口。
- **流量与在线 IP 读取**（`github.com/xtls/xray-core/features/stats`）：
  - 计数器命名：`"user>>>" + email + ">>>traffic>>>uplink"`、`"user>>>" + email + ">>>traffic>>>downlink"`。
  - 在线 IP 表命名：`"user>>>" + email + ">>>online"`，类型为 `stats.OnlineMap`：
    - `Count() int`、`AddIP(string)`、`RemoveIP(string)`、`ForEach(func(string, int64) bool)`
    - **死锁警示**：`OnlineMap.ForEach` 与 `Manager.VisitCounters` / `VisitOnlineMaps` 均在读锁内执行，回调中严禁再调用写方法（`AddIP`/`RemoveIP`/`Register*`/`Unregister*`）。

### 4.5 扩展协议包路径与 `infra/conf` 实测映射

（需在 `subseek-agent` 入口空白导入 `_ "github.com/xtls/xray-core/main/distro/all"` 或按需导入以下协议包与 `infra/conf`）：

| 协议名 (`infra/conf`) | 核心包路径 | `Account` / `ServerConfig` 关键字段 | 关键约束（源码实测） |
| :--- | :--- | :--- | :--- |
| `anytls` | `proxy/anytls` | `Account{password}`; `ServerConfig{users, padding_scheme}`; `ClientConfig{server, idleSessionCheckInterval, idleSessionTimeout, minIdleSession}` | 支持入站与出站（`NewServer`/`NewClient`），可配 TLS / Reality。 |
| `snell` | `proxy/snell` | `Account{psk, version(4/5/6), obfs_mode, obfs_host, v6_mode, client_id}`; `ServerConfig{users, shadow_tls}`; `ShadowTLSConfig{password, handshake, strict}`; `ClientConfig{server, shadow_tls}` | 支持 v4/v5/v6 与 ShadowTLS v3（与 `obfs` 互斥）。**`SnellServerConfig.fillInboundFields()` 会将首个携带入站级字段的用户属性广播给后续用户**，增量同步时须保留首用户或显式填充入站级字段。 |
| `mieru` | `proxy/mieru` | `Account{username, password}`; `ServerConfig{users, transport}` | 仅注册入站（`NewServer`）。**实测 `server.go` 同时支持 `Network_TCP` 与 `Network_UDP`（`processUDP`/`udp_associate.go`）**，尽管 `config.proto` 注释仍写“目前仅 tcp”。 |
| `naive` | `proxy/naive` | `Account{username, password}`; `Fallback{url, rewrite_host, x_forwarded, insecure}`; `ServerConfig{users, fallback}` | 仅注册入站（`NewServer`）；强制 `security="tls"`、`network="raw"`（tcp）、ALPN 含 `"h2"` 或 `"http/1.1"`；不支持 REALITY/WS/gRPC/XHTTP。最新 commit `117a3a45` 已修复 Go 1.27.2+ `CONNECT` 反代 502。 |
| `hysteria` | `proxy/hysteria` + `proxy/hysteria/account` + `transport/internet/hysteria` | `account.Account{auth}`; `ServerConfig{users}`; `ClientConfig{server}` | 支持入站与出站（`NewServer`/`NewClient`）。 |
| `ssh` | `proxy/ssh` | `Account{username, password, authorized_keys}`; `ServerConfig{users, host_key, server_version}`; `ClientConfig{address, port, user, password, private_key, private_key_passphrase, host_key, ...}` | 支持入站与出站；密码与公钥至少填一项；`host_key` 留空将每次重启临时生成 Ed25519。 |
| `wireguard` | `proxy/wireguard` | `DeviceConfig{secret_key, endpoint, peers, users, mtu, reserved, is_client, no_kernel_tun, DNS}` | 支持入站与出站；导出 `CreateNetTUN`、`KernelTunSupported`、`ValidateDeviceUsers`。 |
| `masque` | `proxy/masque` + `transport/internet/masque` | `Account{password}`; `ServerConfig{users, address, mtu}`; `ClientConfig{server, remote_dns}` | 支持入站与出站；`masque` transport 仅允许被 `masque` 入/出站使用。 |
