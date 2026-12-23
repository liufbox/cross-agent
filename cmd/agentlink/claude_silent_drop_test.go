package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
	_ "modernc.org/sqlite"
)

func setupClaudeSilentDropFixture(t *testing.T) (string, *team.Store, *teamDispatch, string, string, string) {
	t.Helper()
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	claudeNative := "11111111-2222-4333-8444-555555555501"
	codexNative := "11111111-2222-4333-8444-555555555502"
	cRes, err := store.Do(team.Request{Op: "create", Project: "proj", Platform: "claude", Native: claudeNative, Secret: "sec-c", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "claude", Native: claudeNative, Secret: "sec-c", Challenge: cRes.Challenge}); err != nil {
		t.Fatal(err)
	}
	sRes, err := store.Do(team.Request{Op: "join", Project: cRes.Project, Platform: "codex", Native: codexNative, Secret: "sec-s", Alias: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: codexNative, Secret: "sec-s", Challenge: sRes.Challenge}); err != nil {
		t.Fatal(err)
	}
	d := newTeamDispatch(home, store)
	return home, store, d, cRes.Project, claudeNative, codexNative
}

func sendToPM(t *testing.T, d *teamDispatch, codexNative, suffix string) string {
	t.Helper()
	out, err := d.handle(context.Background(), team.Request{
		Op: "send", Platform: "codex", Native: codexNative, Secret: "sec-s",
		Target: "@pm", ID: fmt.Sprintf("%d-sd-%s", time.Now().Unix(), suffix),
		Route: "center", MsgType: "task", Text: "payload " + suffix,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.ID
}

func TestTeamDispatchClaudeInFlightCapAndWakeOnAck(t *testing.T) {
	_, _, d, project, claudeNative, codexNative := setupClaudeSilentDropFixture(t)
	now := time.Now()
	d.now = func() time.Time { return now }

	m1 := sendToPM(t, d, codexNative, "1")
	m2 := sendToPM(t, d, codexNative, "2")
	m3 := sendToPM(t, d, codexNative, "3")
	_ = sendToPM(t, d, codexNative, "4")

	waitReq := team.Request{Op: "wait", Platform: "claude", Native: claudeNative, Secret: "sec-c", ChannelVersion: teamChannelVersion}
	r1, err := d.handle(context.Background(), waitReq)
	if err != nil || r1.ID != m1 {
		t.Fatalf("expected m1 claimed, got %+v err=%v", r1, err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "result", Project: project, Platform: "claude", Native: claudeNative, Secret: "sec-c", ID: m1, State: "ATTEMPTED"}); err != nil {
		t.Fatal(err)
	}
	r2, err := d.handle(context.Background(), waitReq)
	if err != nil || r2.ID != m2 {
		t.Fatalf("expected m2 claimed, got %+v err=%v", r2, err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "result", Project: project, Platform: "claude", Native: claudeNative, Secret: "sec-c", ID: m2, State: "ATTEMPTED"}); err != nil {
		t.Fatal(err)
	}

	// Third wait must NOT claim m3 while 2 are in flight.
	ctxShort, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	if r3, err := d.handle(ctxShort, waitReq); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected wait blocked by in-flight cap, got %+v err=%v", r3, err)
	}

	// ACK m1 frees a slot -> m3 is claimed immediately.
	if _, err := d.handle(context.Background(), team.Request{Op: "ack", Project: project, Platform: "claude", Native: claudeNative, Secret: "sec-c", ID: m1}); err != nil {
		t.Fatal(err)
	}
	ctxNext, cancelNext := context.WithTimeout(context.Background(), time.Second)
	defer cancelNext()
	r3, err := d.handle(ctxNext, waitReq)
	if err != nil || r3.ID != m3 {
		t.Fatalf("expected m3 claimed after ACK m1, got %+v err=%v", r3, err)
	}
}

func TestTeamDispatchClaudeSilentDropCircuitBreakerAndAutoHeal(t *testing.T) {
	home, _, d, project, claudeNative, codexNative := setupClaudeSilentDropFixture(t)
	now := time.Now()
	d.now = func() time.Time { return now }

	m1 := sendToPM(t, d, codexNative, "cb1")
	m2 := sendToPM(t, d, codexNative, "cb2")
	m3 := sendToPM(t, d, codexNative, "cb3")
	m4 := sendToPM(t, d, codexNative, "cb4")

	rawDB, err := sql.Open("sqlite", filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()

	// Expire m1 and m2 as ACK_TIMEOUT 120s ago (past 60s unknown-reminder grace).
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id IN (?,?)`, now.Unix()-120, m1, m2); err != nil {
		t.Fatal(err)
	}

	waitReq := team.Request{Op: "wait", Platform: "claude", Native: claudeNative, Secret: "sec-c", ChannelVersion: teamChannelVersion, ChannelInstance: "inst-1"}
	// First wait trips breaker; bounded UNKNOWN_REMINDER may still fire once without claiming m3.
	rRem, err := d.handle(context.Background(), waitReq)
	if err != nil || len(rRem.Messages) != 0 || rRem.UnknownCount != 2 {
		t.Fatalf("expected breaker + bounded unknown reminder, got %+v err=%v", rRem, err)
	}

	// Verify presence marks channel_suspect=true.
	pres, err := d.dashboardPresence()
	if err != nil {
		t.Fatal(err)
	}
	foundSuspect := false
	for _, p := range pres.Presence {
		if p.Alias == "pm" && p.ChannelSuspect && p.ChannelSuspectCount == 2 && p.ChannelVersion == teamChannelVersion {
			foundSuspect = true
		}
	}
	if !foundSuspect {
		t.Fatalf("expected pm channel_suspect=true in presence, got %+v", pres.Presence)
	}

	// Outbound CLI / ordinary contact (recover, whoami, send, recordContact) MUST NOT clear ChannelSuspect!
	now = now.Add(5 * time.Second)
	for _, req := range []team.Request{
		{Op: "recover", Project: project, Platform: "claude", Native: claudeNative, Secret: "sec-c", State: "UNKNOWN"},
		{Op: "whoami", Platform: "claude", Native: claudeNative, Secret: "sec-c"},
		{Op: "send", Platform: "claude", Native: claudeNative, Secret: "sec-c", Target: "@dev", ID: fmt.Sprintf("%d-out-cb", now.Unix()), Route: "center", MsgType: "update", Text: "outbound still works"},
	} {
		if _, err := d.handle(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	ctxShort, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	if rHold, err := d.handle(ctxShort, waitReq); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected outbound CLI NOT to clear circuit breaker, got %+v err=%v", rHold, err)
	}
	var m3State string
	if err := rawDB.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, m3).Scan(&m3State); err != nil || m3State != "QUEUED" {
		t.Fatalf("m3 must remain QUEUED after outbound CLI contact, got state=%q err=%v", m3State, err)
	}

	// A real inbound ACK on m1 DOES heal the breaker immediately and delivers m3!
	now = now.Add(5 * time.Second)
	if _, err := d.handle(context.Background(), team.Request{Op: "ack", Project: project, Platform: "claude", Native: claudeNative, Secret: "sec-c", ID: m1}); err != nil {
		t.Fatal(err)
	}
	r3, err := d.handle(context.Background(), waitReq)
	if err != nil || r3.ID != m3 {
		t.Fatalf("expected m3 claimed after inbound ACK heal, got %+v err=%v", r3, err)
	}

	// Re-trip breaker via 2 new ACK_TIMEOUTs, then verify a NEW ChannelInstance heals cleanly.
	now = now.Add(5 * time.Second)
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id IN (?,?)`, now.Unix()-1, m1, m2); err != nil {
		t.Fatal(err)
	}
	ctxTrip, cancelTrip := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancelTrip()
	if rTrip, err := d.handle(ctxTrip, waitReq); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected re-trip on inst-1, got %+v err=%v", rTrip, err)
	}
	// New Claude channel instance (inst-2) heals immediately and delivers m4.
	now = now.Add(5 * time.Second)
	waitNewInst := waitReq
	waitNewInst.ChannelInstance = "inst-2"
	r4, err := d.handle(context.Background(), waitNewInst)
	if err != nil || r4.ID != m4 {
		t.Fatalf("expected m4 claimed after NEW_CHANNEL_INSTANCE heal, got %+v err=%v", r4, err)
	}

	// Verify dashboardPresence does NOT mutate stored LastContact after 2h.
	key := teamPresenceKey{project: project, alias: "pm"}
	d.mu.Lock()
	oldContact := time.Now().Unix() - 10000
	d.presence[key] = team.Presence{Project: project, Alias: "pm", LastContact: oldContact, LastChannel: time.Now().Unix()}
	d.mu.Unlock()
	if _, err := d.dashboardPresence(); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	gotStored := d.presence[key].LastContact
	d.mu.Unlock()
	if gotStored != oldContact {
		t.Fatalf("dashboardPresence mutated stored LastContact: got %d, want %d", gotStored, oldContact)
	}

	// Audit log contains CHANNEL_SUSPECT, INBOUND_ACK, and NEW_CHANNEL_INSTANCE.
	auditBytes, err := os.ReadFile(filepath.Join(home, "mail-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	audit := string(auditBytes)
	for _, want := range []string{"CHANNEL_SUSPECT", "CHANNEL_RECOVERED", "INBOUND_ACK", "NEW_CHANNEL_INSTANCE"} {
		if !strings.Contains(audit, want) {
			t.Fatalf("expected %s in mail-audit.jsonl, got:\n%s", want, audit)
		}
	}
}

func TestTeamDispatchSilentDropWorksForLegacyChannelWithoutVersion(t *testing.T) {
	home, _, d, _, claudeNative, codexNative := setupClaudeSilentDropFixture(t)
	now := time.Now()
	d.now = func() time.Time { return now }

	m1 := sendToPM(t, d, codexNative, "leg1")
	m2 := sendToPM(t, d, codexNative, "leg2")
	m3 := sendToPM(t, d, codexNative, "leg3")

	rawDB, err := sql.Open("sqlite", filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='ACK_TIMEOUT',unknown_at=?,claim_until=0 WHERE id IN (?,?)`, now.Unix()-20, m1, m2); err != nil {
		t.Fatal(err)
	}

	// Simulate 12-22 legacy channel calling wait without ChannelVersion.
	ctxShort, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	if r, err := d.handle(ctxShort, team.Request{Op: "wait", Platform: "claude", Native: claudeNative, Secret: "sec-c"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected legacy wait blocked by breaker, got %+v err=%v", r, err)
	}
	var m3State string
	if err := rawDB.QueryRow(`SELECT state FROM mail_messages WHERE id=?`, m3).Scan(&m3State); err != nil || m3State != "QUEUED" {
		t.Fatalf("expected m3 QUEUED for legacy channel, got %q err=%v", m3State, err)
	}
}

func TestTeamMonitorReportsClaudeChannelSuspect(t *testing.T) {
	projectID := "123e4567-e89b-42d3-a456-426614174099"
	tr := teamMonitorTransition{
		Event: "ALERT",
		Issue: teamMonitorIssue{Code: "CLAUDE_CHANNEL_SUSPECT", Project: projectID, Count: 1},
	}
	if !validTeamMonitorTransition(tr) {
		t.Fatal("CLAUDE_CHANNEL_SUSPECT must be a valid project-scoped monitor transition")
	}
	if isTeamMonitorNotifiableAlert(tr) {
		t.Fatal("project-scoped CLAUDE_CHANNEL_SUSPECT must stay out of desktop popup alerts")
	}
	if !isTeamMonitorObservationBlocked(tr.Issue, map[string]teamMonitorIssue{
		teamMonitorIssueKey(teamMonitorIssue{Code: "DATABASE_UNAVAILABLE"}): {Code: "DATABASE_UNAVAILABLE"},
	}) {
		t.Fatal("CLAUDE_CHANNEL_SUSPECT must be observation-blocked when DB is unavailable")
	}

	oldRead := teamMonitorReadHealth
	oldProbe := teamMonitorProbeService
	oldDisk := teamMonitorDiskAvailable
	t.Cleanup(func() {
		teamMonitorReadHealth = oldRead
		teamMonitorProbeService = oldProbe
		teamMonitorDiskAvailable = oldDisk
	})
	teamMonitorDiskAvailable = func(string) (uint64, error) { return 100 << 30, nil }
	teamMonitorProbeService = func(context.Context, string) error { return nil }
	teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
		return []team.HealthProject{{
			Project: projectID,
			Name:    "proj",
			SilentDropClaude: []team.ClaudeSilentDropSummary{{
				Alias: "pm", ConsecutiveTimeouts: 3, QueuedWaiting: 2,
			}},
		}}, nil
	}
	report := collectTeamMonitorReport(context.Background(), t.TempDir(), time.Now())
	found := false
	for _, issue := range report.Issues {
		if issue.Code == "CLAUDE_CHANNEL_SUSPECT" && issue.Project == projectID && issue.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected CLAUDE_CHANNEL_SUSPECT in report.Issues, got %+v", report.Issues)
	}
}

func TestTeamDashboardClaudeSilentDropDisplayContract(t *testing.T) {
	html, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	source := string(html)
	for _, want := range []string{
		"CLAUDE_CHANNEL_SUSPECT:'存在 Claude 收信通道疑似静默失活（已暂停认领并保留排队）'",
		"if(m.channel_suspect){",
		"通道疑似静默失活（连续 ",
		"通道疑似静默失活 — 已熔断止血（连续 ",
		"通道疑似静默失活，服务端已暂停认领防黑洞，请在原 Claude 终端输入 /exit 后点击「一键恢复」。",
		"当前连接为旧版 Claude 通道进程，建议空闲时在原终端 /exit 后点击「一键恢复」升级。",
		"member.channel_suspect?1:0}:${Number(member.channel_suspect_count)||0}:${member.channel_version||''}",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
	if strings.Contains(source, "innerHTML") {
		t.Fatal("dashboard.html must not use innerHTML")
	}
	if count := strings.Count(source, "sessionNameDisplay(m)"); count != 3 {
		t.Fatalf("expected sessionNameDisplay(m) count == 3, got %d", count)
	}
}
