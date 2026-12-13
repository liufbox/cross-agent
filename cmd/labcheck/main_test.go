package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRunSummarizesInspectInput(t *testing.T) {
	input := `{"bindings":[{"platform":"codex","state":"MAIN"},{"platform":"claude","state":"PENDING"},{"platform":"other","state":"READY"}],"messages":[{"acked":true,"result":"OK"},{"acked":false,"result":"UNKNOWN"},{"acked":false,"result":"FAILED"}]}`
	want := summary{
		Members:        3,
		Codex:          1,
		Claude:         1,
		Controllers:    1,
		PendingMembers: 1,
		Messages:       3,
		Acked:          1,
		Unacked:        2,
		Unknown:        1,
		OK:             false,
	}
	assertRunSummary(t, input, want)
}

func TestRunAcceptsEmptyArrays(t *testing.T) {
	assertRunSummary(t, `{"bindings":[],"messages":[]}`, summary{})
}

func TestRunCLIHelpDoesNotReadInput(t *testing.T) {
	for _, arg := range []string{"-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			var output, stderr bytes.Buffer
			code := runCLI([]string{arg}, panicReader{}, &output, &stderr)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			if !strings.Contains(output.String(), "stdin") || !strings.Contains(output.String(), "ok is true") {
				t.Fatalf("help omits input or ok description: %q", output.String())
			}
			for _, field := range []string{"members", "codex", "claude", "controllers", "pending_members", "messages", "acked", "unacked", "unknown", "ok"} {
				if !strings.Contains(output.String(), field) {
					t.Errorf("help omits output field %q", field)
				}
			}
			if stderr.Len() != 0 {
				t.Fatalf("help wrote stderr: %q", stderr.String())
			}
		})
	}
}

func TestRunCLIRejectsUnknownArgumentsWithoutReadingInput(t *testing.T) {
	var output, stderr bytes.Buffer
	if code := runCLI([]string{"--bad"}, panicReader{}, &output, &stderr); code == 0 {
		t.Fatal("unknown argument returned success")
	}
	if output.Len() != 0 {
		t.Fatalf("unknown argument wrote stdout: %q", output.String())
	}
	if stderr.Len() == 0 {
		t.Fatal("unknown argument did not report an error")
	}
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) {
	panic("input should not be read")
}

func TestRunReportsControllerCountAndPendingMembers(t *testing.T) {
	input := `{"bindings":[{"platform":"codex","state":"MAIN"},{"platform":"claude","state":"MAIN"},{"platform":"other","state":"PENDING"}],"messages":[]}`
	want := summary{Members: 3, Codex: 1, Claude: 1, Controllers: 2, PendingMembers: 1}
	assertRunSummary(t, input, want)
}

func TestRunCountsUnknownOnlyAmongUnackedMessages(t *testing.T) {
	input := `{"bindings":[{"platform":"other","state":"READY"}],"messages":[{"acked":false,"result":"UNKNOWN"},{"acked":true,"result":"UNKNOWN"},{"acked":false,"result":"OK"}]}`
	want := summary{Members: 1, Messages: 3, Acked: 1, Unacked: 2, Unknown: 1}
	assertRunSummary(t, input, want)
}

func TestRunIgnoresAdditionalSensitiveFields(t *testing.T) {
	input := `{"bindings":[{"platform":"codex","state":"MAIN","identifier":"secret-binding","token":"secret-token"}],"messages":[{"acked":true,"result":"OK","body":"private-body","credential":"secret-credential"}],"private":"top-level-secret"}`
	want := summary{Members: 1, Codex: 1, Controllers: 1, Messages: 1, Acked: 1, OK: true}
	var output bytes.Buffer
	if err := run(strings.NewReader(input), &output); err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	assertOutputSummary(t, output.String(), want)
	for _, secret := range []string{"secret-binding", "secret-token", "private-body", "secret-credential", "top-level-secret"} {
		if strings.Contains(output.String(), secret) {
			t.Errorf("output leaked %q: %s", secret, output.String())
		}
	}
}

func TestRunRejectsInvalidDocumentsWithoutOutput(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "invalid JSON", input: `{"bindings":[],`},
		{name: "trailing JSON value", input: `{"bindings":[],"messages":[]} {}`},
		{name: "missing bindings", input: `{"messages":[]}`},
		{name: "missing messages", input: `{"bindings":[]}`},
		{name: "bindings is not an array", input: `{"bindings":{},"messages":[]}`},
		{name: "messages is not an array", input: `{"bindings":[],"messages":{}}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := run(strings.NewReader(test.input), &output); err == nil {
				t.Fatal("run returned nil error")
			}
			if output.Len() != 0 {
				t.Fatalf("run wrote output on error: %q", output.String())
			}
		})
	}
}

func assertRunSummary(t *testing.T, input string, want summary) {
	t.Helper()
	var output bytes.Buffer
	if err := run(strings.NewReader(input), &output); err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	assertOutputSummary(t, output.String(), want)
}

func assertOutputSummary(t *testing.T, output string, want summary) {
	t.Helper()
	if !strings.HasSuffix(output, "\n") || strings.Count(output, "\n") != 1 {
		t.Fatalf("output must be one JSON line, got %q", output)
	}
	var got summary
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("output is not JSON: %v; output=%q", err, output)
	}
	if got != want {
		t.Fatalf("unexpected summary: got %+v, want %+v", got, want)
	}
}
