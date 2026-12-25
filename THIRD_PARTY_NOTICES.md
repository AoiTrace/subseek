# Third-Party Notices

This repository (`subseek`) is distributed under the MIT License (see `LICENSE`). It builds solely on open-source components with permissive licenses and includes no proprietary or closed-source dependencies.

## Upstream Baselines

| Component | Copyright / Source | License |
| --- | --- | --- |
| `iluobei/miaomiaowu` (v0.10.1 baseline) | Copyright (c) 2025-2026 iluobei | MIT License |
| `Sat Naing/shadcn-admin` (frontend UI baseline) | Copyright (c) 2024 Sat Naing | MIT License |

## Go Direct Dependencies (`go.mod`)

| Module | Version | License |
| --- | --- | --- |
| `github.com/MMWOrg/mmwX-plugins/proxyparser` | `v0.4.6` | MIT License |
| `modernc.org/sqlite` | `v1.39.1` | BSD-3-Clause |
| `github.com/dop251/goja` | `v0.0.0-20260311135729-065cd970411c` | MIT License |
| `github.com/go-webauthn/webauthn` | `v0.18.1` | BSD-3-Clause |
| `github.com/google/uuid` | `v1.6.0` | BSD-3-Clause |
| `github.com/gorilla/websocket` | `v1.5.3` | BSD-2-Clause |
| `github.com/pquerna/otp` | `v1.5.0` | Apache-2.0 |
| `golang.org/x/crypto` | `v0.57.0` | BSD-3-Clause |
| `golang.org/x/time` | `v0.15.0` | BSD-3-Clause |
| `gopkg.in/natefinch/lumberjack.v2` | `v2.2.1` | MIT License |
| `gopkg.in/yaml.v3` | `v3.0.1` | MIT / Apache-2.0 |

## Frontend Runtime & Build Dependencies (`frontend/package.json`)

The embedded web console is built from open-source packages managed via `frontend/package.json` and `frontend/package-lock.json`, including React, Vite, Tailwind CSS, Radix UI primitives, TanStack Query / Router / Virtual, Lucide Icons, Zustand, Recharts, Axios, js-yaml, and related permissive-licensed libraries (MIT / ISC / Apache-2.0 / BSD-compatible). Full per-package license texts are distributed inside each upstream package repository and lockfile record.
