#!/usr/bin/env bash
set -euo pipefail

# Smoke test for macOS shell scripts (runs on macOS CI and Linux/Git Bash).
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

bash -n "${SCRIPT_DIR}/install-macos.sh"
bash -n "${SCRIPT_DIR}/start-agentlink.sh"

TMP_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMP_ROOT"' EXIT

PKG="${TMP_ROOT}/pkg"
HOME_DIR="${TMP_ROOT}/home"
INSTALL_DIR="${TMP_ROOT}/AgentLink Install With Spaces"
DATA_DIR="${TMP_ROOT}/data dir"
mkdir -p "${PKG}/bin/team" "${PKG}/scripts" "${PKG}/docs" "$HOME_DIR" "$DATA_DIR"

printf '#!/usr/bin/env bash\necho mock-agentlink "$@"\n' > "${PKG}/bin/team/agentlink"
chmod 755 "${PKG}/bin/team/agentlink"
cp "${SCRIPT_DIR}/install-macos.sh" "${SCRIPT_DIR}/start-agentlink.sh" "${PKG}/scripts/"
printf '<html></html>\n' > "${PKG}/使用手册.html"
printf '# AI Guide\n' > "${PKG}/AI使用说明.md"
printf '# Doc\n' > "${PKG}/docs/macos-support.md"
printf 'keep-me' > "${DATA_DIR}/team.db"

HOME="$HOME_DIR" AGENTLINK_HOME="$DATA_DIR" \
  bash "${PKG}/scripts/install-macos.sh" --dir "$INSTALL_DIR" --no-launchagent --no-path-link --allow-non-darwin

test -x "${INSTALL_DIR}/bin/team/agentlink"
test -x "${INSTALL_DIR}/scripts/start-agentlink.sh"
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

echo "macOS script smoke tests passed."
