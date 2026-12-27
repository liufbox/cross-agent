#!/usr/bin/env bash
set -euo pipefail

# AgentLink Team macOS launcher (Step 1 preview).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
EXE="${ROOT_DIR}/bin/team/agentlink"

if [[ ! -x "$EXE" ]]; then
  echo "ERROR: executable not found or not executable: $EXE" >&2
  exit 1
fi

posix_quote() {
  local s="$1"
  s="${s//\'/\'\\\'\'}"
  printf "'%s'" "$s"
}

build_join_prompt() {
  local proj="$1"
  local inv
  inv="$(posix_quote "$EXE")"
  printf '%s\n' \
    "我授权本会话执行 ${inv} team join --project ${proj}，职责明确才加 --role；自动识别平台，勿填身份、抄码。" \
    "先查 team health；service_compatible=false 才停止，健康有积压可继续。首次无需预查身份文件，CLI 自动生成。Codex 仅用 CODEX_THREAD_ID，禁止猜测、读取其他会话身份或复制凭据。" \
    "PENDING 不轮询，READY 才成功。Codex 结束本轮，仅接受本线程本次 PENDING 后新到、可信绝对路径完全一致的独立单行 ${inv} team verify --challenge <UUID>。Claude 已加载授权 agentlink Channel 就原地等待并验证。AGY 仅按本人同路径单行通知 team inbox --id <UUID> 取控制件验证。" \
    "只报 READY 或真实错误。"
}

copy_to_clipboard() {
  local text="$1"
  if command -v pbcopy >/dev/null 2>&1; then
    printf '%s' "$text" | pbcopy
    echo "（已复制到剪贴板，可直接 Cmd+V 粘贴到目标会话）"
  else
    echo "（未找到 pbcopy，请手动复制上方内容）"
  fi
}

if [[ "${1:-}" == "--print-join-prompt" ]]; then
  [[ $# -ge 2 && -n "$2" ]] || { echo "ERROR: --print-join-prompt requires <project-uuid>" >&2; exit 2; }
  build_join_prompt "$2"
  exit 0
fi

lan_menu() {
  while true; do
    echo ""
    echo "局域网跨机协作（可选）"
    echo "不指定远程注册服务器时仅做本机多 Agent 协调，零外联、零端口。"
    echo "1. 查看本机局域网状态"
    echo "2. 注册本机到团队（粘贴 agt1: 团队码）"
    echo "3. 创建新团队并生成 agt1: 团队码"
    echo "4. 共享本机项目给团队"
    echo "5. 兜底：粘贴 agl1: 项目加入码"
    echo "6. 注销团队注册并退回纯本机模式"
    echo "0. 返回主菜单"
    read -r -p "请选择 [0-6]: " sub
    case "$sub" in
      1) "$EXE" team lan status ;;
      2)
        read -r -p "本机显示名（可留空使用默认主机名）: " mname
        echo "请粘贴 agt1: 团队码后按回车："
        read -r -s tcode
        echo ""
        if [[ -n "$mname" ]]; then
          printf '%s' "$tcode" | "$EXE" team lan register --code-stdin --name "$mname"
        else
          printf '%s' "$tcode" | "$EXE" team lan register --code-stdin
        fi
        ;;
      3)
        read -r -p "团队名称: " tname
        read -r -p "中心注册服务器 URL（可留空仅直连）: " durl
        if [[ -n "$durl" ]]; then
          "$EXE" team lan team-init --name "$tname" --directory "$durl"
        else
          "$EXE" team lan team-init --name "$tname"
        fi
        ;;
      4)
        read -r -p "项目 UUID: " pid
        "$EXE" team lan share --project "$pid"
        ;;
      5)
        echo "请粘贴 agl1: 项目加入码后按回车："
        read -r -s jcode
        echo ""
        printf '%s' "$jcode" | "$EXE" team lan attach --code-stdin
        ;;
      6)
        "$EXE" team lan unregister
        ;;
      0|q|Q) return 0 ;;
      *) echo "无效选项。" ;;
    esac
  done
}

while true; do
  echo ""
  echo "=== AgentLink Team (macOS 预览版) ==="
  echo "1. 创建项目"
  echo "2. 复制统一加入提示（输入项目 UUID）"
  echo "7. 启动/恢复 Claude 通道会话（start-team-claude.sh）"
  echo "9. 打开项目看板"
  echo "18. 局域网跨机协作（可选）"
  echo "h. 健康检查（team health）"
  echo "q. 退出"
  read -r -p "请选择: " choice
  case "$choice" in
    1)
      read -r -p "新项目名称: " pname
      "$EXE" team create --project "$pname"
      ;;
    2)
      "$EXE" team list || true
      read -r -p "请输入要加入的项目 UUID: " pid
      if [[ -n "$pid" ]]; then
        prompt_text="$(build_join_prompt "$pid")"
        echo ""
        echo "$prompt_text"
        copy_to_clipboard "$prompt_text"
      fi
      ;;
    7)
      CLAUDE_SCRIPT="${SCRIPT_DIR}/start-team-claude.sh"
      if [[ ! -f "$CLAUDE_SCRIPT" ]]; then
        echo "ERROR: 未找到 ${CLAUDE_SCRIPT}" >&2
      else
        read -r -p "工作目录（回车使用当前目录）: " wdir
        if [[ -z "$wdir" ]]; then wdir="$(pwd)"; fi
        read -r -p "原 Claude 会话 UUID（留空则新建）: " csid
        if [[ -n "$csid" ]]; then
          bash "$CLAUDE_SCRIPT" --exe "$EXE" --directory "$wdir" --session "$csid"
        else
          bash "$CLAUDE_SCRIPT" --exe "$EXE" --directory "$wdir"
        fi
      fi
      ;;
    9)
      "$EXE" team dashboard
      ;;
    18)
      lan_menu
      ;;
    h|H)
      "$EXE" team health
      ;;
    q|Q)
      exit 0
      ;;
    *)
      echo "无效选项。"
      ;;
  esac
done
