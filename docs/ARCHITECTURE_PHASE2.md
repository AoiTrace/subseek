# Subseek Phase 2 (Steps 4–5) 跨仓架构与接口契约规格书

> 本文档是 `Subseek` 主控端（`github.com/AoiTrace/subseek`）与受控端（`github.com/AoiTrace/subseek-agent`）Phase 2（Steps 4–5 全功能收官）的权威跨仓契约，指导 5 个并行 Worktree（`WT-Agent`、`WT-M1`、`WT-M2`、`WT-M3`、`WT-M4`）零冲突并发交付与后续总装联调。

---

## 1. 核心架构红线与设计原则

1. **纯 MIT 开源与合规边界**：
   - 双仓所有自研源码 100% 保持 **MIT License**，无任何授权验签、槽位或配额门控。
   - `subseek-agent` 运行时上报的内核版本统一净化为真实 `embedded-xray/<core.Version()>`（彻底移除 `"embedded-mmwx"` 硬编码字符串），`go.mod` `replace` 与 `THIRD_PARTY_NOTICES.md` 保持对未修改外部 MPL-2.0 依赖的规范归属声明。
2. **纯 Go SQLite（WAL 模式）**：
   - 唯一存储引擎 `modernc.org/sqlite`（WAL + `busy_timeout=5000` + `foreign_keys=ON`），严禁引入任何 PostgreSQL 驱动。
   - 所有 SQL 查询必须 100% 参数化；所有密钥、Token 原文禁止落盘（验证型令牌一律存 `SHA-256` 哈希 + 前 8 位展示前缀并使用 `subtle.ConstantTimeCompare`；需双向使用的第三方凭据如 TG Bot Token、DNS Secret、中继密钥一律经 `Encryptor` `AES-256-GCM` 加密落盘）。
3. **按业务域自然分包（高内聚、低耦合、窄接口）**：
   - 严禁向既有大文件（`traffic.go`、`servers.go`、`subseek_wiring.go`、`system-settings.tsx`、`nodes.index.tsx`）堆砌跨领域业务代码。
   - 每个新子系统独立建包（主控后端 `internal/forward`、`internal/probe`、`internal/tgbot`、`internal/speedbench`、`internal/federation`、`internal/mesh`、`internal/mcp`、`internal/branding`；Agent 端 `internal/forward`、`internal/tunnel`、`internal/linktest`、`internal/netcheck`；前端 `frontend/src/features/<domain>/`）。
   - 各包内部自带幂等 `EnsureSchema(ctx, db)` 与窄接口依赖结构体 `Deps`，不设机械单文件行数上限，确保核心状态机与完整算法内聚清晰。
4. **可插拔轻量化（未启用 = 零常驻开销）**：
   - 外围组件（`internal/probe` 定时巡检、`internal/tgbot` 轮询与临期提醒、`internal/federation` 消费端同步、`internal/mesh` Headscale+DERP 托管、`internal/mcp` 服务、Agent `internal/tunnel`）默认关闭时不拉起任何后台常驻 Goroutine、不占额外内存；开启时拉起可取消生命周期循环，关闭时 `cancel()` + `WaitGroup.Wait()` 彻底退出归零。

---

## 2. 并行 Worktree 独占文件边界矩阵

| Worktree | 分支 / 仓库 | 独占后端目录 | 独占前端与打包文件 |
| :--- | :--- | :--- | :--- |
| **WT-Agent** | `subseek-agent` (`feat/p2-agent`) | `internal/forward/`（升级 TOA/UOA/多跳 PROXY Protocol）、`internal/tunnel/`（反向隧道与 `lite_landing`）、`internal/linktest/`（逐跳延迟 + `iperf3`/内置流测速）、`internal/netcheck/`（三网 Ping + 回程识别 + 24 项流媒体/AI 解锁 + GFW 端口检测）、`internal/xray/` & `cmd/subseek-agent/`（版本净化与命令分发） | `Dockerfile`, `docker-compose.yml`, `install.sh`, `.github/workflows/release.yml` |
| **WT-M1** | `subseek` (`feat/p2-m1-forward`) | `internal/forward/` | `frontend/src/features/forward/**`, `frontend/src/routes/forward.tsx`, `frontend/src/routes/forward.canvas.new.tsx`, `frontend/src/routes/my-forward.tsx` |
| **WT-M2** | `subseek` (`feat/p2-m2-probe`) | `internal/probe/` | `frontend/src/features/probe/**`, `frontend/src/routes/probe.tsx` |
| **WT-M3** | `subseek` (`feat/p2-m3-tgbot-speedbench`) | `internal/tgbot/`, `internal/speedbench/` | `frontend/src/features/tgbot/**`, `frontend/src/features/speedbench/**`, `frontend/src/routes/tg-app.tsx`, `frontend/src/routes/announcements.tsx` |
| **WT-M4** | `subseek` (`feat/p2-m4-fed-mesh-mcp-brand`) | `internal/federation/`, `internal/mesh/`, `internal/mcp/`, `internal/branding/` | `frontend/src/styles/blackgold-theme.css`, `frontend/src/features/federation/**`, `frontend/src/features/mesh/**`, `frontend/src/features/mcp/**`, `frontend/src/features/branding/**`, `frontend/src/routes/federation.tsx`, `frontend/src/routes/mesh.tsx`, `frontend/src/routes/mcp-center.tsx`, `frontend/src/routes/branding.tsx`, `Dockerfile`, `docker-compose.yml`, `install.sh`, `.github/workflows/build.yml`, `.github/workflows/docker-ghcr.yml` |

> **并行提交铁律**：`WT-M1..M4` 开发阶段均**不修改** `cmd/server/main.go`、`cmd/server/subseek_wiring.go`、`internal/storage/schema_subseek.go`、`frontend/src/lib/nav-links.ts`；在本地运行 `vite build` 验证通过后，提交前执行 `git checkout -- frontend/src/routeTree.gen.ts`，保证四分支合并 100% 零冲突。

---

## 3. Master ↔ `subseek-agent` 新增与扩展协议契约

### 3.1 转发规则扩展（`forward.sync` / `forward.status` + `stats.report`）

- `ForwardRule` 新增向后兼容字段：
  ```json
  {
    "id": "rule-101",
    "chain_id": "chain-hk-jp-1",
    "hop_index": 0,
    "user_package_id": 42,
    "protocol": "both",
    "listen_addr": "0.0.0.0",
    "listen_port": 20000,
    "port_end": 20010,
    "target_host": "198.51.100.2",
    "targets": ["198.51.100.2"],
    "target_port": 30000,
    "target_port_end": 30010,
    "speed_limit_bps": 12500000,
    "max_conns": 128,
    "proxy_protocol": "v2",
    "accept_proxy_protocol": false,
    "real_ip_mode": "proxy_v2",
    "uoa_enabled": true,
    "sticky_ip": true,
    "sticky_ttl_sec": 300,
    "tunnel_id": "",
    "enabled": true
  }
  ```
  - `real_ip_mode` 取值：`""` / `"none"` | `"proxy_v1"` | `"proxy_v2"` | `"toa"`（TCP Option Address kind `254`/`200` 编解码 + `IP_TRANSPARENT` 能力探测与优雅回退）。
  - `uoa_enabled`：UDP 真实客户端 IP 透传帧（Magic `0x53 0x53 0x55 0x4F` `"SSUO"` + `ver=0x01` + `family=0x04|0x06` + `4|16` 字节客户端 IP + `2` 字节大端端口），首跳封装、中间跳透传、落地跳剥离还原真实客户端 `IP:Port`。
- `StatsReportPayload` 扩展 `forward_deltas`（增量清零口径，供主控写入 8 维账本 `forward_chain_id` / `traffic_ledger_ip_hops` 并按 `forward_multiplier` 扣减用户套餐流量）：
  ```json
  {
    "forward_deltas": [
      {
        "rule_id": "rule-101",
        "chain_id": "chain-hk-jp-1",
        "hop_index": 0,
        "user_package_id": 42,
        "up_bytes": 1048576,
        "down_bytes": 2097152,
        "active_conns": 4,
        "client_ips": ["198.51.100.99"]
      }
    ]
  }
  ```

### 3.2 反向隧道与精简落地（`tunnel.sync` → `tunnel.sync_result`）

- 下行 `type: "tunnel.sync"`：
  ```json
  {
    "version": 1,
    "servers": [
      {
        "tunnel_id": "tun-1",
        "listen_addr": "0.0.0.0:19443",
        "token_hash": "<sha256-hex>",
        "bind_forwards": [
          {
            "id": "bind-1",
            "protocol": "both",
            "listen_addr": "127.0.0.1",
            "listen_port": 21001,
            "remote_target": "127.0.0.1:1080",
            "uoa_enabled": true
          }
        ],
        "enabled": true
      }
    ],
    "clients": [
      {
        "tunnel_id": "tun-1",
        "entry_addr": "203.0.113.10:19443",
        "token": "<raw-token>",
        "enable_socks5_exit": true,
        "local_socks5_addr": "127.0.0.1:1080",
        "allowed_targets": ["*"],
        "enabled": true
      }
    ]
  }
  ```
- 上行 `type: "tunnel.sync_result"`：
  ```json
  {
    "ok": true,
    "version": 1,
    "active_servers": ["tun-1"],
    "connected_clients": ["tun-1"],
    "error": ""
  }
  ```

### 3.3 逐跳延迟探测与 `iperf3` 链路测速

- **逐跳延迟**：`type: "forward.hop_probe"` → `type: "forward.hop_probe_result"`
  - 请求：`{"task_id":"hp-1","targets":[{"hop_id":"edge-1","host":"198.51.100.2","port":30000,"protocol":"tcp"}],"samples":4,"timeout_ms":2000}`
  - 响应：`{"task_id":"hp-1","results":[{"hop_id":"edge-1","host":"198.51.100.2","port":30000,"ok":true,"min_ms":10.5,"avg_ms":11.8,"p50_ms":11.5,"p95_ms":13.2,"jitter_ms":0.9,"loss_pct":0,"error":""}]}`
- **链路吞吐测速**：`type: "forward.iperf3"` → `type: "forward.iperf3_result"`
  - 启动临时服务端：`{"task_id":"ipf-1","action":"start_server","listen_port":0,"ttl_sec":30,"token":"<ephemeral-hex>"}` → `{"task_id":"ipf-1","ok":true,"listen_port":43120,"engine":"iperf3|builtin-tcp"}`
  - 运行测速客户端：`{"task_id":"ipf-1","action":"run_client","target_host":"198.51.100.2","target_port":43120,"duration_sec":5,"streams":4,"reverse":false,"token":"<ephemeral-hex>"}` → `{"task_id":"ipf-1","ok":true,"engine":"iperf3|builtin-tcp","mbps_up":850.4,"mbps_down":0,"bytes":531500000,"retransmits":0,"rtt_ms":11.6,"error":""}`

### 3.4 三网 Ping / 三网回程 / 24 项流媒体 AI 解锁 / 被墙检测（`probe.netcheck` → `probe.netcheck_result`）

- 下行 `type: "probe.netcheck"`：
  ```json
  {
    "task_id": "nc-1",
    "run_cn_ping": true,
    "cn_targets": [
      {"id": "sh-ct", "province": "上海", "carrier": "CT", "host": "sh-ct.anchor", "port": 80}
    ],
    "ping_samples": 5,
    "run_return_route": true,
    "run_media_unlock": true,
    "unlock_items": [],
    "gfw_targets": [
      {"node_key": "srv-2:443", "host": "203.0.113.20", "port": 443, "protocol": "tcp"}
    ],
    "timeout_ms": 5000
  }
  ```
- 上行 `type: "probe.netcheck_result"`：
  ```json
  {
    "task_id": "nc-1",
    "checked_at": 1766579000,
    "cn_ping": [
      {"id": "sh-ct", "province": "上海", "carrier": "CT", "min_ms": 28.1, "avg_ms": 30.4, "p50_ms": 29.8, "p95_ms": 35.2, "jitter_ms": 2.4, "loss_pct": 0}
    ],
    "return_routes": [
      {"carrier": "CT", "route_code": "CN2_GIA", "route_label": "电信 CN2 GIA (AS4809)", "asn": "AS4809", "hops_summary": ["59.43.187.1", "202.97.33.1"]}
    ],
    "media_unlock": [
      {"id": "netflix", "name": "Netflix", "category": "streaming", "status": "yes", "region": "SG", "latency_ms": 62, "detail": "Full Unlock"}
    ],
    "gfw_checks": [
      {"node_key": "srv-2:443", "host": "203.0.113.20", "port": 443, "reachable": true, "latency_ms": 34, "error": ""}
    ],
    "error": ""
  }
  ```

---

## 4. 跨主控 ECDH 联邦、探针公开接口与 MCP 端点契约

1. **跨主控 ECDH 联邦（`/api/child/*`）**：
   - 握手：`POST /api/child/handshake`（携带 `X-Subseek-Fed-Token: <raw_share_token>`，交换 X25519 公钥并验证令牌未吊销）。
   - 加密载荷：每次请求使用消费方临时或会话 X25519 密钥对与拥有方服务器 X25519 公钥做 ECDH，经 `HKDF-SHA256(shared_secret, salt=nonce, info="subseek-fed-v1")` 派生 32 字节 `AES-256-GCM` 密钥加密请求/响应体，附带 `X-Subseek-Fed-Timestamp`（`±300s`）与防重放 Nonce 窗口。
   - 白名单子路径：`/api/child/handshake`、`/api/child/status`、`/api/child/inbounds`、`/api/child/users`、`/api/child/traffic`。强制校验 `inbound.tag` 以授权 `fixed_inbound_prefix`（如 `myx-`）开头，以及 `max_inbounds`、端口区间、协议白名单、带宽与周期流量配额；严禁 `ops.exec`、严禁启停 Xray/Nginx、严禁修改服务器属性、严禁二次分享。
2. **外置/伪装探针公开接口**：
   - `GET /api/public/probe-mode`（免鉴权返回 `{disguise_mode, title, globe_enabled}`）。
   - `GET /api/public/probe-servers`、`GET /api/public/probe-ws`、`GET /api/public/probe-series`：通过 `X-Subseek-Probe-Token`（SHA-256 常量时间比对）保护（伪装探针公开浏览开启时允许脱敏只读视图，绝不暴露服务器真实 IP、入站端口及任何密钥）。
3. **AI MCP Streamable HTTP（`/mcp`）**：
   - `POST /mcp`、`GET /mcp`、`DELETE /mcp` 遵循 MCP Streamable HTTP 规范（JSON-RPC 2.0），通过 `Authorization: Bearer ssk_<scoped_token>` 鉴权，按工具所需最小 Scope（`servers:read`、`packages:write`、`ledger:read`、`forward:write`、`probe:read` 等）逐项校验。
