<div align="center">
  <img src="frontend/public/images/logo.svg" alt="Subseek Logo" width="96" height="96" />
  <h1>Subseek</h1>
  <p>自托管的订阅编排、多协议代理节点管理与舰队遥测控制台（MIT 开源）</p>
  <p>
    <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/License-MIT-0EA5E9.svg" /></a>
    <a href="https://github.com/AoiTrace/subseek/releases"><img alt="Releases" src="https://img.shields.io/github/v/release/AoiTrace/subseek?color=6366F1" /></a>
  </p>
</div>

---

## 项目简介

**Subseek** 是一个基于 **Go + React 19 + 纯 Go SQLite（`modernc.org/sqlite`）** 构建的自托管订阅与节点管理平台，采用 **MIT 许可证** 完全开源，**无商业授权门控、无槽位配额限制、无内置第三方追踪脚本**。

Subseek 采用双仓库协作架构：

| 仓库 | 定位 | 许可证 |
| :--- | :--- | :--- |
| **`subseek`**（本仓库） | Master 控制面（Web UI、订阅引擎、V3 模板、规则托管、备份、通知与系统设置） | MIT |
| **`subseek-agent`** | 可选节点 Agent（远程部署、流量采集与限速协同） | 见对应仓库说明 |

---

## 核心特性

- **多客户端订阅生成**：支持 Clash / Mihomo、Stash、Surge、Surge Mac、Shadowrocket、Loon、Quantumult X、Egern、sing-box、V2Ray、URI 与 Subseek（`?t=subseek`）等格式，支持 `?t=auto` 按 User-Agent 智能识别。
- **V3 模板与规则引擎**：内置规则模板、代理组预设、远程规则集抓取代理、JS 覆写脚本（`goja`）与多协议节点解析。
- **纯 Go 单二进制部署**：使用 `modernc.org/sqlite`（WAL 模式），无需 CGO，前端静态资源通过 `//go:embed` 内嵌于单个可执行文件中。
- **安全与访问控制**：支持静默模式、TOTP 双因素认证、Passkey（WebAuthn）、防暴力探测与仅本机访问模式。
- **自动化运维**：支持 WebDAV / S3 / Google Drive 加密自动备份与保留策略、SMTP 与多渠道事件推送、节点测速与系统日志查看。
- **隐私友好 & 开源自由**：完全移除外部统计脚本与商业推广弹窗；支持多套主题（默认 / 扁平 / 二次元 / 液态玻璃）与 PWA 安装。

---

## 快速部署

### Docker

```bash
docker run -d \
  --name subseek \
  --restart unless-stopped \
  -p 8080:8080 \
  -v $(pwd)/data:/app/data \
  -v $(pwd)/subscribes:/app/subscribes \
  -v $(pwd)/rule_templates:/app/rule_templates \
  ghcr.io/aoitrace/subseek:latest
```

### Docker Compose

```bash
curl -fsSLO https://raw.githubusercontent.com/AoiTrace/subseek/main/docker-compose.yml
docker compose up -d
```

### 一键脚本（Linux systemd）

```bash
# 安装
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/install.sh | sudo bash

# 更新
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/install.sh | sudo bash -s update

# 卸载
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/install.sh | sudo bash -s uninstall
```

### 轻量脚本（无需 systemd）

```bash
curl -fsSL https://raw.githubusercontent.com/AoiTrace/subseek/main/quick-install.sh | bash
```

---

## 本地开发与构建

### 环境要求

- Go 1.26+（本项目在 Go 1.27 下验证）
- Node.js 20+（推荐 npm 或 pnpm）

### 1. 构建前端（输出至 `internal/web/dist`）

```bash
cd frontend
npm ci
npm run build
```

前端构建产物会自动输出至 `../internal/web/dist`，并执行 `scripts/inject-site-config.js` 注入 `frontend/site.json` 中的站点配置。自定义品牌信息详见 [frontend/SITE_CONFIG.md](frontend/SITE_CONFIG.md)。

### 2. 运行后端与测试

```bash
# 启动开发服务
go run ./cmd/server

# 构建生产单二进制
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o subseek ./cmd/server

# 运行完整竞态测试
go test -race ./...
```

---

## 目录结构

```text
.
├── cmd/server/          # 服务入口与 CORS 中间件
├── frontend/            # React 19 + Vite + TanStack Router 前端源码
│   ├── public/images/   # Subseek SVG / PNG / ICO 品牌图标体系
│   └── site.json        # 站点标题、描述与预览图配置
├── internal/
│   ├── auth/            # 会话、TOTP 与 WebAuthn 认证
│   ├── backupstore/     # WebDAV / S3 / Google Drive 加密备份
│   ├── handler/         # HTTP API 与订阅生成处理器
│   ├── notify/          # SMTP 与国内推送渠道
│   ├── scriptengine/    # goja JS 覆写引擎
│   ├── speedtest/       # 测速调度与反向 WS
│   ├── storage/         # 纯 Go SQLite (WAL) 存储层
│   └── web/             # //go:embed 静态资源与动态 PWA/manifest 注入
├── proxy_groups/        # 预置代理组 JSON
├── rule_templates/      # 内置 V3 规则模板 YAML
└── scripts/             # 版本同步与发布脚本
```

---

## 社区与反馈

- 问题反馈：[GitHub Issues](https://github.com/AoiTrace/subseek/issues)
- 功能讨论：[GitHub Discussions](https://github.com/AoiTrace/subseek/discussions)
- 版本发布：[GitHub Releases](https://github.com/AoiTrace/subseek/releases)

---

## 致谢与许可证

本项目基于 **MIT License** 开源，保留全部上游基线与第三方组件的原始版权声明，详见 [LICENSE](LICENSE)。

- 代理协议解析依赖：`github.com/MMWOrg/mmwX-plugins/proxyparser`（MIT）
- 预置规则集引用：`MetaCubeX/meta-rules-dat`、`Aethersailor/Custom_OpenClash_Rules`、`blackmatrix7/ios_rule_script`
