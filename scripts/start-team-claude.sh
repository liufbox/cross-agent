#!/usr/bin/env bash
set -euo pipefail

# AgentLink Team macOS/POSIX Claude Channel launcher (Bash 3.2+ compatible).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

SESSION=""
IS_RESUME=0
EXE=""
DIRECTORY=""
PROJECT=""
WINDOW_TITLE=""
SESSION_NAME=""
INITIAL_PROMPT=""
ALLOWED_TOOLS=()
EXTRA_ARGS=()
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: start-team-claude.sh [options]

Options:
  --session <uuid>          Resume an existing Claude session UUID
  --exe <path>              Path to agentlink binary (default: <root>/bin/team/agentlink)
  --directory <dir>         Working directory for Claude session
  --project <uuid>          Optional AgentLink project UUID to record workspace mapping
  --window-title <title>    Optional terminal title
  --session-name <name>     Optional Claude --name display label
  --initial-prompt <text>   Optional initial prompt for new sessions only
  --allowed-tool <tool>     Extra --allowedTools entry (repeatable)
  --extra-arg <arg>         Extra Claude CLI flag/argument (repeatable)
  --dry-run                 Generate mcp.json/settings.json and print command without launching Claude
  -h, --help                Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --session)
      [[ $# -ge 2 ]] || { echo "ERROR: --session requires a UUID" >&2; exit 2; }
      SESSION="$2"
      if [[ -n "$SESSION" ]]; then IS_RESUME=1; fi
      shift 2
      ;;
    --exe)
      [[ $# -ge 2 ]] || { echo "ERROR: --exe requires a path" >&2; exit 2; }
      EXE="$2"
      shift 2
      ;;
    --directory)
      [[ $# -ge 2 ]] || { echo "ERROR: --directory requires a path" >&2; exit 2; }
      DIRECTORY="$2"
      shift 2
      ;;
    --project)
      [[ $# -ge 2 ]] || { echo "ERROR: --project requires a UUID" >&2; exit 2; }
      PROJECT="$2"
      shift 2
      ;;
    --window-title)
      [[ $# -ge 2 ]] || { echo "ERROR: --window-title requires text" >&2; exit 2; }
      WINDOW_TITLE="$2"
      shift 2
      ;;
    --session-name)
      [[ $# -ge 2 ]] || { echo "ERROR: --session-name requires text" >&2; exit 2; }
      SESSION_NAME="$2"
      shift 2
      ;;
    --initial-prompt)
      [[ $# -ge 2 ]] || { echo "ERROR: --initial-prompt requires text" >&2; exit 2; }
      INITIAL_PROMPT="$2"
      shift 2
      ;;
    --allowed-tool)
      [[ $# -ge 2 ]] || { echo "ERROR: --allowed-tool requires a value" >&2; exit 2; }
      ALLOWED_TOOLS+=("$2")
      shift 2
      ;;
    --extra-arg)
      [[ $# -ge 2 ]] || { echo "ERROR: --extra-arg requires a value" >&2; exit 2; }
      EXTRA_ARGS+=("$2")
      shift 2
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

to_lower() {
  printf '%s' "$1" | tr '[:upper:]' '[:lower:]'
}

json_escape() {
  local s="$1"
  s="$(printf '%s' "$s" | tr -d '\000-\037\177')"
  s="${s//\\/\\\\}"
  s="${s//\"/\\\"}"
  printf '%s' "$s"
}

is_uuid() {
  [[ "$1" =~ ^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$ ]]
}

if [[ -z "$SESSION" ]]; then
  if command -v uuidgen >/dev/null 2>&1; then
    SESSION="$(to_lower "$(uuidgen)")"
  elif [[ -r /proc/sys/kernel/random/uuid ]]; then
    SESSION="$(to_lower "$(cat /proc/sys/kernel/random/uuid)")"
  elif command -v python3 >/dev/null 2>&1; then
    SESSION="$(python3 -c 'import uuid; print(uuid.uuid4())')"
  else
    echo "ERROR: unable to generate session UUID (uuidgen/python3 missing)" >&2
    exit 1
  fi
fi

if ! is_uuid "$SESSION"; then
  echo "ERROR: Session must be a valid UUID: $SESSION" >&2
  exit 1
fi
SESSION="$(to_lower "$SESSION")"

if [[ -z "$EXE" ]]; then
  EXE="${ROOT_DIR}/bin/team/agentlink"
fi
if [[ "$EXE" != /* ]]; then
  EXE="$(cd "$(dirname "$EXE")" && pwd)/$(basename "$EXE")"
fi
if [[ ! -f "$EXE" || ! -x "$EXE" ]]; then
  echo "ERROR: AgentLink executable not found or not executable: $EXE" >&2
  exit 1
fi

if [[ -n "$DIRECTORY" ]]; then
  if [[ ! -d "$DIRECTORY" ]]; then
    echo "ERROR: Claude workspace not found: $DIRECTORY" >&2
    exit 1
  fi
  DIRECTORY="$(cd "$DIRECTORY" && pwd)"
fi

resolve_claude_bin() {
  if command -v claude >/dev/null 2>&1; then
    command -v claude
    return 0
  fi
  local candidate
  for candidate in "${HOME}/.local/bin/claude" "/opt/homebrew/bin/claude" "/usr/local/bin/claude"; do
    if [[ -x "$candidate" && ! -d "$candidate" ]]; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
}

CLAUDE_BIN=""
if CLAUDE_BIN="$(resolve_claude_bin)"; then
  :
elif [[ "$DRY_RUN" -eq 1 ]]; then
  CLAUDE_BIN="claude"
else
  echo "ERROR: 未找到 Claude Code 可执行文件（claude）。请先安装并确认已加入 PATH。" >&2
  exit 1
fi

if [[ -n "${AGENTLINK_HOME:-}" ]]; then
  if [[ "$AGENTLINK_HOME" != /* ]]; then
    echo "ERROR: AGENTLINK_HOME must be an absolute path: $AGENTLINK_HOME" >&2
    exit 1
  fi
  TEAM_HOME="$AGENTLINK_HOME"
else
  TEAM_HOME="${HOME}/Library/Application Support/AgentLink/team"
fi

COMPACT_ID="${SESSION//-/}"
PEER_NAME="al-${COMPACT_ID:0:12}"
SESSION_DIR="${TEAM_HOME}/claude-sessions/${SESSION}"
mkdir -p "$SESSION_DIR"
chmod 700 "$SESSION_DIR"

MCP_PATH="${SESSION_DIR}/mcp.json"
SETTINGS_PATH="${SESSION_DIR}/settings.json"

ESC_EXE="$(json_escape "$EXE")"
ESC_HOME="$(json_escape "$TEAM_HOME")"
ESC_SESSION="$(json_escape "$SESSION")"

cat > "$MCP_PATH" <<EOF
{
  "mcpServers": {
    "agentlink": {
      "type": "stdio",
      "command": "${ESC_EXE}",
      "args": ["team", "channel", "--session", "${ESC_SESSION}"],
      "env": {
        "AGENTLINK_HOME": "${ESC_HOME}"
      }
    }
  }
}
EOF
chmod 600 "$MCP_PATH"

HOOK_CMD="\"\$AGENTLINK_CLAUDE_TITLE_EXE\" team claude-title --session ${SESSION}"
ESC_HOOK="$(json_escape "$HOOK_CMD")"

write_default_settings() {
  cat > "$SETTINGS_PATH" <<EOF
{
  "permissions": {
    "allow": [
      "mcp__agentlink__inbox",
      "mcp__agentlink__inbox_batch",
      "mcp__agentlink__recover_list",
      "mcp__agentlink__ack",
      "mcp__agentlink__ack_batch",
      "mcp__agentlink__consume"
    ]
  },
  "hooks": {
    "SessionStart": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "${ESC_HOOK}"
          }
        ]
      }
    ],
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "${ESC_HOOK}"
          }
        ]
      }
    ]
  }
}
EOF
}

if [[ -f "$SETTINGS_PATH" ]] && command -v python3 >/dev/null 2>&1; then
  python3 - "$SETTINGS_PATH" "$HOOK_CMD" <<'PYEOF'
import json, sys

path, hook_cmd = sys.argv[1], sys.argv[2]
required = [
    "mcp__agentlink__inbox",
    "mcp__agentlink__inbox_batch",
    "mcp__agentlink__recover_list",
    "mcp__agentlink__ack",
    "mcp__agentlink__ack_batch",
    "mcp__agentlink__consume",
]
try:
    with open(path, "r", encoding="utf-8") as f:
        data = json.load(f)
    if not isinstance(data, dict):
        data = {}
except Exception:
    data = {}

perms = data.get("permissions")
if not isinstance(perms, dict):
    perms = {}
allow = perms.get("allow")
if not isinstance(allow, list):
    allow = []
for item in required:
    if item not in allow:
        allow.append(item)
perms["allow"] = allow
data["permissions"] = perms

hooks = data.get("hooks")
if not isinstance(hooks, dict):
    hooks = {}
entry = [{"hooks": [{"type": "command", "command": hook_cmd}]}]
hooks["SessionStart"] = entry
hooks["UserPromptSubmit"] = entry
data["hooks"] = hooks

with open(path, "w", encoding="utf-8") as f:
    json.dump(data, f, ensure_ascii=False, indent=2)
    f.write("\n")
PYEOF
else
  write_default_settings
fi
chmod 600 "$SETTINGS_PATH"

if [[ -n "$DIRECTORY" ]] && command -v python3 >/dev/null 2>&1; then
  mkdir -p "$TEAM_HOME"
  python3 - "${TEAM_HOME}/local-workspaces.json" "$SESSION" "$PROJECT" "$DIRECTORY" <<'PYEOF' || true
import json, os, re, sys, tempfile

ws_path, session_id, project_id, directory = sys.argv[1:5]
uuid_re = re.compile(r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")
obj = {"projects": {}, "sessions": {}, "project_claude_args": {}}
if os.path.isfile(ws_path):
    try:
        with open(ws_path, "r", encoding="utf-8") as f:
            raw = json.load(f)
        if isinstance(raw, dict):
            obj.update(raw)
    except Exception:
        pass
if not isinstance(obj.get("sessions"), dict):
    obj["sessions"] = {}
if not isinstance(obj.get("projects"), dict):
    obj["projects"] = {}
obj["sessions"][session_id] = directory
if project_id and uuid_re.match(project_id):
    obj["projects"][project_id.lower()] = directory
fd, tmp = tempfile.mkstemp(prefix=".local-workspaces-", suffix=".tmp", dir=os.path.dirname(ws_path))
try:
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(obj, f, ensure_ascii=False, indent=2)
        f.write("\n")
    os.chmod(tmp, 0o600)
    os.replace(tmp, ws_path)
except Exception:
    try:
        os.unlink(tmp)
    except Exception:
        pass
PYEOF
fi

CLEAN_NAME="$(printf '%s' "$SESSION_NAME" | tr -d '\000-\037\177"')"
if [[ "$CLEAN_NAME" =~ ^al-[0-9a-f]{12}$ ]]; then
  CLEAN_NAME=""
fi
if [[ "$IS_RESUME" -eq 1 && -z "$CLEAN_NAME" && -f "${SESSION_DIR}/title.json" ]] && command -v python3 >/dev/null 2>&1; then
  CLEAN_NAME="$(python3 - "${SESSION_DIR}/title.json" <<'PYEOF' || true
import json, re, sys
try:
    with open(sys.argv[1], "r", encoding="utf-8") as f:
        t = str(json.load(f).get("title", ""))
    t = re.sub(r'[\x00-\x1f\x7f"]', "", t).strip()
    if t and not re.match(r"^al-[0-9a-f]{12}$", t):
        print(t)
except Exception:
    pass
PYEOF
)"
fi

CLAUDE_ARGS=()
if [[ "$IS_RESUME" -eq 1 ]]; then
  CLAUDE_ARGS+=("--resume" "$SESSION")
else
  CLAUDE_ARGS+=("--session-id" "$SESSION")
fi
if [[ -n "$CLEAN_NAME" ]]; then
  CLAUDE_ARGS+=("--name" "$CLEAN_NAME")
elif [[ "$IS_RESUME" -eq 0 ]]; then
  CLAUDE_ARGS+=("--name" "$PEER_NAME")
fi
CLAUDE_ARGS+=("--mcp-config" "$MCP_PATH" "--settings" "$SETTINGS_PATH" "--dangerously-load-development-channels" "server:agentlink")

HAS_SKIP_PERM=0
if [[ ${#EXTRA_ARGS[@]} -gt 0 ]]; then
  for a in "${EXTRA_ARGS[@]}"; do
    if [[ "$a" == "--allow-dangerously-skip-permissions" ]]; then
      HAS_SKIP_PERM=1
      break
    fi
  done
fi
if [[ "$HAS_SKIP_PERM" -eq 0 ]]; then
  CLAUDE_ARGS+=("--allow-dangerously-skip-permissions")
fi
if [[ ${#ALLOWED_TOOLS[@]} -gt 0 ]]; then
  CLAUDE_ARGS+=("--allowedTools")
  for t in "${ALLOWED_TOOLS[@]}"; do
    CLAUDE_ARGS+=("$t")
  done
fi
if [[ ${#EXTRA_ARGS[@]} -gt 0 ]]; then
  for a in "${EXTRA_ARGS[@]}"; do
    CLAUDE_ARGS+=("$a")
  done
fi
if [[ "$IS_RESUME" -eq 0 && -n "$INITIAL_PROMPT" ]]; then
  CLEAN_PROMPT="$(printf '%s' "$INITIAL_PROMPT" | tr '\r\n\t' '   ' | tr -d '\000-\037\177' | awk '{$1=$1; print}')"
  if [[ -n "$CLEAN_PROMPT" ]]; then
    CLAUDE_ARGS+=("--" "$CLEAN_PROMPT")
  fi
fi

export AGENTLINK_HOME="$TEAM_HOME"
export AGENTLINK_CLAUDE_PEER="$PEER_NAME"
export AGENTLINK_CLAUDE_TITLE_EXE="$EXE"

if [[ -n "$WINDOW_TITLE" && -t 1 ]]; then
  SAFE_TITLE="$(printf '%s' "$WINDOW_TITLE" | tr -d '\000-\037\177')"
  printf '\033]0;%s\007' "$SAFE_TITLE"
fi

if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "session=${SESSION}"
  echo "peer=${PEER_NAME}"
  echo "team_home=${TEAM_HOME}"
  echo "mcp_config=${MCP_PATH}"
  echo "settings=${SETTINGS_PATH}"
  echo "claude_bin=${CLAUDE_BIN}"
  printf 'args=%s\n' "${CLAUDE_ARGS[*]}"
  exit 0
fi

echo "提示：启动首屏 10-20 秒内若短暂出现 \"server:agentlink · no MCP server configured with that name\"，属 MCP 预热时序现象，可输入 /mcp 确认已连接。"
if [[ -n "$DIRECTORY" ]]; then
  cd "$DIRECTORY"
fi
exec "$CLAUDE_BIN" "${CLAUDE_ARGS[@]}"
