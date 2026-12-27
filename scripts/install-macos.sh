#!/usr/bin/env bash
set -euo pipefail

# AgentLink Team macOS installer.
# Default install directory: $HOME/Applications/AgentLink
# Default data directory:    $HOME/Library/Application Support/AgentLink/team

INSTALL_DIR="${HOME}/Applications/AgentLink"
NO_LAUNCHAGENT=0
NO_PATH_LINK=0
DRY_RUN=0
UNINSTALL=0
ALLOW_NON_DARWIN=0

usage() {
  cat <<'EOF'
Usage: install-macos.sh [options]

Options:
  --dir <path>         Install directory (default: ~/Applications/AgentLink)
  --no-launchagent     Do not write or load ~/Library/LaunchAgents plist
  --no-path-link       Do not create ~/.local/bin/agentlink symlink
  --dry-run            Print planned actions without writing files
  --uninstall          Remove installed binaries, LaunchAgent, and matching PATH link (preserves team.db)
  --allow-non-darwin   Allow running outside macOS (for script testing)
  -h, --help           Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dir)
      [[ $# -ge 2 ]] || { echo "ERROR: --dir requires a path" >&2; exit 2; }
      INSTALL_DIR="$2"
      shift 2
      ;;
    --no-launchagent) NO_LAUNCHAGENT=1; shift ;;
    --no-path-link)   NO_PATH_LINK=1; shift ;;
    --dry-run)        DRY_RUN=1; shift ;;
    --uninstall)      UNINSTALL=1; shift ;;
    --allow-non-darwin) ALLOW_NON_DARWIN=1; shift ;;
    -h|--help)        usage; exit 0 ;;
    *) echo "ERROR: unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

OS_NAME="$(uname -s)"
if [[ "$OS_NAME" != "Darwin" && "$ALLOW_NON_DARWIN" -ne 1 ]]; then
  echo "ERROR: install-macos.sh is intended for macOS (detected: $OS_NAME)." >&2
  exit 1
fi

DATA_DIR="${AGENTLINK_HOME:-${HOME}/Library/Application Support/AgentLink/team}"
BIN_DIR="${INSTALL_DIR}/bin/team"
SCRIPTS_DST="${INSTALL_DIR}/scripts"
DOCS_DST="${INSTALL_DIR}/docs"
DEST_BIN="${BIN_DIR}/agentlink"
PLIST_DIR="${HOME}/Library/LaunchAgents"
PLIST_PATH="${PLIST_DIR}/com.agentlink.team.serve.plist"
LINK_DIR="${HOME}/.local/bin"
LINK_PATH="${LINK_DIR}/agentlink"

if [[ "$UNINSTALL" -eq 1 ]]; then
  echo "=== AgentLink Team macOS 卸载 ==="
  echo "安装目录: ${INSTALL_DIR}"
  echo "保留数据: ${DATA_DIR}"
  if [[ "$DRY_RUN" -eq 1 ]]; then
    echo "[dry-run] Would unload/remove ${PLIST_PATH}"
    echo "[dry-run] Would remove ${LINK_PATH} if it points to ${DEST_BIN}"
    echo "[dry-run] Would remove ${INSTALL_DIR}"
    exit 0
  fi
  if [[ -f "$PLIST_PATH" ]]; then
    if command -v launchctl >/dev/null 2>&1; then
      launchctl bootout "gui/$(id -u)" "$PLIST_PATH" 2>/dev/null || launchctl unload "$PLIST_PATH" 2>/dev/null || true
    fi
    rm -f "$PLIST_PATH"
    echo "已移除 LaunchAgent: ${PLIST_PATH}"
  fi
  if [[ -L "$LINK_PATH" ]]; then
    LINK_TARGET="$(readlink "$LINK_PATH" 2>/dev/null || true)"
    if [[ "$LINK_TARGET" == "$DEST_BIN" ]]; then
      rm -f "$LINK_PATH"
      echo "已移除命令行软链: ${LINK_PATH}"
    fi
  fi
  if [[ -d "$INSTALL_DIR" ]]; then
    rm -rf "$INSTALL_DIR"
    echo "已移除安装目录: ${INSTALL_DIR}"
  fi
  echo "数据目录已保留（含 team.db，未删除）: ${DATA_DIR}"
  exit 0
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PKG_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
SRC_BIN="${PKG_ROOT}/bin/team/agentlink"

if [[ ! -f "$SRC_BIN" ]]; then
  echo "ERROR: package binary not found: $SRC_BIN" >&2
  exit 1
fi

xml_escape() {
  local s="$1"
  s="${s//&/&amp;}"
  s="${s//</&lt;}"
  s="${s//>/&gt;}"
  s="${s//\"/&quot;}"
  printf '%s' "$s"
}

echo "=== AgentLink Team macOS 安装向导 ==="
echo "包目录:   ${PKG_ROOT}"
echo "安装目录: ${INSTALL_DIR}"
echo "数据目录: ${DATA_DIR}"

if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "[dry-run] Would copy binary to ${DEST_BIN} (chmod 755)"
  echo "[dry-run] Would copy scripts, docs, 使用手册.html, AI使用说明.md"
  echo "[dry-run] Would ensure ${DATA_DIR} (chmod 700) without overwriting team.db"
  [[ "$NO_PATH_LINK" -eq 0 ]] && echo "[dry-run] Would symlink ${LINK_PATH} -> ${DEST_BIN}"
  [[ "$NO_LAUNCHAGENT" -eq 0 ]] && echo "[dry-run] Would write ${PLIST_PATH}"
  exit 0
fi

mkdir -p "$BIN_DIR" "$SCRIPTS_DST" "$DOCS_DST"
cp "$SRC_BIN" "${DEST_BIN}.new"
chmod 755 "${DEST_BIN}.new"
mv -f "${DEST_BIN}.new" "$DEST_BIN"

for sh_file in install-macos.sh start-agentlink.sh start-team-claude.sh; do
  if [[ -f "${PKG_ROOT}/scripts/${sh_file}" ]]; then
    cp "${PKG_ROOT}/scripts/${sh_file}" "${SCRIPTS_DST}/${sh_file}"
    chmod 755 "${SCRIPTS_DST}/${sh_file}"
  fi
done

for doc in "使用手册.html" "AI使用说明.md"; do
  if [[ -f "${PKG_ROOT}/${doc}" ]]; then
    cp "${PKG_ROOT}/${doc}" "${INSTALL_DIR}/${doc}"
  fi
done

if [[ -d "${PKG_ROOT}/docs" ]]; then
  cp -R "${PKG_ROOT}/docs/." "${DOCS_DST}/"
fi

# Strip macOS Gatekeeper quarantine attribute when present.
if command -v xattr >/dev/null 2>&1; then
  xattr -dr com.apple.quarantine "$INSTALL_DIR" 2>/dev/null || true
fi

# Ensure private data directory without touching existing team.db.
mkdir -p "$DATA_DIR"
chmod 700 "$DATA_DIR"
if [[ -f "${DATA_DIR}/team.db" ]]; then
  echo "已保留现有数据目录与 team.db: ${DATA_DIR}"
fi

if [[ "$NO_PATH_LINK" -eq 0 ]]; then
  mkdir -p "$LINK_DIR"
  ln -sf "$DEST_BIN" "$LINK_PATH"
  echo "已创建命令行入口: ${LINK_PATH} -> ${DEST_BIN}"
fi

if [[ "$NO_LAUNCHAGENT" -eq 0 ]]; then
  mkdir -p "$PLIST_DIR"
  ESC_BIN="$(xml_escape "$DEST_BIN")"
  ESC_LOG_OUT="$(xml_escape "${DATA_DIR}/serve.out.log")"
  ESC_LOG_ERR="$(xml_escape "${DATA_DIR}/serve.err.log")"
  cat > "$PLIST_PATH" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.agentlink.team.serve</string>
  <key>ProgramArguments</key>
  <array>
    <string>${ESC_BIN}</string>
    <string>team</string>
    <string>serve</string>
    <string>--existing</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <false/>
  <key>StandardOutPath</key>
  <string>${ESC_LOG_OUT}</string>
  <key>StandardErrorPath</key>
  <string>${ESC_LOG_ERR}</string>
</dict>
</plist>
EOF
  if command -v launchctl >/dev/null 2>&1; then
    if ! launchctl bootstrap "gui/$(id -u)" "$PLIST_PATH" 2>/dev/null; then
      launchctl load "$PLIST_PATH" 2>/dev/null || echo "提示: 请手动执行 launchctl load \"${PLIST_PATH}\" 启用登录自启。"
    fi
  fi
  echo "已写入 LaunchAgent: ${PLIST_PATH}"
fi

echo ""
echo "=== 安装完成 ==="
echo "启动菜单: '${SCRIPTS_DST}/start-agentlink.sh'"
echo "打开看板: '${DEST_BIN}' team dashboard"
echo "健康检查: '${DEST_BIN}' team health"
echo "提示: 本版本为 macOS Step 1 预览，若出现系统安全提示请确认已执行 xattr -dr com.apple.quarantine '${INSTALL_DIR}'。"
