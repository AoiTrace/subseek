#!/bin/bash
# 自动发布脚本
# 触发方式：commit message 包含 [release] 时由 post-commit hook 调用
# 流程：bump version -> 更新 README changelog -> commit -> tag -> push -> 创建 GitHub Release

set -e

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(dirname "$SCRIPT_DIR")"
cd "$PROJECT_ROOT"

# 获取上一个 tag
PREV_TAG=$(git describe --tags --abbrev=0 2>/dev/null || echo "")
if [ -z "$PREV_TAG" ]; then
  echo "[ERROR] 没有找到上一个 tag，无法生成 changelog"
  exit 1
fi

# 收集自上个 tag 以来的 commit messages（排除版本号 commit 和 merge commit）
# 排除版本号 commit(v0.9.3)及其 revert(Revert "v0.9.3"):撤回一次发布再重发时,这两条都不该进 changelog
COMMITS=$(git log "${PREV_TAG}..HEAD" --pretty=format:"- %s" --no-merges | grep -Ev '^- (v[0-9]|Revert "v[0-9])' || true)
if [ -z "$COMMITS" ]; then
  echo "[SKIP] 没有新的 commit，跳过发布"
  exit 0
fi

echo "=== 变更内容 ==="
echo "$COMMITS"
echo ""

# 1. bump version
echo "[1/5] 升级版本号..."
cd "$PROJECT_ROOT/frontend"
if [ -n "$1" ]; then
  npm version "$1" --no-git-tag-version
else
  npm version patch --no-git-tag-version
fi
NEW_VERSION=$(node -p "require('./package.json').version")
cd "$PROJECT_ROOT"

# 同步版本号到其他文件并校验一致性
bash scripts/sync-version.sh
bash scripts/sync-version.sh --check --tag "v${NEW_VERSION}"

echo "  -> 新版本: v${NEW_VERSION}"

# 2. 更新 README changelog
echo "[2/5] 更新新 README changelog..."
TODAY=$(date +%Y-%m-%d)

# 生成 changelog 条目到临时文件
TMPFILE=$(mktemp)
echo "### v${NEW_VERSION} (${TODAY})" > "$TMPFILE"
echo "$COMMITS" >> "$TMPFILE"

# 找到插入点（<summary>更新日志</summary> 后的空行），在其后插入
INSERT_LINE=$(grep -n '<summary>更新日志</summary>' "$PROJECT_ROOT/README.md" | head -1 | cut -d: -f1)
INSERT_LINE=$((INSERT_LINE + 1))

# 用 head/tail 拼接
{
  head -n "$INSERT_LINE" "$PROJECT_ROOT/README.md"
  cat "$TMPFILE"
  tail -n +"$((INSERT_LINE + 1))" "$PROJECT_ROOT/README.md"
} > "$PROJECT_ROOT/README.md.tmp"
mv "$PROJECT_ROOT/README.md.tmp" "$PROJECT_ROOT/README.md"
rm -f "$TMPFILE"

echo "  -> README 已更新"

# 3. commit + tag
echo "[3/5] 创建 commit 和 tag..."
git add -A
git commit -m "v${NEW_VERSION}" --no-verify
git tag "v${NEW_VERSION}"

echo "  -> tag: v${NEW_VERSION}"

# 4. push
echo "[4/5] 推送到远程..."
git push origin main
git push origin "v${NEW_VERSION}"

# 5. 创建 GitHub Release
echo "[5/5] 创建 GitHub Release..."
RELEASE_BODY="## 更新日志
### v${NEW_VERSION} (${TODAY})
${COMMITS}

## 静默模式（需要在系统管理手动开启）
服务默认返回404，获取一次订阅后或重启后恢复15分钟正常访问
登录频率限制为每个ip60分钟5次

## 更新版本
从 0.3.5 版本 开始，可以在网页端直接检查并更新应用。
使用 Docker 部署时可使用镜像地址
\`ghcr.io/aoitrace/subseek:latest\`

## 操作方法：
进入 「个人设置」 菜单 → 点击 「检查更新」 按钮 → 确认更新

## 其他版本安装及更新方式查看文档 [Subseek 文档](https://github.com/AoiTrace/subseek#readme)"

gh release create "v${NEW_VERSION}" \
  --title "v${NEW_VERSION}" \
  --notes "$RELEASE_BODY" \
  --generate-notes \
  --latest

echo ""
echo "=== 发布完成! v${NEW_VERSION} ==="
echo "  Release: https://github.com/AoiTrace/subseek/releases/tag/v${NEW_VERSION}"
echo "  GitHub Action 将自动打包二进制文件"
