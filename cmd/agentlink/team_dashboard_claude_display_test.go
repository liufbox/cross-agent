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
		"state.error||state.snapshot?.presence_ok!==true",
		"通道信息暂不可用",
		"code==='STALE'",
		"(code==='ACTIVE'||code==='UNKNOWN')&&!(Number(m.last_channel)>0)",
		"未见通道信号",
		"notice.kind==='stale'||notice.kind==='missing'",
		"跨平台排队超时 ${safeCount(m.stalled)} 条",
		"channelStatusUnavailable?'unknown':meta[2]",
		"刷新失败或通道状态查询不可用，无法判断当前通道状态。",
		"notice?.kind==='unavailable'&&(state.error||code==='CHANNEL'||code==='STALE')",
		"if(queueTimeout)sessionCell.append(el('span','channel-notice channel-alert',queueTimeout))",
		"if(channelNotice?.text&&!channelStatusUnavailable)",
		"el('span','channel-notice channel-'+channelNotice.kind",
		"el('div','detail-channel-alert')",
		"保存工作并退出原终端，再通过菜单 7 输入原工作目录和原会话 UUID",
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
