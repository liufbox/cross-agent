package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeHumanWaitFile(t *testing.T, path, content string, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInspectMemberHumanWaitClaude(t *testing.T) {
	resetHumanWaitCache()
	t.Cleanup(resetHumanWaitCache)

	claudeCfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)

	const native = "123e4567-e89b-42d3-a456-426614175001"
	logPath := filepath.Join(claudeCfg, "projects", "proj-a", native+".jsonl")
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ts := "2026-12-23T11:55:00Z"
	wantSince := time.Date(2026, 12, 23, 11, 55, 0, 0, time.UTC).Unix()

	askLine := `{"type":"assistant","timestamp":"` + ts + `","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-1","name":"AskUserQuestion","input":{"question":"secret?"}}]}}` + "\n"
	noiseLines := strings.Join([]string{
		`{"type":"queue-operation","operation":"enqueue"}`,
		`{"type":"attachment","data":{}}`,
		`{"type":"last-prompt","prompt":"hi"}`,
		`{"type":"custom-title","customTitle":"demo"}`,
		`{"type":"agent-name","name":"worker"}`,
		`{"type":"mode","mode":"plan"}`,
		`{"type":"permission-mode","mode":"default"}`,
		`{"type":"atis-latch","state":"on"}`,
		`{"type":"api-request-start","id":"req-1"}`,
		`{"type":"file-history-snapshot","files":[]}`,
		`{"type":"progress","percent":50}`,
		`{"type":"system","subtype":"info"}`,
		`{malformed-json`,
	}, "\n") + "\n"

	// AskUserQuestion followed by ignored records stays waiting.
	writeHumanWaitFile(t, logPath, askLine+noiseLines, now)
	got := inspectMemberHumanWait("claude", native, true, now)
	if !got.Waiting || got.Kind != "ask_user_question" || got.Since != wantSince {
		t.Fatalf("expected ask_user_question at %d, got %+v", wantSince, got)
	}

	// claudeAlive=false returns false immediately.
	if dead := inspectMemberHumanWait("claude", native, false, now); dead.Waiting {
		t.Fatalf("expected not waiting when claudeAlive=false, got %+v", dead)
	}

	// Matching tool_result clears pending.
	toolResult := `{"type":"user","timestamp":"2026-12-23T11:56:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"tu-1","content":"ok"}]}}` + "\n"
	writeHumanWaitFile(t, logPath, askLine+noiseLines+toolResult, now)
	if got := inspectMemberHumanWait("claude", native, true, now); got.Waiting {
		t.Fatalf("expected tool_result to clear waiting, got %+v", got)
	}

	// User string message clears pending.
	userStr := `{"type":"user","timestamp":"2026-12-23T11:56:00Z","message":{"content":"continue"}}` + "\n"
	writeHumanWaitFile(t, logPath, askLine+userStr, now)
	if got := inspectMemberHumanWait("claude", native, true, now); got.Waiting {
		t.Fatalf("expected user string message to clear waiting, got %+v", got)
	}

	// Assistant with no human-wait tool_use and stop_reason=end_turn clears pending.
	endTurn := `{"type":"assistant","timestamp":"2026-12-23T11:57:00Z","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}` + "\n"
	writeHumanWaitFile(t, logPath, askLine+endTurn, now)
	if got := inspectMemberHumanWait("claude", native, true, now); got.Waiting {
		t.Fatalf("expected end_turn to clear waiting, got %+v", got)
	}

	// ExitPlanMode hits exit_plan_mode.
	exitPlan := `{"type":"assistant","timestamp":"` + ts + `","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-2","name":"ExitPlanMode","input":{}}]}}` + "\n"
	writeHumanWaitFile(t, logPath, exitPlan, now)
	if got := inspectMemberHumanWait("claude", native, true, now); !got.Waiting || got.Kind != "exit_plan_mode" || got.Since != wantSince {
		t.Fatalf("expected exit_plan_mode at %d, got %+v", wantSince, got)
	}

	// >300 KiB file tail seek still hits AskUserQuestion near the end.
	paddingLine := `{"type":"progress","pad":"` + strings.Repeat("x", 1000) + `"}` + "\n"
	largeContent := strings.Repeat(paddingLine, 320) + askLine
	if len(largeContent) <= 300*1024 {
		t.Fatalf("expected >300 KiB file, got %d bytes", len(largeContent))
	}
	writeHumanWaitFile(t, logPath, largeContent, now)
	if got := inspectMemberHumanWait("claude", native, true, now); !got.Waiting || got.Kind != "ask_user_question" || got.Since != wantSince {
		t.Fatalf("expected tail seek on >300 KiB file to hit ask_user_question at %d, got %+v", wantSince, got)
	}

	// User array containing a non-tool_result block clears pending.
	userMixed := `{"type":"user","timestamp":"2026-12-23T11:58:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"other"},{"type":"text","text":"interrupt"}]}}` + "\n"
	writeHumanWaitFile(t, logPath, askLine+userMixed, now)
	if got := inspectMemberHumanWait("claude", native, true, now); got.Waiting {
		t.Fatalf("expected user array with non-tool_result block to clear waiting, got %+v", got)
	}
}

func TestInspectMemberHumanWaitCodex(t *testing.T) {
	resetHumanWaitCache()
	t.Cleanup(resetHumanWaitCache)

	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)

	const native = "123e4567-e89b-42d3-a456-426614175002"
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ts := "2026-12-23T11:50:00Z"
	wantSince := time.Date(2026, 12, 23, 11, 50, 0, 0, time.UTC).Unix()
	dayDir := filepath.Join(codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	logPath := filepath.Join(dayDir, "rollout-2026-12-23-"+native+".jsonl")

	reqLine := `{"type":"response_item","timestamp":"` + ts + `","payload":{"type":"function_call","name":"request_user_input","call_id":"call-1","arguments":"{}"}}` + "\n"

	// request_user_input hits.
	writeHumanWaitFile(t, logPath, reqLine, now)
	got := inspectMemberHumanWait("codex", native, false, now)
	if !got.Waiting || got.Kind != "request_user_input" || got.Since != wantSince {
		t.Fatalf("expected request_user_input at %d, got %+v", wantSince, got)
	}

	// function_call_output clears.
	outLine := `{"type":"response_item","timestamp":"2026-12-23T11:51:00Z","payload":{"type":"function_call_output","call_id":"call-1","output":"ok"}}` + "\n"
	writeHumanWaitFile(t, logPath, reqLine+outLine, now)
	if got := inspectMemberHumanWait("codex", native, false, now); got.Waiting {
		t.Fatalf("expected function_call_output to clear waiting, got %+v", got)
	}

	// task_complete clears.
	completeLine := `{"type":"event_msg","timestamp":"2026-12-23T11:52:00Z","payload":{"type":"task_complete"}}` + "\n"
	writeHumanWaitFile(t, logPath, reqLine+completeLine, now)
	if got := inspectMemberHumanWait("codex", native, false, now); got.Waiting {
		t.Fatalf("expected task_complete to clear waiting, got %+v", got)
	}

	// response_item user message clears.
	userMsgLine := `{"type":"response_item","timestamp":"2026-12-23T11:52:00Z","payload":{"type":"message","role":"user"}}` + "\n"
	writeHumanWaitFile(t, logPath, reqLine+userMsgLine, now)
	if got := inspectMemberHumanWait("codex", native, false, now); got.Waiting {
		t.Fatalf("expected user message to clear waiting, got %+v", got)
	}

	// ModTime >24h ago ignored.
	writeHumanWaitFile(t, logPath, reqLine, now.Add(-25*time.Hour))
	if got := inspectMemberHumanWait("codex", native, false, now); got.Waiting {
		t.Fatalf("expected >24h old codex file to be ignored, got %+v", got)
	}

	// Fallback bounded search finds an older session directory if file is fresh.
	resetHumanWaitCache()
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	older := now.Add(-5 * 24 * time.Hour)
	olderPath := filepath.Join(codexHome, "sessions", older.Format("2006"), older.Format("01"), older.Format("02"), "rollout-old-"+native+".jsonl")
	writeHumanWaitFile(t, olderPath, reqLine, now.Add(-1*time.Hour))
	got = inspectMemberHumanWait("codex", native, false, now)
	if !got.Waiting || got.Kind != "request_user_input" || got.Since != wantSince {
		t.Fatalf("expected fallback codex search to hit request_user_input at %d, got %+v", wantSince, got)
	}
}

func TestInspectMemberHumanWaitAntigravity(t *testing.T) {
	resetHumanWaitCache()
	t.Cleanup(resetHumanWaitCache)

	brainDir := t.TempDir()
	t.Setenv("ANTIGRAVITY_BRAIN_DIR", brainDir)

	const native = "123e4567-e89b-42d3-a456-426614175003"
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ts := "2026-12-23T11:45:00Z"
	wantSince := time.Date(2026, 12, 23, 11, 45, 0, 0, time.UTC).Unix()
	logPath := filepath.Join(brainDir, native, ".system_generated", "logs", "transcript.jsonl")

	plannerAsk := `{"type":"PLANNER_RESPONSE","created_at":"` + ts + `","tool_calls":[{"name":"update_steps"},{"name":"update_focus"},{"name":"ask_question"}]}` + "\n"
	genDone1 := `{"type":"GENERIC","status":"DONE"}` + "\n"
	genDone2 := `{"type":"GENERIC","status":"DONE"}` + "\n"
	genRunning := `{"type":"GENERIC","status":"RUNNING"}` + "\n"
	genDone3 := `{"type":"GENERIC","status":"DONE"}` + "\n"

	// Sibling update_steps/update_focus DONE while ask_question RUNNING still hits.
	writeHumanWaitFile(t, logPath, plannerAsk+genDone1+genDone2+genRunning, now)
	got := inspectMemberHumanWait("antigravity", native, false, now)
	if !got.Waiting || got.Kind != "ask_question" || got.Since != wantSince {
		t.Fatalf("expected ask_question at %d, got %+v", wantSince, got)
	}

	// All 3 GENERIC events DONE clears waiting.
	writeHumanWaitFile(t, logPath, plannerAsk+genDone1+genDone2+genDone3, now)
	if got := inspectMemberHumanWait("antigravity", native, false, now); got.Waiting {
		t.Fatalf("expected all GENERIC DONE to clear waiting, got %+v", got)
	}

	// USER_INPUT clears waiting.
	userInput := `{"type":"USER_INPUT","created_at":"2026-12-23T11:46:00Z"}` + "\n"
	writeHumanWaitFile(t, logPath, plannerAsk+genDone1+userInput, now)
	if got := inspectMemberHumanWait("antigravity", native, false, now); got.Waiting {
		t.Fatalf("expected USER_INPUT to clear waiting, got %+v", got)
	}

	// Subsequent PLANNER_RESPONSE without ask_question clears waiting.
	nextPlanner := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-23T11:47:00Z","tool_calls":[{"name":"read_file"}]}` + "\n"
	writeHumanWaitFile(t, logPath, plannerAsk+nextPlanner, now)
	if got := inspectMemberHumanWait("antigravity", native, false, now); got.Waiting {
		t.Fatalf("expected non-ask PLANNER_RESPONSE to clear waiting, got %+v", got)
	}

	// >24h old file ignored.
	writeHumanWaitFile(t, logPath, plannerAsk+genDone1+genDone2+genRunning, now.Add(-25*time.Hour))
	if got := inspectMemberHumanWait("antigravity", native, false, now); got.Waiting {
		t.Fatalf("expected >24h old antigravity file to be ignored, got %+v", got)
	}
}

func TestInspectMemberHumanWaitValidationAndCache(t *testing.T) {
	resetHumanWaitCache()
	t.Cleanup(resetHumanWaitCache)

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	claudeCfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)

	// Invalid / traversal native IDs are rejected.
	for _, bad := range []string{"", "../etc/passwd", "not-a-uuid", "123e4567-e89b-42d3-a456-426614175001/../../x"} {
		if got := inspectMemberHumanWait("claude", bad, true, now); got.Waiting {
			t.Fatalf("expected bad native %q to be rejected, got %+v", bad, got)
		}
	}

	// Default hook points at inspectMemberHumanWait.
	if teamDashboardInspectHumanWait == nil {
		t.Fatal("teamDashboardInspectHumanWait must be initialized")
	}

	// Negative cache entry expires after 5m.
	const native = "123e4567-e89b-42d3-a456-426614175099"
	if got := inspectMemberHumanWait("claude", native, true, now); got.Waiting {
		t.Fatalf("expected missing session not waiting, got %+v", got)
	}
	logPath := filepath.Join(claudeCfg, "projects", "proj-b", native+".jsonl")
	writeHumanWaitFile(t, logPath, `{"type":"assistant","timestamp":"2026-12-23T12:00:00Z","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-9","name":"AskUserQuestion"}]}}`+"\n", now)

	// Still negative-cached 4m later.
	if got := inspectMemberHumanWait("claude", native, true, now.Add(4*time.Minute)); got.Waiting {
		t.Fatalf("expected negative cache hit at +4m, got %+v", got)
	}
	// Expired after 5m1s, resolves newly created file.
	if got := inspectMemberHumanWait("claude", native, true, now.Add(5*time.Minute+time.Second)); !got.Waiting || got.Kind != "ask_user_question" {
		t.Fatalf("expected cache expiry at +5m1s to detect ask_user_question, got %+v", got)
	}

	// Result cache hits when (size, modTime, claudeAlive) match and invalidates on change or flip.
	if dead := inspectMemberHumanWait("claude", native, false, now.Add(5*time.Minute+2*time.Second)); dead.Waiting {
		t.Fatalf("expected claudeAlive=false not waiting, got %+v", dead)
	}
	writeHumanWaitFile(t, logPath, `{"type":"assistant","timestamp":"2026-12-23T12:05:00Z","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`+"\n", now.Add(5*time.Minute+3*time.Second))
	if cleared := inspectMemberHumanWait("claude", native, true, now.Add(5*time.Minute+4*time.Second)); cleared.Waiting {
		t.Fatalf("expected updated transcript to invalidate result cache, got %+v", cleared)
	}
}
