package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestRuntimeExeWriteReadAndValidation(t *testing.T) {
	home := t.TempDir()
	fakeExe := filepath.Join(t.TempDir(), "agentlink.exe")
	if err := os.WriteFile(fakeExe, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeTeamRuntimeExe(home, fakeExe, "service", 42); err != nil {
		t.Fatalf("writeTeamRuntimeExe failed: %v", err)
	}
	got, err := readTeamRuntimeExe(home)
	if err != nil {
		t.Fatalf("readTeamRuntimeExe failed: %v", err)
	}
	canon, err := canonicalLocalPath(fakeExe)
	if err != nil {
		t.Fatal(err)
	}
	if !sameCanonicalLocalPath(got.Executable, canon) || got.Source != "service" || got.PID != 42 || got.UpdatedAt <= 0 {
		t.Fatalf("unexpected runtime-exe record: %+v (want exe=%q)", got, canon)
	}

	if err := writeTeamRuntimeExe(home, "relative/agentlink.exe", "cli", 1); err == nil {
		t.Fatal("expected relative path to be rejected")
	}
	if err := writeTeamRuntimeExe(home, filepath.Join(home, "missing.exe"), "cli", 1); err == nil {
		t.Fatal("expected missing path to be rejected")
	}
}

func TestMaybeRegisterTeamRuntimeExeTriState(t *testing.T) {
	t.Run("absent_writes_registration", func(t *testing.T) {
		home := t.TempDir()
		maybeRegisterTeamRuntimeExe(context.Background(), home, "dashboard")
		rec, err := readTeamRuntimeExe(home)
		if err != nil {
			t.Fatalf("expected runtime-exe.json to be written when service absent: %v", err)
		}
		if rec.Source != "dashboard" {
			t.Fatalf("unexpected source: %q", rec.Source)
		}
	})

	t.Run("uncertain_discovery_does_not_overwrite", func(t *testing.T) {
		home := t.TempDir()
		prevExe := filepath.Join(t.TempDir(), "existing.exe")
		if err := os.WriteFile(prevExe, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeTeamRuntimeExe(home, prevExe, "service", 100); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, teamDiscoveryName), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		maybeRegisterTeamRuntimeExe(context.Background(), home, "dashboard")
		rec, err := readTeamRuntimeExe(home)
		if err != nil {
			t.Fatal(err)
		}
		if !sameCanonicalLocalPath(rec.Executable, prevExe) || rec.Source != "service" {
			t.Fatalf("uncertain service overwrote registration: %+v", rec)
		}
	})

	t.Run("live_mismatched_service_does_not_overwrite", func(t *testing.T) {
		home := t.TempDir()
		otherExe := filepath.Join(t.TempDir(), "other-agentlink.exe")
		if err := os.WriteFile(otherExe, []byte("other"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeTeamRuntimeExe(home, otherExe, "service", 200); err != nil {
			t.Fatal(err)
		}
		const secret = "s-test"
		srv := httptest.NewServer(teamHTTPHandler(secret, func(_ context.Context, r team.Request) (team.Response, error) {
			if r.Op == "handshake" {
				return team.Response{Version: teamProtocolVersion}, nil
			}
			if r.Op == "health-probe" {
				return team.Response{State: "READY", ServiceExecutable: otherExe}, nil
			}
			return team.Response{}, nil
		}))
		defer srv.Close()
		addr := strings.TrimPrefix(srv.URL, "http://")
		if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: addr, Secret: secret}); err != nil {
			t.Fatal(err)
		}
		maybeRegisterTeamRuntimeExe(context.Background(), home, "dashboard")
		rec, err := readTeamRuntimeExe(home)
		if err != nil {
			t.Fatal(err)
		}
		if !sameCanonicalLocalPath(rec.Executable, otherExe) || rec.Source != "service" {
			t.Fatalf("mismatched live service overwrote registration: %+v", rec)
		}
	})
}

func TestTeamHealthExecutableDiagnostics(t *testing.T) {
	cliExe, err := currentCanonicalExecutable()
	if err != nil {
		t.Fatal(err)
	}
	otherExe := filepath.Join(t.TempDir(), "old-agentlink.exe")
	if err := os.WriteFile(otherExe, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherExe, err = canonicalLocalPath(otherExe)
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, serviceExe string, hasBacklog bool) teamMonitorReport {
		t.Helper()
		home := t.TempDir()
		const secret = "sec-health"
		srv := httptest.NewServer(teamHTTPHandler(secret, func(_ context.Context, r team.Request) (team.Response, error) {
			switch r.Op {
			case "handshake":
				return team.Response{Version: teamProtocolVersion}, nil
			case "health-probe":
				return team.Response{State: "READY", ServiceExecutable: serviceExe}, nil
			case "dashboard-presence":
				return team.Response{State: "READY"}, nil
			default:
				return team.Response{}, nil
			}
		}))
		defer srv.Close()
		if err := writeTeamDiscovery(filepath.Join(home, teamDiscoveryName), teamDiscovery{Address: strings.TrimPrefix(srv.URL, "http://"), Secret: secret}); err != nil {
			t.Fatal(err)
		}
		oldRead, oldDisk, oldProbe, oldPres := teamMonitorReadHealth, teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadPresence
		t.Cleanup(func() {
			teamMonitorReadHealth, teamMonitorDiskAvailable, teamMonitorProbeService, teamMonitorReadPresence = oldRead, oldDisk, oldProbe, oldPres
		})
		teamMonitorProbeService = nil
		teamMonitorReadPresence = nil
		teamMonitorDiskAvailable = func(string) (uint64, error) { return teamRecommendedFree + 1, nil }
		teamMonitorReadHealth = func(context.Context, string, time.Time) ([]team.HealthProject, error) {
			if hasBacklog {
				return []team.HealthProject{{Project: "p1", Name: "Demo", Unknown: 1}}, nil
			}
			return []team.HealthProject{{Project: "p1", Name: "Demo"}}, nil
		}
		return collectTeamMonitorReport(context.Background(), home, teamMonitorNow())
	}

	hasIssue := func(rep teamMonitorReport, code string) bool {
		for _, it := range rep.Issues {
			if it.Code == code {
				return true
			}
		}
		return false
	}

	t.Run("match", func(t *testing.T) {
		rep := runCase(t, cliExe, false)
		if rep.ServiceCompatible == nil || !*rep.ServiceCompatible {
			t.Fatalf("expected service_compatible=true, got %v", rep.ServiceCompatible)
		}
		if rep.ExecutableMatch == nil || !*rep.ExecutableMatch {
			t.Fatalf("expected executable_match=true, got %v (cli=%q svc=%q)", rep.ExecutableMatch, rep.Executable, rep.ServiceExecutable)
		}
		if hasIssue(rep, "EXECUTABLE_MISMATCH") {
			t.Fatalf("unexpected EXECUTABLE_MISMATCH: %+v", rep.Issues)
		}
	})

	t.Run("mismatch", func(t *testing.T) {
		rep := runCase(t, otherExe, false)
		if rep.ServiceCompatible == nil || !*rep.ServiceCompatible {
			t.Fatalf("expected service_compatible=true, got %v", rep.ServiceCompatible)
		}
		if rep.ExecutableMatch == nil || *rep.ExecutableMatch {
			t.Fatalf("expected executable_match=false, got %v", rep.ExecutableMatch)
		}
		if !hasIssue(rep, "EXECUTABLE_MISMATCH") {
			t.Fatalf("expected EXECUTABLE_MISMATCH issue, got %+v", rep.Issues)
		}
	})

	t.Run("old_service_without_executable_field", func(t *testing.T) {
		rep := runCase(t, "", false)
		if rep.ServiceCompatible == nil || !*rep.ServiceCompatible {
			t.Fatalf("expected service_compatible=true, got %v", rep.ServiceCompatible)
		}
		if rep.ExecutableMatch != nil || rep.ServiceExecutable != "" {
			t.Fatalf("expected nil executable_match for old service, got match=%v svc=%q", rep.ExecutableMatch, rep.ServiceExecutable)
		}
		if hasIssue(rep, "EXECUTABLE_MISMATCH") {
			t.Fatalf("old service must not emit EXECUTABLE_MISMATCH: %+v", rep.Issues)
		}
	})

	t.Run("backlog_keeps_compatible_and_match", func(t *testing.T) {
		rep := runCase(t, cliExe, true)
		if rep.Healthy {
			t.Fatal("expected backlog report healthy=false")
		}
		if rep.ServiceCompatible == nil || !*rep.ServiceCompatible {
			t.Fatalf("expected service_compatible=true with backlog, got %v", rep.ServiceCompatible)
		}
		if rep.ExecutableMatch == nil || !*rep.ExecutableMatch {
			t.Fatalf("expected executable_match=true with backlog, got %v", rep.ExecutableMatch)
		}
		if hasIssue(rep, "EXECUTABLE_MISMATCH") {
			t.Fatalf("unexpected EXECUTABLE_MISMATCH with backlog: %+v", rep.Issues)
		}
	})
}

func TestGoPromptsArePortableAndIndependentOfExePath(t *testing.T) {
	const proj = "11111111-1111-4111-8111-111111111111"
	const pathA = `C:\A\agentlink.exe`
	const pathB = `D:\Dir With Spaces\中文\agentlink.exe`

	jA := buildDashboardJoinPrompt(pathA, proj, "发布验收")
	jB := buildDashboardJoinPrompt(pathB, proj, "发布验收")
	if jA != jB || strings.Contains(jA, pathA) || strings.Contains(jA, "& '") || !strings.Contains(jA, "runtime-exe.json") {
		t.Fatalf("buildDashboardJoinPrompt not portable:\nA=%s\nB=%s", jA, jB)
	}

	gA := buildDashboardGroupJoinPrompt(pathA, proj, "后端", "buy")
	gB := buildDashboardGroupJoinPrompt(pathB, proj, "后端", "buy")
	if gA != gB || strings.Contains(gA, pathA) || strings.Contains(gA, "& '") || !strings.Contains(gA, "--project "+proj+" --group buy") {
		t.Fatalf("buildDashboardGroupJoinPrompt not portable:\nA=%s\nB=%s", gA, gB)
	}

	bA := buildDashboardHandoffBriefPrompt(pathA, proj, "member-1")
	bB := buildDashboardHandoffBriefPrompt(pathB, proj, "member-1")
	if bA != bB || strings.Contains(bA, pathA) || strings.Contains(bA, "& '") || !strings.Contains(bA, "runtime-exe.json") {
		t.Fatalf("buildDashboardHandoffBriefPrompt not portable")
	}

	cA := buildDashboardClaudeRotatePrompt(pathA, proj, "member-1", "buy")
	cB := buildDashboardClaudeRotatePrompt(pathB, proj, "member-1", "buy")
	if cA != cB || strings.Contains(cA, pathA) || strings.Contains(cA, "& '") || strings.Contains(cA, `"`) || !strings.Contains(cA, "--group buy") {
		t.Fatalf("buildDashboardClaudeRotatePrompt failed portability/quote-free checks:\n%s", cA)
	}

	dA := buildDashboardDesktopRotatePrompt(pathA, proj, "member-1", "codex", "buy", "发布线")
	dB := buildDashboardDesktopRotatePrompt(pathB, proj, "member-1", "codex", "buy", "发布线")
	if dA != dB || strings.Contains(dA, pathA) || strings.Contains(dA, "& '") || !strings.Contains(dA, "--group buy") {
		t.Fatalf("buildDashboardDesktopRotatePrompt not portable")
	}
}
