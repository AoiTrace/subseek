#!/usr/bin/env bash
# Subseek 主控端生产安装/升级/卸载/状态管理脚本 (AoiTrace/subseek)
# 适用于 Debian / Ubuntu Linux (amd64 / arm64)

set -euo pipefail

GITHUB_REPO="AoiTrace/subseek"
SERVICE_NAME="subseek"
INSTALL_DIR="/usr/local/bin"
DATA_DIR="/etc/subseek"
CONFIG_DIR="/etc/subseek"
VERSION="${SUBSEEK_VERSION:-latest}"
BINARY_NAME=""

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m'

echo_info()  { echo -e "${GREEN}[INFO]${NC} $*"; }
echo_warn()  { echo -e "${YELLOW}[WARN]${NC} $*"; }
echo_error() { echo -e "${RED}[ERROR]${NC} $*" >&2; }

check_root() {
    if [ "${EUID:-$(id -u)}" -ne 0 ]; then
        echo_error "请使用 root 权限运行此脚本 (sudo bash install.sh)"
        exit 1
    fi
}

detect_arch() {
    local arch
    arch="$(uname -m)"
    case "$arch" in
        x86_64|amd64)
            BINARY_NAME="subseek-linux-amd64"
            ;;
        aarch64|arm64)
            BINARY_NAME="subseek-linux-arm64"
            ;;
        *)
            echo_error "不支持的系统架构: ${arch}（仅支持 amd64 / arm64）"
            exit 1
            ;;
    esac
    echo_info "检测到架构: ${arch} -> ${BINARY_NAME}"
}

validate_port() {
    local port="$1"
    if [[ ! "$port" =~ ^[0-9]+$ ]] || [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
        echo_error "无效端口: ${port}（必须是 1-65535 的数字）"
        exit 1
    fi
}

install_deps() {
    echo_info "检查基础依赖..."
    if command -v apt-get >/dev/null 2>&1; then
        apt-get update -qq
        apt-get install -y --no-install-recommends ca-certificates curl wget systemd >/dev/null 2>&1 || true
    fi
}

resolve_download_url() {
    if [ "$VERSION" = "latest" ]; then
        echo "https://github.com/${GITHUB_REPO}/releases/latest/download/${BINARY_NAME}"
    else
        echo "https://github.com/${GITHUB_REPO}/releases/download/${VERSION}/${BINARY_NAME}"
    fi
}

download_and_verify() {
    local url tmp_bin checksum_url tmp_sum
    url="$(resolve_download_url)"
    tmp_bin="$(mktemp "/tmp/${SERVICE_NAME}.XXXXXX")"
    tmp_sum="$(mktemp "/tmp/${SERVICE_NAME}-sum.XXXXXX")"
    trap 'rm -f -- "$tmp_bin" "$tmp_sum"' RETURN

    echo_info "正在下载 ${url} ..."
    curl -fsSL --retry 3 -o "$tmp_bin" "$url"

    checksum_url="${url%/*}/checksums.txt"
    if curl -fsSL -o "$tmp_sum" "$checksum_url" 2>/dev/null; then
        if grep -q " ${BINARY_NAME}\$" "$tmp_sum"; then
            local expected actual
            expected="$(grep " ${BINARY_NAME}\$" "$tmp_sum" | awk '{print $1}' | head -n 1)"
            actual="$(sha256sum "$tmp_bin" | awk '{print $1}')"
            if [ "$expected" != "$actual" ]; then
                echo_error "SHA-256 校验失败: expected=${expected} actual=${actual}"
                exit 1
            fi
            echo_info "SHA-256 校验通过"
        fi
    else
        echo_warn "未获取到 checksums.txt，跳过校验"
    fi

    chmod 0755 "$tmp_bin"
    mv -f -- "$tmp_bin" "${INSTALL_DIR}/${SERVICE_NAME}"
    echo_info "已安装二进制至 ${INSTALL_DIR}/${SERVICE_NAME}"
}

write_systemd_unit() {
    local port="$1"
    validate_port "$port"
    mkdir -p -- "$DATA_DIR" "$CONFIG_DIR" "${DATA_DIR}/data" "${DATA_DIR}/subscribes" "${DATA_DIR}/rule_templates"
    chmod 0750 "$DATA_DIR" "${DATA_DIR}/data"
    chmod 0755 "${DATA_DIR}/subscribes" "${DATA_DIR}/rule_templates"

    if [ -f "${DATA_DIR}/traffic.db" ] && [ ! -f "${DATA_DIR}/data/traffic.db" ]; then
        for dbfile in "${DATA_DIR}"/traffic.db*; do
            if [ -e "$dbfile" ]; then
                mv -- "$dbfile" "${DATA_DIR}/data/"
            fi
        done
        echo_info "已迁移旧数据库至 ${DATA_DIR}/data/"
    fi

    cat > "/etc/systemd/system/${SERVICE_NAME}.service" <<EOF
[Unit]
Description=Subseek Control Plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=${DATA_DIR}
ExecStart=${INSTALL_DIR}/${SERVICE_NAME}
Restart=always
RestartSec=5
StandardOutput=journal
StandardError=journal
SyslogIdentifier=${SERVICE_NAME}

Environment="PORT=${port}"
Environment="DATABASE_PATH=${DATA_DIR}/data/traffic.db"
Environment="LOG_LEVEL=info"

NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF

    systemctl daemon-reload
    echo_info "systemd 服务已写入（端口: ${port}）"
}

read_configured_port() {
    local unit="/etc/systemd/system/${SERVICE_NAME}.service"
    if [ -f "$unit" ]; then
        sed -n 's/^Environment="PORT=\([0-9]*\)"/\1/p' "$unit" | head -n 1
    else
        echo ""
    fi
}

prompt_port() {
    local default_port="$1"
    local input=""
    if [ -t 0 ]; then
        read -r -p "请输入监听端口（默认 ${default_port}）: " input || true
    fi
    if [ -z "$input" ]; then
        input="${PORT:-$default_port}"
    fi
    validate_port "$input"
    echo "$input"
}

install_service() {
    check_root
    detect_arch
    install_deps
    local port
    port="$(prompt_port "8080")"
    download_and_verify
    write_systemd_unit "$port"
    printf '%s\n' "$VERSION" > "${DATA_DIR}/.version"
    systemctl enable --now "${SERVICE_NAME}.service"
    sleep 2
    show_status
}

upgrade_service() {
    check_root
    detect_arch
    if [ ! -f "${INSTALL_DIR}/${SERVICE_NAME}" ]; then
        echo_error "未检测到已安装的 ${SERVICE_NAME}，请先执行安装"
        exit 1
    fi
    local cur_port
    cur_port="$(read_configured_port)"
    cur_port="${cur_port:-8080}"

    echo_info "停止旧服务并备份..."
    systemctl stop "${SERVICE_NAME}.service" || true
    cp -f -- "${INSTALL_DIR}/${SERVICE_NAME}" "${INSTALL_DIR}/${SERVICE_NAME}.bak"

    if ! download_and_verify; then
        echo_error "下载失败，已恢复备份"
        mv -f -- "${INSTALL_DIR}/${SERVICE_NAME}.bak" "${INSTALL_DIR}/${SERVICE_NAME}"
        systemctl start "${SERVICE_NAME}.service" || true
        exit 1
    fi

    write_systemd_unit "$cur_port"
    printf '%s\n' "$VERSION" > "${DATA_DIR}/.version"
    if systemctl start "${SERVICE_NAME}.service"; then
        sleep 2
        show_status
    else
        echo_error "升级后启动失败，正在自动回滚..."
        mv -f -- "${INSTALL_DIR}/${SERVICE_NAME}.bak" "${INSTALL_DIR}/${SERVICE_NAME}"
        systemctl start "${SERVICE_NAME}.service" || true
        exit 1
    fi
}

uninstall_service() {
    check_root
    local keep_data="true"
    if [ -t 0 ]; then
        local choice=""
        read -r -p "是否保留数据目录 ${DATA_DIR}？[Y/n]: " choice || true
        if [[ "$choice" =~ ^[Nn]$ ]]; then
            keep_data="false"
        fi
    fi

    systemctl stop "${SERVICE_NAME}.service" || true
    systemctl disable "${SERVICE_NAME}.service" || true
    rm -f -- "/etc/systemd/system/${SERVICE_NAME}.service"
    systemctl daemon-reload
    rm -f -- "${INSTALL_DIR}/${SERVICE_NAME}" "${INSTALL_DIR}/${SERVICE_NAME}.bak"

    if [ "$keep_data" = "false" ]; then
        rm -rf -- "$DATA_DIR"
        echo_info "已彻底卸载并删除数据目录"
    else
        echo_info "已卸载程序，数据已保留于 ${DATA_DIR}"
    fi
}

show_status() {
    local port ip
    port="$(read_configured_port)"
    port="${port:-8080}"
    ip="$(hostname -I 2>/dev/null | awk '{print $1}' || echo "127.0.0.1")"
    echo ""
    echo "========================================"
    echo_info "Subseek 服务状态"
    echo "========================================"
    if command -v systemctl >/dev/null 2>&1; then
        systemctl is-active "${SERVICE_NAME}.service" && echo_info "状态: 运行中" || echo_warn "状态: 未运行"
    fi
    echo "  程序路径: ${INSTALL_DIR}/${SERVICE_NAME}"
    echo "  数据目录: ${DATA_DIR}"
    echo "  访问地址: http://${ip}:${port}"
    echo "  常用日志: journalctl -u ${SERVICE_NAME} -f"
    echo "========================================"
    echo ""
}

show_menu() {
    echo "=============================="
    echo "   Subseek 主控管理脚本"
    echo "=============================="
    echo "  1) 安装 Subseek"
    echo "  2) 升级 Subseek"
    echo "  3) 查看状态"
    echo "  4) 卸载 Subseek"
    echo "  0) 退出"
    echo "=============================="
    read -r -p "请选择操作 [0-4]: " sel
    case "$sel" in
        1) install_service ;;
        2) upgrade_service ;;
        3) show_status ;;
        4) uninstall_service ;;
        0) exit 0 ;;
        *) echo_error "无效选项: ${sel}"; exit 1 ;;
    esac
}

main() {
    local action="${1:-}"
    case "$action" in
        install)   install_service ;;
        update|upgrade) upgrade_service ;;
        uninstall) uninstall_service ;;
        status)    show_status ;;
        "")
            if [ -t 0 ]; then
                show_menu
            else
                install_service
            fi
            ;;
        *)
            echo "用法: $0 [install|upgrade|update|status|uninstall]"
            exit 1
            ;;
    esac
}

main "$@"
