package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agentlink/internal/team"
)

func TestFormatCLIInvoke(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"windows", `F:\code\cross-agent\bin\team\agentlink.exe`, `& 'F:\code\cross-agent\bin\team\agentlink.exe'`},
		{"windows-quote", `C:\Bob's\agentlink.exe`, `& 'C:\Bob''s\agentlink.exe'`},
		{"darwin", `/Users/alice/Applications/AgentLink/bin/team/agentlink`, `'/Users/alice/Applications/AgentLink/bin/team/agentlink'`},
		{"darwin-quote", `/Users/o'brien/AgentLink/agentlink`, `'/Users/o'\''brien/AgentLink/agentlink'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatCLIInvoke(tc.in); got != tc.want {
				t.Fatalf("formatCLIInvoke(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestFormatCLIInvokeWithHomeAndPrompts(t *testing.T) {
	if got := formatCLIInvokeWithHome(`/Users/o'brien/Library/Application Support/AgentLink/team`, `/Users/o'brien/AgentLink/agentlink`); !strings.HasPrefix(got, `AGENTLINK_HOME='/Users/o'\''brien/`) || !strings.HasSuffix(got, `'/Users/o'\''brien/AgentLink/agentlink'`) {
		t.Fatalf("unexpected POSIX invoke with home: %q", got)
	}
	if got := formatCLIInvokeWithHome(`C:\Bob's\team`, `C:\Bob's\agentlink.exe`); got != `$env:AGENTLINK_HOME = 'C:\Bob''s\team'; & 'C:\Bob''s\agentlink.exe'` {
		t.Fatalf("unexpected Windows invoke with home: %q", got)
	}

	posixPrompt := buildDashboardJoinPrompt("/Users/alice/Applications/AgentLink/bin/team/agentlink", "11111111-1111-4111-8111-111111111111", "开发")
	if !strings.Contains(posixPrompt, "'/Users/alice/Applications/AgentLink/bin/team/agentlink' team join --project 11111111-1111-4111-8111-111111111111") || strings.Contains(posixPrompt, "& '/Users/alice") {
		t.Fatalf("unexpected POSIX join prompt: %q", posixPrompt)
	}

	if runtime.GOOS != "windows" {
		ptr, err := agyCommandPointer("/Users/alice/AgentLink/agentlink", "11111111-1111-4111-8111-111111111111", "inbox")
		if err != nil || ptr != "'/Users/alice/AgentLink/agentlink' team inbox --id 11111111-1111-4111-8111-111111111111" {
			t.Fatalf("unexpected POSIX agy pointer: %q err=%v", ptr, err)
		}

		sched, err := agyBusyScheduleCommand("/Users/alice/AgentLink/agentlink", "/Users/alice/team", team.Response{
			Window:          "22222222-2222-4222-8222-222222222222",
			ChecksRemaining: 5,
			ExpiresAt:       1800000000,
		})
		if err != nil || !strings.Contains(sched, "在 终端 中用") || !strings.Contains(sched, "AGENTLINK_HOME='/Users/alice/team' '/Users/alice/AgentLink/agentlink' team busy-notify --check") {
			t.Fatalf("unexpected POSIX busy schedule command: %q err=%v", sched, err)
		}
	}
}

func TestBuildStartTeamClaudeBashArgs(t *testing.T) {
	args := buildStartTeamClaudeBashArgs(
		"/Users/alice/AgentLink/scripts/start-team-claude.sh",
		"/Users/alice/AgentLink/bin/team/agentlink",
		"/Users/alice/repo",
		"11111111-1111-4111-8111-111111111111",
		"proj · dev",
		"22222222-2222-4222-8222-222222222222",
		"dev",
		"hello\nworld",
		[]string{"--model", "opus"},
		false,
	)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"/Users/alice/AgentLink/scripts/start-team-claude.sh",
		"--exe /Users/alice/AgentLink/bin/team/agentlink",
		"--directory /Users/alice/repo",
		"--project 11111111-1111-4111-8111-111111111111",
		"--window-title proj · dev",
		"--session-name dev",
		"--initial-prompt hello world",
		"--extra-arg --model --extra-arg opus",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in bash args: %q", want, joined)
		}
	}
	if strings.Contains(joined, "--session 22222222") {
		t.Fatalf("new session must not pass --session: %q", joined)
	}

	resumeArgs := buildStartTeamClaudeBashArgs(
		"/Users/alice/AgentLink/scripts/start-team-claude.sh",
		"/Users/alice/AgentLink/bin/team/agentlink",
		"/Users/alice/repo",
		"11111111-1111-4111-8111-111111111111",
		"proj · dev",
		"22222222-2222-4222-8222-222222222222",
		"dev",
		"ignored",
		nil,
		true,
	)
	rJoined := strings.Join(resumeArgs, " ")
	if !strings.Contains(rJoined, "--session 22222222-2222-4222-8222-222222222222") || strings.Contains(rJoined, "--initial-prompt") {
		t.Fatalf("unexpected resume bash args: %q", rJoined)
	}

	// Verify POSIX single quote helper for paths containing quotes.
	tmp := t.TempDir()
	q := quotePOSIXLiteral(filepath.Join(tmp, "repo's"))
	if !strings.Contains(q, `repo'\''s`) {
		t.Fatalf("quotePOSIXLiteral failed: %q", q)
	}
	_ = os.ErrNotExist
}
