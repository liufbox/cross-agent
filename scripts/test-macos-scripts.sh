#!/usr/bin/env bash
set -euo pipefail

# Smoke test for macOS shell scripts (runs on macOS CI and Linux/Git Bash).
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

bash -n "${SCRIPT_DIR}/install-macos.sh"
bash -n "${SCRIPT_DIR}/start-agentlink.sh"
bash -n "${SCRIPT_DIR}/start-team-claude.sh"
if [[ -f "${SCRIPT_DIR}/test-macos-e2e.sh" ]]; then
  bash -n "${SCRIPT_DIR}/test-macos-e2e.sh"
fi

TMP_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMP_ROOT"' EXIT

PKG="${TMP_ROOT}/pkg"
HOME_DIR="${TMP_ROOT}/home"
INSTALL_DIR="${TMP_ROOT}/AgentLink Install With Spaces"
DATA_DIR="${TMP_ROOT}/data dir"
WORK_DIR="${TMP_ROOT}/my repo"
mkdir -p "${PKG}/bin/team" "${PKG}/scripts" "${PKG}/docs" "$HOME_DIR" "$DATA_DIR" "$WORK_DIR"

printf '#!/usr/bin/env bash\necho mock-agentlink "$@"\n' > "${PKG}/bin/team/agentlink"
chmod 755 "${PKG}/bin/team/agentlink"
cp "${SCRIPT_DIR}/install-macos.sh" "${SCRIPT_DIR}/start-agentlink.sh" "${SCRIPT_DIR}/start-team-claude.sh" "${PKG}/scripts/"
printf '<html></html>\n' > "${PKG}/使用手册.html"
printf '# AI Guide\n' > "${PKG}/AI使用说明.md"
printf '# Doc\n' > "${PKG}/docs/macos-support.md"
printf 'keep-me' > "${DATA_DIR}/team.db"

HOME="$HOME_DIR" AGENTLINK_HOME="$DATA_DIR" \
  bash "${PKG}/scripts/install-macos.sh" --dir "$INSTALL_DIR" --no-launchagent --no-path-link --allow-non-darwin

test -x "${INSTALL_DIR}/bin/team/agentlink"
test -x "${INSTALL_DIR}/scripts/start-agentlink.sh"
test -x "${INSTALL_DIR}/scripts/start-team-claude.sh"
test -f "${INSTALL_DIR}/使用手册.html"
test -f "${INSTALL_DIR}/AI使用说明.md"
test "$(cat "${DATA_DIR}/team.db")" = "keep-me"

PROMPT="$(bash "${INSTALL_DIR}/scripts/start-agentlink.sh" --print-join-prompt "11111111-1111-4111-8111-111111111111")"
if [[ "$PROMPT" == *"& '"* ]]; then
  echo "FAIL: macOS join prompt must not use PowerShell '&' invocation" >&2
  exit 1
fi
if [[ "$PROMPT" != *"team join --project 11111111-1111-4111-8111-111111111111"* ]]; then
  echo "FAIL: macOS join prompt missing team join command" >&2
  exit 1
fi

DRY_OUT="$(HOME="$HOME_DIR" AGENTLINK_HOME="$DATA_DIR" bash "${INSTALL_DIR}/scripts/start-team-claude.sh" \
  --exe "${INSTALL_DIR}/bin/team/agentlink" \
  --directory "$WORK_DIR" \
  --project "11111111-1111-4111-8111-111111111111" \
  --session "22222222-2222-4222-8222-222222222222" \
  --session-name "dev" \
  --dry-run)"
SESSION_DIR="${DATA_DIR}/claude-sessions/22222222-2222-4222-8222-222222222222"
test -f "${SESSION_DIR}/mcp.json"
test -f "${SESSION_DIR}/settings.json"
if command -v python3 >/dev/null 2>&1; then
  python3 -m json.tool "${SESSION_DIR}/mcp.json" >/dev/null
  python3 -m json.tool "${SESSION_DIR}/settings.json" >/dev/null
elif command -v plutil >/dev/null 2>&1; then
  plutil -lint "${SESSION_DIR}/mcp.json" >/dev/null
  plutil -lint "${SESSION_DIR}/settings.json" >/dev/null
fi
if [[ "$DRY_OUT" != *"--resume 22222222-2222-4222-8222-222222222222"* ]]; then
  echo "FAIL: start-team-claude.sh --dry-run missing --resume flag: $DRY_OUT" >&2
  exit 1
fi
if [[ "$(uname -s)" == "Darwin" ]]; then
  PERM="$(stat -f '%Lp' "$SESSION_DIR")"
  test "$PERM" = "700"
fi

# Uninstall removes install dir while preserving team.db in data dir.
HOME="$HOME_DIR" AGENTLINK_HOME="$DATA_DIR" \
  bash "${INSTALL_DIR}/scripts/install-macos.sh" --uninstall --dir "$INSTALL_DIR" --allow-non-darwin
test ! -d "$INSTALL_DIR"
test "$(cat "${DATA_DIR}/team.db")" = "keep-me"

echo "macOS script smoke tests passed."
