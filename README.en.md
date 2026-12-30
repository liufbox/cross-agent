English | [简体中文](README.md)

# Cross Agent (AgentLink Team)

AgentLink Team lets multiple native **Codex desktop threads**, **Claude Code terminals**, and **Antigravity desktop sessions** collaborate inside the same project on Windows x64 — complete with role directories, a lightweight task ledger, a local project dashboard, and optional office-LAN multi-machine coordination. It runs **100% locally with zero outbound network traffic by default**.

## Problems It Solves

- **No more manual copy-paste relaying**: Sessions across different AI platforms send messages, assign tasks, hand off deliverables, and sync spec changes directly instead of relying on you as the middleman.
- **No more overlapping work or self-approval**: A lightweight task ledger tracks owners, upstream dependencies, status, and independent reviewers (enforcing no self-verification), backed by a live local dashboard.
- **No more sluggish mega-sessions or lost context after crashes**: Trigger one-click **Lean Session Rotation** when session logs grow large (passing only a ≤ 8 KiB brief and unsettled tasks to a fresh session), or **Copy Takeover** to resume work across agents after an outage or rate limit.
- **No more complex multi-PC networking**: Pure local mode opens zero ports. When cross-machine collaboration is needed, the host PC generates an `agl1:` project invite code and participant PCs join with **0 inbound ports and 0 firewall prompts**.

## Typical Use Cases

| Use Case | How Sessions Coordinate | Value |
| --- | --- | --- |
| Single-machine multi-agent division | Codex lead splits work + Codex implements backend + Claude Code runs independent QA + Antigravity handles frontend | Clear ownership, direct messaging, no cross-project mix-ups |
| Tier-2 grouping for larger projects | Create module groups (e.g., Backend / QA) where group leads manage group tasks and reporting | Clean tree view; the main controller stays focused on milestones |
| Lean rotation / fault takeover | Rotate bloated sessions cleanly; copy a takeover prompt to any new session after a crash or blocked response | Fast sessions without losing open tasks or work state |
| Optional office-LAN collaboration | Host PC A shares a project via `agl1:` invite code; PC B attaches and shares the same roster, ledger, and dashboard | 0 inbound ports on participants; offline outbox queues and replays safely |

## UI Previews (Sanitized Demo Data)

![AgentLink Project Dashboard overview in tier-2 tree view](docs/images/01-dashboard-overview.png)
*Dashboard overview: switch projects and role badges on the left, inspect controllers, tier-2 groups, machine badges, online evidence, and log-size rotation hints in the center.*

![AgentLink lightweight task ledger with independent review](docs/images/02-tasks-and-detail.png)
*Task ledger: tracks upstream dependencies (`waiting_deps`), owners, and independent reviewers with no self-verification enforced.*

![Cross-machine collaboration 3-tab modal](docs/images/03-lan-modal-share.png)
*Cross-machine modal: split into 3 clear tabs (**Invite Others / Current Project**, **Join Another Project**, **This Machine & Server**), displaying access permission separately from 2-minute idle-heartbeat online status.*

## 3-Step Quick Start

1. **Install once (no Go required)**: Download `AgentLink-Team-<version>-windows-x64.zip` from [GitHub Releases](https://github.com/liufbox/cross-agent/releases/latest) or [Gitee Releases](https://gitee.com/liufbox/cross-agent/releases), extract the full archive to a fixed local folder, and double-click **`一键安装.cmd`** (no admin privileges needed; configures Start Menu, desktop dashboard shortcut, and user `PATH`).
2. **Create and join**: Open the AgentLink launcher menu — send menu **`1`** prompt once to your controller session to create a project, then paste the same menu **`2`** prompt once into each Codex, Claude Code, or Antigravity session you want to add.
3. **Collaborate on the dashboard**: Use menu **`9`** (or the desktop **AgentLink 项目看板** shortcut) to view live session status, task ledger, alerts, and optional LAN controls.

> Authoritative Chinese user manual (with illustrated guide & printable PDF layout): [使用手册.html](使用手册.html). Guide for AI-assisted installation/upgrades: [AI使用说明.md](AI使用说明.md).

## Message Routing

| Sender → Receiver | Transport Path |
| --- | --- |
| Codex → Codex (same machine) | Native tool direct (`send_message_to_thread`); not relayed through `agentlink team send` |
| Claude Code → Claude Code (same machine) | Native tool direct (`ListAgents` / `SendMessage`); not relayed through `agentlink team send` |
| Antigravity → Antigravity (same machine) | Native tool direct (`send_message`); not relayed through `agentlink team send` |
| Cross-platform or cross-machine | Persisted in local SQLite queue (`center` / `agy_sidecar`) and delivered via target native entry |

## Core Capabilities

- **Controller Epochs & Task Ledger ([R6.7](docs/r6.7-master-tasks.md))**: Monotonic `main_epoch`, human-confirmed `team main` handoff with Windows modal confirmation, `master_hint` anti-amnesia anchor for active controllers, lightweight `team task` ledger with dynamic dependency readiness, task-tracker delegation, and enforced independent acceptance (`--task` links messages without implicitly mutating task state).
- **Tier-2 Control Groups & Lean Rotation ([R6.8](docs/r6.8-two-tier-control.md))**: Dynamic groups, `@group:<id>` addressing, strict `two_tier` routing with `--bypass-tier` escape hatch, dashboard 3-view switcher (**Tree** / **By Machine** / **By Agent**), proactive log-size warnings, `handoff-brief` + atomic `session-rotate` preserving human display names (skipping huge legacy logs), plus 6 narrow Claude Code MCP tools (`inbox`, `inbox_batch`, `recover_list`, `ack`, `ack_batch`, `consume`).
- **Cross-Agent Protocol & Reliability ([docs/protocol.md](docs/protocol.md) / [Skill](skills/agentlink-team-protocol/SKILL.md))**: Unified single-line `pointer_v1` notifications across Codex, Claude Code, and Antigravity (with `structured_v1` compatibility), `RESPONSE_BLOCKED` / crash / exit / quota anomaly classification, `team checkpoint` state preservation, single-message and cross-agent whole-session `team takeover`, and audit logging (`mail-audit.jsonl`).
- **De-localized Prompts & Health Diagnostics**: Forwardable prompts read `%APPDATA%\AgentLink\team\runtime-exe.json` (or `$AGENTLINK_HOME\runtime-exe.json`) to lock the trusted local executable instead of hardcoding sender paths or PowerShell syntax; `team health` reports `executable`, `service_executable`, `executable_match` (`EXECUTABLE_MISMATCH` on multi-directory conflicts), `CLAUDE_CHANNEL_SUSPECT`, and optional `codex_storage` tips.
- **Static Platform Registry ([R7.1](docs/r7.1-platform-extensibility-spec.md))**: Phases 1–2 shipped with `internal/team/platform.go` (`PlatformSpec`), fixing `lan_outbox` AGY replay routing, dashboard detection machine-ownership checks, direction-bucket extensibility, and `fail-closed` takeover guards.
- **Optional Office-LAN Collaboration ([R7](docs/r7-unified-spec.md))**: Pure local mode by default with auto-switching single-machine vs. cluster UI. Uses a unified directory server as a pure address book (optional `directory_url`) plus host-issued `agl1:` project invite codes (long-lived, rotatable, revocable; legacy `agt1:` team codes and allowlists removed). Participants open **0 inbound ports**, use mTLS 1.3 with `lan_outbox` offline staging (`STAGED_OFFLINE` + idempotent replay), 2-minute idle heartbeat with separated permission/online columns, optional 0-port Pull standby backups, and 1-step online Pull migration.

## Building & Packaging from Source

Requires Windows x64 and Go 1.24+ (no CGO needed). Build into a standalone output path when an older service is already running:

```powershell
go build -trimpath -o bin/candidate/agentlink.exe ./cmd/agentlink
$exe = (Resolve-Path ./bin/candidate/agentlink.exe).Path
./scripts/Build-Portable.ps1 -Exe $exe -OutputPath ./bin/AgentLink-Team-windows-x64.zip
```

To build a clean public Release ZIP and `.sha256` checksum file (with no internal registry URL or team secrets):

```powershell
./scripts/Build-Release.ps1 -Version v0.7.1 -OutputDir ./dist
```

Pushing any `v*` tag to GitHub triggers [`.github/workflows/release.yml`](.github/workflows/release.yml) on `windows-latest`, running Go unit tests, all 4 Windows PowerShell 5.1 regression scripts, portable packaging, and GitHub Release publishing (plus optional Gitee release sync when the `GITEE_TOKEN` repository secret is configured).

## Verification Scope & Known Boundaries

- **Verified**: Windows x64 Go unit tests, 2-process 9-route LAN simulations, all 4 Windows PowerShell 5.1 regression scripts (including end-to-end extracted ZIP installation), and GitHub Actions `windows-latest` release pipeline verification.
- **Examples & Reports**: [Stockflow example](examples/stockflow/README.md), [DepotFlow 7-session example](examples/depotflow/README.md), [team report](docs/team-report.md), [Claude Code acceptance](docs/claude-code-acceptance.md), [session acceptance](docs/session-acceptance.md), [role acceptance](docs/role-acceptance.md).
- **Pending Field Verification / Out of Scope**: Real two-PC physical office LAN testing, live firewall checks, production registry server upgrade deployment, Antigravity formal end-to-end messaging acceptance (currently isolated test sessions only; CLI/IDE receiving is unsupported), cross-user private session handoff, and automatic migration of legacy probe projects.

## Branch Conventions & License

- **Branch & Worktree Workflow**: All features, fixes, and controlled changes are developed in isolated branches and `git worktree`s based on `master`; unverified branches must not be merged into `master`. See [AGENTS.md](AGENTS.md) (shared with Claude Code via [CLAUDE.md](CLAUDE.md)).
- **`master`**: Active integration branch, fast-forward pushed to both `origin` (Gitee) and `github` (GitHub).
- **`release`**: Stable release branch, updated only on explicit confirmation.
- **License**: See [LICENSE](LICENSE).
