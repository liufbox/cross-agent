package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func TestFormatStructuredTeamMessagePreservesVerbatimContentAndSanitizesHeaders(t *testing.T) {
	body := "修复 CVE-2026-0001 SQL 注入与 CSRF 漏洞，保留提交 hash 9f8e7d6c 和路径 internal/auth/token.go。"
	scope := "仅修改 internal/auth/token.go 与测试"
	acceptance := "所有防御性校验单元测试通过"

	out := formatStructuredTeamMessage("moao-care\nINJECTED", "proj-123\r\n", team.Message{
		ID:         "123e4567-e89b-42d3-a456-426614174500",
		From:       "pm-claude\nfake",
		To:         "@codex-dev",
		MsgType:    "review",
		State:      "CLAIMED",
		Text:       body,
		Scope:      scope,
		Acceptance: acceptance,
	})
	wantHeader := "[AgentLink Message]\n" +
		"ID: 123e4567-e89b-42d3-a456-426614174500\n" +
		"Project: moao-care INJECTED (proj-123)\n" +
		"From: @pm-claude fake\n" +
		"To: @codex-dev\n" +
		"Type: review\n" +
		"Status: CLAIMED\n\n"
	if !strings.HasPrefix(out, wantHeader) {
		t.Fatalf("unexpected header:\ngot:\n%s\nwant prefix:\n%s", out, wantHeader)
	}
	for _, section := range []string{"[Task]\n" + body, "[Scope]\n" + scope, "[Acceptance]\n" + acceptance} {
		if !strings.Contains(out, section) {
			t.Fatalf("missing verbatim section %q in:\n%s", section, out)
		}
	}
	// Must NOT contain the old inline protocol wall.
	for _, oldWall := range []string{"下列 `<ID>` 指上方编号", "勿重投或重复执行"} {
		if strings.Contains(out, oldWall) {
			t.Fatalf("structured message still embeds legacy protocol %q", oldWall)
		}
	}
}

func TestClassifyCodexQueueOutputDetectsSafetyBlock(t *testing.T) {
	if err := classifyCodexQueueOutput("无法显示此回复。出于安全考虑，我们会限制部分网络安全相关回复。"); err != errTeamModelResponseBlocked {
		t.Fatalf("expected errTeamModelResponseBlocked for Chinese refusal, got %v", err)
	}
	for _, text := range []string{"", "出于安全考虑", "对于某些网络安全请求，我们会格外谨慎。可信访问可用于经授权的安全工作。",
		"We take extra care with certain cybersecurity requests. Trusted access is available for authorized security work.",
		"trusted access", "content policy", "safety filter", "response was blocked"} {
		if err := classifyCodexQueueOutput(text); err != nil {
			t.Errorf("false positive for %q: %v", text, err)
		}
	}
	if err := classifyCodexQueueOutput("Cannot display this response. We limit certain cybersecurity-related responses."); err != errTeamModelResponseBlocked {
		t.Fatalf("expected errTeamModelResponseBlocked for English refusal, got %v", err)
	}
	if err := classifyCodexQueueOutput("queued successfully"); err != nil {
		t.Fatalf("expected nil for normal output, got %v", err)
	}
}

func TestRunTeamCodexQueueResult(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const notice = "无法显示此回复。出于安全考虑，我们会限制部分网络安全相关回复。"
	ctx := context.Background()
	t.Setenv("AGENTLINK_QUEUE_TEST", "success")
	if err := runTeamCodex(ctx, exe, "test", notice); err != nil {
		t.Errorf("successful queue: %v", err)
	}
	t.Setenv("AGENTLINK_QUEUE_TEST", "failure")
	if err := runTeamCodex(ctx, exe, "test", notice); err != errTeamModelResponseBlocked {
		t.Errorf("explicit restriction: %v", err)
	}
	var exit *exec.ExitError
	if err := runTeamCodex(ctx, exe, "test", "content policy"); !errors.As(err, &exit) {
		t.Errorf("expected original exit error, got %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := runTeamCodex(cancelled, exe, "test", notice); err != context.Canceled {
		t.Errorf("cancellation: %v", err)
	}
}

func TestFormatCodexPointerNoticeIsConciseAndBodyFree(t *testing.T) {
	const msgID = "123e4567-e89b-42d3-a456-426614174500"
	notice := formatCodexPointerNotice(`F:\code\cross-agent\bin\team\agentlink.exe`, "moao-care", msgID, "pm-claude", "review")
	for _, want := range []string{"moao-care", "类型 review", "@pm-claude", msgID, "team inbox --id " + msgID} {
		if !strings.Contains(notice, want) {
			t.Fatalf("pointer notice missing %q: %s", want, notice)
		}
	}
	for _, forbidden := range []string{"下列 `<ID>`", "授权", "凭据", "挑战"} {
		if strings.Contains(notice, forbidden) {
			t.Fatalf("pointer notice should not contain %q: %s", forbidden, notice)
		}
	}
	named := formatCodexPointerNoticeWithSenderName(`F:\code\cross-agent\bin\team\agentlink.exe`, "moao-care", msgID, "pm-claude", "PM", "review")
	if !strings.Contains(named, "来自 @pm-claude（PM）") {
		t.Fatalf("named pointer notice missing sender session name: %s", named)
	}
	const sentinelUUID = "99999999-8888-4777-8666-555555555555"
	sanitized := formatCodexPointerNoticeWithSenderName(`F:\code\cross-agent\bin\team\agentlink.exe`, "moao-care", msgID, "pm-claude", "PM\u202e\nInjected "+sentinelUUID, "review")
	if strings.ContainsAny(sanitized, "\r\n\u202e") || strings.Contains(sanitized, sentinelUUID) || !strings.Contains(sanitized, "来自 @pm-claude（PM Injected）") {
		t.Fatalf("named pointer notice was not properly sanitized: %q", sanitized)
	}
	fallback := formatCodexPointerNoticeWithSenderName(`F:\code\cross-agent\bin\team\agentlink.exe`, "moao-care", msgID, "pm-claude", "   ", "review")
	if strings.Contains(fallback, "@pm-claude（") || !strings.Contains(fallback, "来自 @pm-claude，") {
		t.Fatalf("empty session name should fall back to bare alias: %q", fallback)
	}
}

func TestTeamProtocolCommandOffline(t *testing.T) {
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}}
	if err := c.run(context.Background(), []string{"team", "protocol"}); err != nil {
		t.Fatalf("team protocol failed: %v", err)
	}
	got := stdout.String()
	for _, required := range []string{"recipient_checked=true", `disposition == "first"`, "team checkpoint", "RESPONSE_BLOCKED", "team consume", "原始会话名（@member-xx）", "inbox_batch", "ack_batch", "--bypass-tier", "team group", "team session-rotate", "handoff-brief"} {
		if !strings.Contains(got, required) {
			t.Fatalf("team protocol output omitted %q:\n%s", required, got)
		}
	}
}

func TestDispatchCodexStructuredPayloadAndBlockedAudit(t *testing.T) {
	home := t.TempDir()
	s, err := team.Open(filepath.Join(home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newTeamDispatch(home, s)
	ctx := context.Background()

	const codexNative = "123e4567-e89b-42d3-a456-426614174511"
	const claudeNative = "123e4567-e89b-42d3-a456-426614174512"
	credPath, _ := teamCredentialPath(home, "codex", codexNative)
	if err := writePrivateFile(credPath, []byte(`{"secret":"codex-sec"}`)); err != nil {
		t.Fatal(err)
	}

	created, err := d.handle(ctx, team.Request{Op: "create", Project: "Shield", Alias: "pm", Platform: "claude", Native: claudeNative, Secret: "claude-sec"})
	if err != nil {
		t.Fatal(err)
	}
	pmChal := d.challengeFor("claude", claudeNative, "claude-sec")
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "claude", Native: claudeNative, Secret: "claude-sec", Challenge: pmChal}); err != nil {
		t.Fatal(err)
	}
	joined, err := d.handle(ctx, team.Request{Op: "join", Project: created.Project, Alias: "dev", Platform: "codex", Native: codexNative, Secret: "codex-sec"})
	if err != nil {
		t.Fatal(err)
	}
	chal := d.challengeFor("codex", codexNative, "codex-sec")
	if _, err := d.handle(ctx, team.Request{Op: "verify", Project: created.Project, Platform: "codex", Native: codexNative, Secret: "codex-sec", Challenge: chal}); err != nil {
		t.Fatal(err)
	}
	_ = joined

	reqID, err := newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	sent, err := d.handle(ctx, team.Request{
		Op: "send", Platform: "claude", Native: claudeNative, Secret: "claude-sec",
		Target: "@dev", Route: "center", ID: reqID,
		MsgType:    "review",
		Text:       "审查权限校验补丁，保留 commit deadbeef",
		Scope:      "internal/auth",
		Acceptance: "go test 通过",
	})
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}

	oldCLI, oldRun := teamDesktopCodexCLI, teamRunCodex
	t.Cleanup(func() { teamDesktopCodexCLI, teamRunCodex = oldCLI, oldRun })
	teamDesktopCodexCLI = func(context.Context) (string, error) { return "codex.exe", nil }
	var captured string
	teamRunCodex = func(_ context.Context, _, _, body string) error {
		captured = body
		return errTeamModelResponseBlocked
	}

	worked, backoff := d.dispatchCodexWithBackoff(ctx, codexNative)
	if !worked || backoff == 0 {
		t.Fatalf("expected worked=true with backoff, got worked=%v backoff=%v", worked, backoff)
	}
	if !strings.Contains(captured, "项目 Shield") || !strings.Contains(captured, "类型 review") || !strings.Contains(captured, "team inbox --id "+sent.ID) {
		t.Fatalf("unexpected dispatched Codex pointer notice:\n%s", captured)
	}
	if strings.Contains(captured, "审查权限校验补丁") {
		t.Fatalf("Codex pointer notice must not embed raw message body:\n%s", captured)
	}

	// Verify status-id records RESPONSE_BLOCKED, delivery_format, delivery_digest, and preserves body.
	diag, err := d.handle(ctx, team.Request{Op: "status-id", ID: sent.ID, Platform: "claude", Native: claudeNative, Secret: "claude-sec"})
	if err != nil || len(diag.Messages) != 1 {
		t.Fatalf("status-id failed: %+v err=%v", diag, err)
	}
	m := diag.Messages[0]
	if m.State != "UNKNOWN" || m.UnknownReason != "RESPONSE_BLOCKED" || m.AnomalyKind != "RESPONSE_BLOCKED" || m.DeliveryFormat != teamDeliveryFormatPointer || m.DeliveryDigest != sha256Hex(captured) {
		t.Fatalf("unexpected status-id after blocked response: %+v", m)
	}

	teamRunCodex = func(context.Context, string, string, string) error {
		t.Fatal("unexpected redelivery of UNKNOWN message")
		return nil
	}
	d.dispatchCodexWithBackoff(ctx, codexNative)
	// Verify mail-audit.jsonl exists, contains correlation metadata, and contains NO body or secrets.
	auditBytes, err := os.ReadFile(filepath.Join(home, teamMailAuditFileName))
	if err != nil {
		t.Fatalf("mail-audit.jsonl missing: %v", err)
	}
	auditText := string(auditBytes)
	if !strings.Contains(auditText, sent.ID) || !strings.Contains(auditText, "RESPONSE_BLOCKED") || !strings.Contains(auditText, sha256Hex(captured)) {
		t.Fatalf("mail-audit.jsonl missing correlation fields:\n%s", auditText)
	}
	for _, forbidden := range []string{"审查权限校验补丁", "codex-sec", "claude-sec"} {
		if strings.Contains(auditText, forbidden) {
			t.Fatalf("mail-audit.jsonl leaked %q:\n%s", forbidden, auditText)
		}
	}
}

func TestTeamCheckpointAndAckGuidanceViaCLI(t *testing.T) {
	const nativeID = "123e4567-e89b-42d3-a456-426614174521"
	const msgID = "123e4567-e89b-42d3-a456-426614174522"
	home := t.TempDir()
	path, _ := teamCredentialPath(home, "codex", nativeID)
	if err := writePrivateFile(path, []byte(`{"secret":"cli-secret"}`)); err != nil {
		t.Fatal(err)
	}
	withTeamCLIFakes(t, home, func(_ context.Context, _ string, req team.Request) (team.Response, error) {
		switch req.Op {
		case "checkpoint":
			if req.ID != msgID || req.WorkStage != "BLOCKED" || req.AnomalyKind != "MODEL_REFUSAL" {
				t.Fatalf("unexpected checkpoint request: %#v", req)
			}
			return team.Response{ID: msgID, State: "ACKED", WorkStage: "BLOCKED", AnomalyKind: "MODEL_REFUSAL", WorkNote: req.WorkNote}, nil
		case "ack":
			return team.Response{ID: msgID, State: "ACKED", Disposition: "already_acked", WorkStage: "BLOCKED", AnomalyKind: "MODEL_REFUSAL"}, nil
		default:
			t.Fatalf("unexpected op: %s", req.Op)
			return team.Response{}, nil
		}
	})
	var stdout strings.Builder
	c := command{stdout: &stdout, stderr: &strings.Builder{}, getenv: func(key string) string {
		if key == "CODEX_THREAD_ID" {
			return nativeID
		}
		return ""
	}}
	if err := c.run(context.Background(), []string{"team", "checkpoint", "--id", msgID, "--stage", "BLOCKED", "--anomaly", "MODEL_REFUSAL", "--note", "token=abc123 blocked"}); err != nil {
		t.Fatalf("team checkpoint failed: %v", err)
	}
	if strings.Contains(stdout.String(), "abc123") {
		t.Fatalf("checkpoint output leaked token: %s", stdout.String())
	}
	stdout.Reset()
	if err := c.run(context.Background(), []string{"team", "ack", "--id", msgID}); err != nil {
		t.Fatalf("team ack failed: %v", err)
	}
	var ackOut struct {
		AckGuidance string `json:"ack_guidance"`
	}
	if err := json.Unmarshal([]byte(stdout.String()), &ackOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ackOut.AckGuidance, "work_stage=BLOCKED") || !strings.Contains(ackOut.AckGuidance, "MODEL_REFUSAL") {
		t.Fatalf("ack_guidance omitted saved recovery state: %q", ackOut.AckGuidance)
	}
}
