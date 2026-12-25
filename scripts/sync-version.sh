#!/bin/bash
# 从 frontend/package.json 读取版本号并同步到其他文件；
# 支持 --check 模式供 CI / release 校验版本与 Git tag 一致性。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(dirname "$SCRIPT_DIR")"

CHECK_ONLY=0
EXPECTED_TAG=""

while [ $# -gt 0 ]; do
    case "$1" in
        --check)
            CHECK_ONLY=1
            shift
            ;;
        --tag)
            EXPECTED_TAG="${2:-}"
            if [ -z "$EXPECTED_TAG" ]; then
                echo "[ERROR] --tag 需要提供 tag 名称 (例如 v0.1.0)"
                exit 1
            fi
            shift 2
            ;;
        --help|-h)
            echo "用法: $0 [--check] [--tag vX.Y.Z]"
            exit 0
            ;;
        *)
            echo "[ERROR] 未知参数: $1"
            exit 1
            ;;
    esac
done

PKG_VERSION=$(node -p "require('${PROJECT_ROOT}/frontend/package.json').version")
if [ -z "$PKG_VERSION" ]; then
    echo "[ERROR] 版本号读取失败: Failed to read version from frontend/package.json"
    exit 1
fi

if [ "$CHECK_ONLY" -eq 1 ]; then
    FAILED=0

    check_eq() {
        local label="$1"
        local actual="$2"
        local expected="$3"
        if [ "$actual" != "$expected" ]; then
            echo "[FAIL] ${label}: 期望 '${expected}', 实际 '${actual}'"
            FAILED=1
        else
            echo "[OK] ${label}: ${actual}"
        fi
    }

    GO_VERSION=$(sed -nE 's/^const Version = "([^"]+)".*/\1/p' "${PROJECT_ROOT}/internal/version/version.go" | head -n 1)
    check_eq "internal/version/version.go" "$GO_VERSION" "$PKG_VERSION"

    HOOK_VERSION=$(sed -nE "s/^const CURRENT_VERSION = '([^']+)'.*/\1/p" "${PROJECT_ROOT}/frontend/src/hooks/use-version-check.ts" | head -n 1)
    check_eq "frontend/src/hooks/use-version-check.ts" "$HOOK_VERSION" "$PKG_VERSION"

    if [ -f "${PROJECT_ROOT}/frontend/package-lock.json" ]; then
        LOCK_VERSION=$(node -p "require('${PROJECT_ROOT}/frontend/package-lock.json').version")
        LOCK_ROOT_VERSION=$(node -p "(require('${PROJECT_ROOT}/frontend/package-lock.json').packages[''] || {}).version || ''")
        check_eq "frontend/package-lock.json (version)" "$LOCK_VERSION" "$PKG_VERSION"
        check_eq "frontend/package-lock.json (packages[''].version)" "$LOCK_ROOT_VERSION" "$PKG_VERSION"
    fi

    if [ -z "$EXPECTED_TAG" ] && [ "${GITHUB_REF_TYPE:-}" = "tag" ] && [ -n "${GITHUB_REF_NAME:-}" ]; then
        EXPECTED_TAG="${GITHUB_REF_NAME}"
    fi
    if [ -n "$EXPECTED_TAG" ]; then
        TAG_VERSION="${EXPECTED_TAG#v}"
        check_eq "Git tag (${EXPECTED_TAG} without 'v')" "$TAG_VERSION" "$PKG_VERSION"
    fi

    if [ -f "${PROJECT_ROOT}/quick-install.sh" ]; then
        QUICK_VERSION=$(sed -nE 's/^VERSION="v([^"]+)".*/\1/p' "${PROJECT_ROOT}/quick-install.sh" | head -n 1)
        if [ -n "$QUICK_VERSION" ] && [ "$QUICK_VERSION" != "$PKG_VERSION" ]; then
            echo "[WARN] quick-install.sh: VERSION=\"v${QUICK_VERSION}\" 与 ${PKG_VERSION} 不一致"
        fi
    fi

    if [ "$FAILED" -ne 0 ]; then
        echo ""
        echo "[ERROR] 版本一致性校验失败，请运行 bash scripts/sync-version.sh 对齐版本号。"
        exit 1
    fi

    echo ""
    echo "[OK] 版本一致性校验通过: ${PKG_VERSION}"
    exit 0
fi

echo "更新版本号: $PKG_VERSION"

# BSD sed(macOS) 的 -i 必须跟备份后缀参数, GNU sed(Linux) 则不能跟。
# 不做区分的话在 macOS 上会把 s/// 脚本当成备份后缀, 报 "invalid command code"
# 且文件不被修改 —— 发布流程会在版本号 bump 之后中断, 留下不一致状态。
if sed --version >/dev/null 2>&1; then
    sed_inplace() { sed -i "$@"; }
else
    sed_inplace() { sed -i '' "$@"; }
fi

# 更新 internal/version/version.go
sed_inplace "s/const Version = \".*\"/const Version = \"$PKG_VERSION\"/" "${PROJECT_ROOT}/internal/version/version.go"
echo "✓ 更新成功 internal/version/version.go"

# 更新 frontend/package-lock.json 根版本号
if [ -f "${PROJECT_ROOT}/frontend/package-lock.json" ]; then
    node -e "
const fs = require('fs');
const p = process.argv[1];
const v = process.argv[2];
const data = JSON.parse(fs.readFileSync(p, 'utf8'));
data.version = v;
if (data.packages && data.packages['']) {
  data.packages[''].version = v;
}
fs.writeFileSync(p, JSON.stringify(data, null, 2) + '\n');
" "${PROJECT_ROOT}/frontend/package-lock.json" "$PKG_VERSION"
    echo "✓ 更新成功 frontend/package-lock.json"
fi

# 更新 install.sh (仅当存在固定 VERSION="v..." 声明时替换)
if [ -f "${PROJECT_ROOT}/install.sh" ] && grep -q '^VERSION="v' "${PROJECT_ROOT}/install.sh"; then
    sed_inplace "s/VERSION=\"v.*\"/VERSION=\"v$PKG_VERSION\"/" "${PROJECT_ROOT}/install.sh"
    echo "✓ 更新成功 install.sh"
fi

# 更新 quick-install.sh
if [ -f "${PROJECT_ROOT}/quick-install.sh" ] && grep -q '^VERSION="v' "${PROJECT_ROOT}/quick-install.sh"; then
    sed_inplace "s/VERSION=\"v.*\"/VERSION=\"v$PKG_VERSION\"/" "${PROJECT_ROOT}/quick-install.sh"
    echo "✓ 更新成功 quick-install.sh"
fi

# 更新 use-version-check.ts
sed_inplace "s/const CURRENT_VERSION = '.*'/const CURRENT_VERSION = '$PKG_VERSION'/" "${PROJECT_ROOT}/frontend/src/hooks/use-version-check.ts"
echo "✓ 更新成功 frontend/src/hooks/use-version-check.ts"

echo ""
echo "版本号同步完成: $PKG_VERSION"
