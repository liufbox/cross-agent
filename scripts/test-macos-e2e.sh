#!/usr/bin/env bash
set -euo pipefail

# Real-binary macOS (and POSIX) E2E smoke test for AgentLink Team.
# Runs entirely on 127.0.0.1 loopback in isolated temp directories.
# Bash 3.2+ compatible.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

TMP_ROOT="$(mktemp -d)"
REG_PID=""
SERVE_A_PID=""
SERVE_B_PID=""
DASH_PID=""

cleanup() {
  local pid
  for pid in "$DASH_PID" "$SERVE_B_PID" "$SERVE_A_PID" "$REG_PID"; do
    if [[ -n "$pid" ]]; then
      kill "$pid" 2>/dev/null || true
    fi
  done
  for pid in "$DASH_PID" "$SERVE_B_PID" "$SERVE_A_PID" "$REG_PID"; do
    if [[ -n "$pid" ]]; then
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -rf "$TMP_ROOT"
}
trap cleanup EXIT

BIN_STAGE="${TMP_ROOT}/bin"
mkdir -p "$BIN_STAGE"

if [[ -n "${AGENTLINK_BIN:-}" && -x "${AGENTLINK_BIN}" ]]; then
  BUILT_AGENTLINK="$AGENTLINK_BIN"
else
  BUILT_AGENTLINK="${BIN_STAGE}/agentlink"
  (cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "$BUILT_AGENTLINK" ./cmd/agentlink)
fi

if [[ -n "${AGENTLINK_REGISTRY_BIN:-}" && -x "${AGENTLINK_REGISTRY_BIN}" ]]; then
  BUILT_REGISTRY="$AGENTLINK_REGISTRY_BIN"
else
  BUILT_REGISTRY="${BIN_STAGE}/agentlink-registry"
  (cd "$REPO_ROOT" && CGO_ENABLED=0 go build -o "$BUILT_REGISTRY" ./cmd/agentlink-registry)
fi

# 1. Install into a path containing spaces using install-macos.sh.
PKG="${TMP_ROOT}/pkg"
INSTALL_DIR="${TMP_ROOT}/AgentLink App"
HOME_A="${TMP_ROOT}/node A"
HOME_B="${TMP_ROOT}/node B"
REG_DIR="${TMP_ROOT}/registry"
FAKE_USER_HOME="${TMP_ROOT}/user home"
mkdir -p "${PKG}/bin/team" "${PKG}/scripts" "${PKG}/docs" "$HOME_A" "$HOME_B" "$REG_DIR" "$FAKE_USER_HOME"
cp "$BUILT_AGENTLINK" "${PKG}/bin/team/agentlink"
chmod 755 "${PKG}/bin/team/agentlink"
cp "${SCRIPT_DIR}/install-macos.sh" "${SCRIPT_DIR}/start-agentlink.sh" "${SCRIPT_DIR}/start-team-claude.sh" "${PKG}/scripts/"
cp "${REPO_ROOT}/使用手册.html" "${REPO_ROOT}/AI使用说明.md" "${PKG}/"
cp "${REPO_ROOT}/docs/macos-support.md" "${PKG}/docs/"

HOME="$FAKE_USER_HOME" AGENTLINK_HOME="$HOME_A" \
  bash "${PKG}/scripts/install-macos.sh" --dir "$INSTALL_DIR" --no-launchagent --no-path-link --allow-non-darwin

EXE="${INSTALL_DIR}/bin/team/agentlink"
test -x "$EXE"
test -x "${INSTALL_DIR}/scripts/start-team-claude.sh"

# 2. Start isolated loopback agentlink-registry.
REG_OUT="${TMP_ROOT}/reg.out"
REG_FIFO="${TMP_ROOT}/reg.stdin"
mkfifo "$REG_FIFO"
exec 9<>"$REG_FIFO"
"$BUILT_REGISTRY" --loopback --listen 127.0.0.1:0 --db "${REG_DIR}/registry.db" <&9 >"$REG_OUT" 2>&1 &
REG_PID=$!

REG_URL=""
for _ in $(seq 1 50); do
  if [[ -s "$REG_OUT" ]]; then
    REG_URL="$(head -n 1 "$REG_OUT" | tr -d '\r\n')"
    if [[ "$REG_URL" == http://127.0.0.1:* ]]; then
      break
    fi
  fi
  sleep 0.1
done
if [[ "$REG_URL" != http://127.0.0.1:* ]]; then
  echo "FAIL: agentlink-registry did not report loopback URL; output:" >&2
  cat "$REG_OUT" >&2 || true
  exit 1
fi
echo "E2E: registry running at ${REG_URL}"

# 3. Start two isolated team serve daemons (Node A and Node B) in loopback LAN mode.
AGENTLINK_HOME="$HOME_A" \
  AGENTLINK_LAN_LOOPBACK=1 \
  AGENTLINK_LAN_ADDR=127.0.0.1:0 \
  AGENTLINK_LAN_SYNC_INTERVAL_MS=200 \
  AGENTLINK_LAN_BACKUP_INTERVAL_MS=60000 \
  "$EXE" team serve >"${TMP_ROOT}/serveA.log" 2>&1 &
SERVE_A_PID=$!

AGENTLINK_HOME="$HOME_B" \
  AGENTLINK_LAN_LOOPBACK=1 \
  AGENTLINK_LAN_ADDR=127.0.0.1:0 \
  AGENTLINK_LAN_SYNC_INTERVAL_MS=200 \
  AGENTLINK_LAN_BACKUP_INTERVAL_MS=60000 \
  "$EXE" team serve >"${TMP_ROOT}/serveB.log" 2>&1 &
SERVE_B_PID=$!

wait_for_health() {
  local node_home="$1"
  local label="$2"
  local out=""
  for _ in $(seq 1 80); do
    out="$(AGENTLINK_HOME="$node_home" "$EXE" team health 2>/dev/null || true)"
    if [[ "$out" == *'"service_compatible":true'* ]]; then
      echo "E2E: ${label} healthy (service_compatible=true)"
      return 0
    fi
    sleep 0.1
  done
  echo "FAIL: ${label} did not become healthy; last output: ${out}" >&2
  return 1
}

wait_for_health "$HOME_A" "NodeA"
wait_for_health "$HOME_B" "NodeB"

# 4. Initialize team on Node A pointing to loopback registry, register Node B.
INIT_JSON="$(AGENTLINK_HOME="$HOME_A" "$EXE" team lan team-init --name "MacE2E" --directory "$REG_URL" --machine-name "MacNodeA")"
TEAM_CODE="$(printf '%s' "$INIT_JSON" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("ok"), d; tc=d.get("team_code",""); assert tc.startswith("agt1:"), d; print(tc)')"
echo "E2E: team-init issued agt1 code"

REG_B_JSON="$(printf '%s' "$TEAM_CODE" | AGENTLINK_HOME="$HOME_B" "$EXE" team lan register --code-stdin --name "MacNodeB")"
NODE_B_ID="$(printf '%s' "$REG_B_JSON" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("ok"), d; mid=d.get("machine_id",""); assert mid, d; print(mid)')"
echo "E2E: NodeB registered (machine_id=${NODE_B_ID:0:8}...)"

# Wait for Node A to discover Node B via registry.
FOUND_PEER=0
for _ in $(seq 1 50); do
  ST_A="$(AGENTLINK_HOME="$HOME_A" "$EXE" team lan status)"
  if printf '%s' "$ST_A" | python3 -c 'import json,sys; target=sys.argv[1]; d=json.load(sys.stdin); sys.exit(0 if any(m.get("machine_id")==target for m in (d.get("team_machines") or [])) else 1)' "$NODE_B_ID"; then
    FOUND_PEER=1
    break
  fi
  sleep 0.2
done
if [[ "$FOUND_PEER" -ne 1 ]]; then
  echo "FAIL: NodeA did not discover NodeB via registry" >&2
  cat "${TMP_ROOT}/serveA.log" >&2 || true
  cat "${TMP_ROOT}/serveB.log" >&2 || true
  exit 1
fi
echo "E2E: NodeA discovered NodeB via loopback registry"

# 5. Start dashboard --no-open on Node A and verify HTML + /snapshot.
DASH_OUT="${TMP_ROOT}/dash.out"
AGENTLINK_HOME="$HOME_A" "$EXE" team dashboard --no-open >"$DASH_OUT" 2>&1 &
DASH_PID=$!

DASH_URL=""
for _ in $(seq 1 50); do
  if [[ -s "$DASH_OUT" ]]; then
    DASH_URL="$(head -n 1 "$DASH_OUT" | tr -d '\r\n')"
    if [[ "$DASH_URL" == http://127.0.0.1:* ]]; then
      break
    fi
  fi
  sleep 0.1
done
if [[ "$DASH_URL" != http://127.0.0.1:* ]]; then
  echo "FAIL: dashboard did not print loopback URL; output:" >&2
  cat "$DASH_OUT" >&2 || true
  exit 1
fi

DASH_HTML="$(curl -fsS "$DASH_URL")"
if [[ "$DASH_HTML" != *"AgentLink"* ]]; then
  echo "FAIL: dashboard HTML missing AgentLink title/content" >&2
  exit 1
fi
SNAP_JSON="$(curl -fsS -H "X-AgentLink-Dashboard: 1" "${DASH_URL}snapshot")"
printf '%s' "$SNAP_JSON" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert "projects" in d, list(d.keys())'
echo "E2E: dashboard HTML & /snapshot verified"

# 6. Verify Node B unregister cleanly returns to standalone mode.
UNREG_JSON="$(AGENTLINK_HOME="$HOME_B" "$EXE" team lan unregister --force)"
printf '%s' "$UNREG_JSON" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d.get("ok"), d'
ST_B="$(AGENTLINK_HOME="$HOME_B" "$EXE" team lan status)"
printf '%s' "$ST_B" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert not d.get("registered"), d'
echo "E2E: NodeB unregistered cleanly"

# 7. Verify start-team-claude.sh --dry-run works with the installed binary.
WORK_DIR="${TMP_ROOT}/repo with spaces"
mkdir -p "$WORK_DIR"
HOME="$FAKE_USER_HOME" AGENTLINK_HOME="$HOME_A" \
  bash "${INSTALL_DIR}/scripts/start-team-claude.sh" \
  --exe "$EXE" \
  --directory "$WORK_DIR" \
  --session "33333333-3333-4333-8333-333333333333" \
  --dry-run >/dev/null
test -f "${HOME_A}/claude-sessions/33333333-3333-4333-8333-333333333333/mcp.json"
test -f "${HOME_A}/claude-sessions/33333333-3333-4333-8333-333333333333/settings.json"
echo "E2E: start-team-claude.sh --dry-run verified"

# Close registry FIFO fd cleanly before trap kills processes.
exec 9>&-
echo "macOS real-binary E2E smoke test PASSED."
