package main

import (
	"os"
	"strings"
	"testing"
)

func TestTeamDashboardClaudeTitleDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)

	const helper = "function sessionNameDisplay(m){const sessionName=String(m.session_name||'');const launchName=m.platform==='claude'&&m.name_source==='claude_launch'&&/^al-[0-9a-f]{12}$/i.test(sessionName)?sessionName:'';const missingClaudeTitle=m.platform==='claude'&&(!sessionName||m.name_source==='claude_launch'||/^al-[0-9a-f]{12}$/i.test(sessionName));"
	if !strings.Contains(source, helper) {
		t.Fatal("shared Claude title classifier is missing or its launch/title rules changed")
	}
	if got := strings.Count(source, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("sessionNameDisplay(m) appears %d times, want helper plus member row and detail", got)
	}
	for _, fragment := range []string{
		"'未取得 Claude 标题'",
		"'通信启动名'",
		"'请在原 Claude Code 会话核对自定义标题，再刷新看板。仍可按个人地址联系。'",
		"if(display.title){nativeSession.title=display.title",
		"if(display.title){native.append(nativeValue);if(display.source)",
		"display.missingClaudeTitle?'未取得 Claude 标题':'未取得原生会话名'",
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("dashboard display contract is missing %q", fragment)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard must keep rendering untrusted names as text, not HTML")
	}
	if !strings.Contains(source, "m.platform==='claude'&&m.name_source==='claude_launch'") || !strings.Contains(source, "m.platform==='claude'&&(!sessionName||m.name_source==='claude_launch'") {
		t.Fatal("Claude launch-name suppression must remain restricted to Claude members")
	}
}

func TestTeamDashboardWaitingMetricsDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		"m.awaiting_consumption",
		"m.oldest_awaiting_consumption_seconds",
		"m.oldest_awaiting_consumption_unknown",
		"m.oldest_unacked_seconds",
		"无样本显示横线",
		"旧库或缺少首次 ACK 时间时显示“未知”",
		"data-label=\"待处理\"] .pending-detail",
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("dashboard waiting metric display is missing %q", fragment)
		}
	}
}

func TestTeamDashboardCommunicationsDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		`<details class="communications" id="communications" data-section="communications">`,
		`data-comm-direction`, `data-communications-table`,
		`codex_to_codex:'Codex → Codex'`, `claude_to_claude:'Claude Code → Claude Code'`,
		`codex_to_claude:'Codex → Claude Code'`, `claude_to_codex:'Claude Code → Codex'`,
		`stats?.available`, `近 24 小时无样本。`,
		`ACK 表示收件`, `openDirections`, `scope='col'`,
		`mail_project_created 索引`, `@media(max-width:560px){.communications`,
		`section.open=sameProject?expanded:false`,
		`mature_ack_samples`, `timely_acks`, `timely_ack_rate`, `duplicate_acks_available`, `stats.sent`,
		`近 24 小时共发出`, `满 5 分钟消息为分母`, `旧库缺列时保留其他统计`, `直接消费和迟到 ACK 不计及时确认`,
		`重复 ACK 从启用后统计`,
		`min-width:1260px`,
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("communications dashboard is missing %q", fragment)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("communications rows must use textContent rendering")
	}
}

func TestTeamDashboardClaudeChannelNoticeDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		"function claudeChannelNotice(m){",
		"registration(m)!=='READY'||m.platform!=='claude'||m.handoff",
		"snapshotUnavailable()||state.snapshot?.presence_ok!==true",
		"通道信息暂不可用",
		"code==='STALE'",
		"(code==='ACTIVE'||code==='UNKNOWN')&&evidenceAge(m.last_channel)>60",
		"if(channelAge<=7200)return 'STALE'",
		"未见近期信号",
		"notice.kind==='stale'||notice.kind==='missing'",
		"跨平台排队超时 ${safeCount(m.stalled)} 条",
		"channelStatusUnavailable?'unknown':meta[2]",
		"刷新失败或通道状态查询不可用，无法判断当前通道状态。",
		"notice?.kind==='unavailable'&&(snapshotUnavailable()||code==='CHANNEL'||code==='STALE')",
		"if(queueTimeout)cell.append(el('span','evidence-line channel-alert',queueTimeout))",
		"if(channelNotice?.text&&!channelStatusUnavailable)",
		"el('div','channel-notice channel-'+channelNotice.kind",
		"el('div','detail-channel-alert')",
		"先在菜单 7 选恢复、项目和原会话，再按提示保存工作并退出原终端",
		"不要重复开会话、退组或重发。",
		"服务刚重启或最近两小时未收到通道信号时也会如此，不能据此判定离线。",
		"white-space:normal;overflow-wrap:anywhere",
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("Claude channel notice display contract is missing %q", fragment)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("Claude channel notices must keep rendering text through textContent")
	}
}

func TestTeamDashboardR66FreshnessContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		`const requestId=++state.requestId,controller=new AbortController()`,
		`deadline=setTimeout(()=>{`, `controller.abort();`, `10000);`,
		`Promise.race([request,timeout])`,
		`if(requestId===state.requestId)`,
		`age>120?'stale':'fresh'`,
		`server-wall>5`,
		`state.clockRecoverySuccesses<2`,
		`Math.max(wallElapsed,monoElapsed)`, `ageAtReceive+snapshotElapsed()`,
		`state.snapshotMark.serverTime+state.snapshotMark.ageAtReceive+snapshotElapsed()-at`,
		`state.clockRecoverySuccesses=0`, `state.clockSuspect)state.clockRecoverySuccesses=0`,
		`freshness==='fresh'`, `freshness!=='fresh'`,
		`serviceOK=!!snap&&hasProjects&&snap.service_ok&&!state.error&&freshness==='fresh'`,
		`watchOK=!!snap&&hasProjects&&snap.watch_ok&&!state.error&&freshness==='fresh'`,
		`button.disabled=snapshotUnavailable()`,
		`未见近期信号`,
		`快照过期；列表中的统计仅供历史参考，请刷新后再判断。`,
		`采样时间待核实`,
		`state.freshness==='stale'?'快照过期'`,
		`state.freshness!=='fresh'?'时间待核实'`,
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("R6.6 freshness contract is missing %q", fragment)
		}
	}
}

func TestTeamDashboardR66MemberAnomalyAndDetectionContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		`Array.isArray(m?.anomalies)`,
		`a.recent`, `a.historical`, `a.undated`, `a.oldest_seconds`,
		`QUEUED:'排队超时'`, `CLAIMED:'已领取未确认'`, `ATTEMPTED:'已尝试未确认'`,
		`p.anomaly_detail_limited`,
		`异常明细超过展示上限；仅显示成员汇总`,
		`function detectionEligible(p,m)`,
		`state.snapshot?.service_ok`,
		`function detectionPair(p,target)`,
		`function createDetectionRound(p,pair)`,
		`requestId`, `replyId`, `expires:at+900`,
		`function detectionSameMachine(from,to)`,
		`function detectionRouteKind(from,to)`,
		`function detectionPrompt(round)`,
		`const samePlatform=!!round.sameMachine&&round.fromPlatform===round.toPlatform;`, `同机同 Agent 会话一律直接使用本平台原生通知方式，不走 agentlink team send`, `同机同 Agent 直达核对客户端原生通知调用`,
		`roster_version=${round.version}`, `expiresMono:monoNow()+900`, `function roundExpired(round)`,
		`d1Rounds:new Map()`, `state.d1Rounds.get(key)||null`, `state.d1Rounds.set(key,current)`, `state.d1Rounds.delete(key)`,
		`本机工作记录检查规则：发送前先查本地工作记录`, `禁止拿 request_id 或 planned_reply_request_id 运行 team status`,
		`仅核验对方原生工具与目标地址可用`, `不得改走 AgentLink`, `仅因 PONG 发送结果 UNKNOWN 或截止后到达，不自动否定真实收件`,
		`同机同 Agent 接收方回复 PONG 同样直接使用本平台原生通知方式`, `只有当前时间不晚于 expires_at=${round.expires} 且结果明确时才允许新增回复`,
		`真实收到但已过期的 PING 不得发 PONG`, `有效 acked_at 为证`, `消费状态单独记录，不作为实收判定条件`,
		`function renderDetection(p,m)`,
		`member-detect`, `检测通讯`, `新建检测轮次`, `复制双向检测提示`,
		`navigator.clipboard?.writeText`, `接收方固定指令`, `disposition=first`,
		`planned_reply_request_id=${round.replyId}`, `--ref <实际原消息 UUID>`,
		`REPLAY，停止，不调用原生工具`, `sender=@${round.to}、recipient=@${round.from}、roster_version=${round.version}`,
		`expires_at=${round.expires}`, `team ack --id <PONG UUID>`, `终判前再次运行 team whoami 和 team members`,
		`实际 UUID 分别运行 team status --id，记录 state 和 acked_at`, `const routeEvidence=samePlatform?`, `center 和 agy_sidecar 核对 QUEUED`, `正常 Claude Channel 按通知编号读件`, `人工补查`,
		`--id ${round.replyId} --ref <实际原消息 UUID>`, `--id 使用 request_id`,
		`已复制，请粘贴到 ${displayName(pair.from)}`, `提示已选中；请手动复制`,
		`复制核对提示`,
		`近 60 秒有轮询`,
		`state.d1Round=null;state.d1StartAlias=''`,
		`本看板不代发`,
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("R6.6 anomaly or D1 contract is missing %q", fragment)
		}
	}
	if strings.Contains(source, `navigator.clipboard.writeText('/snapshot')`) {
		t.Fatal("D1 must only copy a prompt, never send a dashboard request as a message")
	}
	if strings.Contains(source, `不补 team result`) || strings.Contains(source, `不调用 send_message_to_thread`) {
		t.Fatal("Codex queue detection must allow CLI-directed result repair without naming a private thread tool")
	}
}

func TestTeamDashboardR66MemberEvidenceContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		`function receiptSummary(m)`, `当前收件未验证`, `function receiptStageLabel(stage)`, `UNKNOWN')return '待核清'`,
		`function pollingText(m)`, `if(m.platform!=='claude')return '不提供此信号'`, `近 60 秒有轮询`, `未见近期信号`,
		`function renderEvidenceCell(m,channelNotice,queueTimeout,code,meta,channelStatusUnavailable)`,
		`活动：${activity}`, `轮询：${pollingText(m).replace(/^轮询：/,'')}`, `state.error||state.freshness==='stale'?'快照过期，列表仅供历史参考'`,
		`function activityText(ts){const t=Number(ts)||0;if(!t)return ['暂无近期活动',false]`,
		`min-width:165px`, `会话状态 / 收件证据`, `evidence-cell`,
		`receiptSummary(member)}:${activityText(latestActivityTimestamp(member))[0]}:${pollingText(member)}`,
		`function latestActivityTimestamp(m){return Math.max(Number(m.last_contact)||0,Number(m.last_activity)||0)}`,
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("R6.6 member evidence contract is missing %q", fragment)
		}
	}
}

func TestDashboardOldMessageCheckKeepsQueuedInspectionNarrow(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{"function oldMessageCheckPrompt(p,m)", `const claudeReady=m.platform==='claude'&&registration(m)==='READY'&&!m.handoff`, "const queuedCheck=claudeReady?", "仅本人已主动领取且核实方式为 agy_pull 的 ATTEMPTED 件", "不得直接读取 QUEUED", "center/QUEUED", "正文可取", "READY 的原收件 Claude 会话", "Claude Channel 已确认离线", "用户明确授权单件补查", "team inbox --id <原消息 UUID> 读取本人原文", "核对发件人、项目、授权和已保存处理记录", "再运行 team status --id <原消息 UUID> 复查", "仍为 QUEUED 且没有处理过", "仅 disposition=first", "不算 Channel 通知成功", "此例外不适用 AGY、CLAIMED、ATTEMPTED"} {
		if !strings.Contains(source, fragment) {
			t.Errorf("old-message recovery prompt omitted %q", fragment)
		}
	}
	if strings.Contains(source, "QUEUED 时运行 team inbox --id") || strings.Contains(source, "发件人会话执行人工补查") {
		t.Fatal("old-message recovery prompt broadened inspection or directed the sender to receive")
	}
	bodyRead := strings.Index(source, "team inbox --id <原消息 UUID> 读取本人原文")
	statusRecheck := strings.Index(source, "再运行 team status --id <原消息 UUID> 复查")
	ack := strings.Index(source, "仍为 QUEUED 且没有处理过时才 ACK")
	if bodyRead < 0 || statusRecheck <= bodyRead || ack <= statusRecheck {
		t.Fatalf("authorized center/QUEUED recovery order must be inbox, status recheck, then ACK (indexes %d, %d, %d)", bodyRead, statusRecheck, ack)
	}
}

func TestDashboardDesktopPromptsIncludeNativeAndCrossAgentRule(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	const rule = "同机同 Agent 会话一律用原生通知，跨 Agent 才用 AgentLink。"

	joinStart := strings.Index(source, "function desktopJoinPrompt(p,groupId=''){")
	resumeStart := strings.Index(source, "function desktopResumePrompt(p,m){")
	resumeEnd := strings.Index(source, "async function copyPromptWithFallback(")
	if joinStart < 0 || resumeStart <= joinStart || resumeEnd <= resumeStart {
		t.Fatalf("could not locate desktop prompt functions (join=%d resume=%d end=%d)", joinStart, resumeStart, resumeEnd)
	}
	joinBody := source[joinStart:resumeStart]
	resumeBody := source[resumeStart:resumeEnd]

	if got := strings.Count(joinBody, rule); got != 1 {
		t.Errorf("desktopJoinPrompt expected 1 occurrence of routing rule, got %d", got)
	}
	if got := strings.Count(resumeBody, rule); got != 2 {
		t.Errorf("desktopResumePrompt expected 2 occurrences of routing rule (Antigravity + Codex), got %d", got)
	}
	for _, forbidden := range []string{"& '${exe}'", "dashboardExePath()"} {
		if strings.Contains(joinBody, forbidden) || strings.Contains(resumeBody, forbidden) {
			t.Errorf("desktop prompts must not embed local executable via %q", forbidden)
		}
	}
	if !strings.Contains(source, "function localExeLockShort()") || !strings.Contains(source, "return desktopJoinPrompt(p,groupId);") {
		t.Errorf("dashboard.html missing localExeLockShort() or direct desktopJoinPrompt(p,groupId) delegation")
	}
	if !strings.Contains(source, "注意：此操作必须经 Windows 本机授权弹窗人工确认后才会生效") {
		t.Errorf("dashboard.html missing Windows native confirmation requirement for set-main")
	}
}

func TestDashboardStaleAckConsumePrompt(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		"function staleAckConsumePrompt(p,m)",
		"team recover",
		"team consume --id <原消息 UUID>",
		"复制核对并消费旧件提示",
		"Number(m.awaiting_consumption)>0",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
}

func TestDashboardDisconnectAndAGYQueueDiagnostics(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		"['IDLE','本轮空闲','channel']",
		"看板已断开（共 ",
		"状态未知（共 ",
		"近15分活动",
		"仅看板本地进程已退出或连接中断，不影响底层服务与现役会话；请在启动器菜单 9 重新打开看板；看板不会自动启动服务。",
		"function agyQueueDiagnostic(m)",
		"Antigravity 排队诊断：未见共享 Sidecar 近 60 秒轮询",
		"Antigravity 排队诊断：存在未核清 UNKNOWN 旧件",
		"Antigravity 排队诊断：服务端尚未收到该会话空闲信号",
		"addBtn.disabled=unavailable",
		"batchBtn.disabled=unavailable",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
}

func TestTeamDashboardClaudeUnackedAlertDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		"function claudeUnackedAlert(m,code){",
		"state.snapshot?.service_ok!==true||state.snapshot?.presence_ok!==true",
		"m.recent_ack_timeouts",
		"通道在线但 24h 内签收超时",
		"通道在线但持续未签收",
		"可能等待终端权限确认，或误将 agentlink Channel 通知当作外部命令拒收",
		"请到原 Claude 终端核对，勿重发。",
		"const unackedAlert=claudeUnackedAlert(m,code);",
		"claudeUnackedAlert(member,sessionCode(member))?1:0}:${Number(member.recent_ack_timeouts)||0}",
		"function renderEvidenceCell(m,channelNotice,queueTimeout,code,meta,channelStatusUnavailable)",
		"receiptSummary(member)}:${activityText(latestActivityTimestamp(member))[0]}:${pollingText(member)}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
}

func TestTeamDashboardTasksFoldDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		`<details class="tasks-fold" id="tasks-fold" data-section="tasks">`,
		`id="task-state-filter"`,
		`id="task-owner-filter"`,
		`function renderTasks(p){`,
		`tasksOpenByProject`,
		`m.task_tracker`,
		`已离组`,
		`等待前置：`,
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
}

func TestTeamDashboardSmoothOptimizationContracts(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		`function memberUnknownBreakdown(m){`,
		`function initTaskLedgerPrompt(p){`,
		`复制初始化任务账本提示`,
		`p.unknown_historical`,
		`p.unknown_active`,
		`近 24 小时活跃待核对`,
		`超过 24 小时历史 UNKNOWN 旧件`,
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
	if got := strings.Count(source, "sessionNameDisplay(m)"); got != 3 {
		t.Fatalf("sessionNameDisplay(m) count = %d, want 3", got)
	}
}

func TestDashboardBatchConsumeAndHistoricalCloseoutContracts(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	start := strings.Index(source, "function staleAckConsumePrompt(p,m){")
	end := strings.Index(source, "function historicalUnknownCloseoutPrompt(p,m,histCount){")
	if start < 0 || end <= start {
		t.Fatalf("could not locate staleAckConsumePrompt (start=%d end=%d)", start, end)
	}
	staleBody := source[start:end]
	if strings.Contains(staleBody, "--state ACKED") {
		t.Fatal("staleAckConsumePrompt must not use unsupported --state ACKED filter")
	}
	for _, want := range []string{
		"team consume --ids",
		"mcp__agentlink__consume(ids=",
		"function historicalUnknownCloseoutPrompt(p,m,histCount)",
		"team close-unknown --id",
		"复制历史旧件结案提示",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
}

func TestDashboardDetectionMachineOwnershipContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		"function detectionSameMachine(from,to)",
		"function detectionRouteKind(from,to)",
		"sameMachine:detectionSameMachine(pair.from,pair.to)",
		"const samePlatform=!!round.sameMachine&&round.fromPlatform===round.toPlatform;",
		"预计跨机消息中心",
		"预计跨平台消息中心",
		"预计经 Antigravity Sidecar",
		"预计原生通讯",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
	// Verify native prompt branch does not demand AgentLink ACK/UUID/Sidecar.
	start := strings.Index(source, "function detectionPrompt(round){")
	end := strings.Index(source, "function oldMessageCheckPrompt(p,m){")
	if start < 0 || end <= start {
		t.Fatalf("could not locate detectionPrompt (start=%d end=%d)", start, end)
	}
	body := source[start:end]
	if !strings.Contains(body, "同机原生直达不走 AgentLink 队列，不会产生 AgentLink 消息 UUID") {
		t.Error("detectionPrompt native branch missing clear no-UUID rule")
	}
	if !strings.Contains(body, "仅未过期且本地去重确认首次收到该 test_code 时才可回复唯一一条 PONG") {
		t.Error("detectionPrompt native receiver branch missing local test_code dedupe rule")
	}
	if !strings.Contains(body, "samePlatform?`终判前再次运行 team whoami 和 team members") {
		t.Error("detectionPrompt final verdict missing native branch")
	}
}
