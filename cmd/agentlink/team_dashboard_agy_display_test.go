package main

import (
	"os"
	"strings"
	"testing"
)

func TestTeamDashboardAntigravityDisplayAndRefreshContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, fragment := range []string{
		`agy:"Antigravity 客户端标题"`,
		`agy_manual:"用户手工对照名"`,
		`agy_role:"Antigravity 职责摘要 · 仅供识别"`,
		`职责摘要仅供识别；请按个人地址联系，不要按摘要寻址。`,
		`等待空闲推送。获授权的原收件会话可执行一次 team pull，按返回编号取件，请勿重发。`,
		`Number(m.queued)>0`, `registration(m)==='READY'`, `!m.handoff`, `!isObserved(m)`,
		`已隐藏 ${hiddenCount} 个，切换“全部”恢复显示`,
		`启动器菜单 9 重新打开看板；看板不会自动启动服务。`,
		`if(state.loading){refreshPending=true;return}`, `refreshPending=false`,
		`if(refreshPending&&!document.hidden){refreshPending=false;queueMicrotask(()=>refresh())}`,
		`try{await refresh()}finally{scheduleRefresh()}`,
		`document.hidden?60000:15000`, `},10000);`,
		`if(!document.hidden){scheduleRefresh();scheduleDisplayUpdate();refresh();render()}`,
		`if(!document.hidden){scheduleRefresh();refresh()}render()`,
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("Antigravity dashboard contract is missing %q", fragment)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard must keep rendering session names and summaries as text")
	}
}
