package main

import "testing"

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
