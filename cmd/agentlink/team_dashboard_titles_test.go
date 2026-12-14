package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanTeamSessionName(t *testing.T) {
	if got := cleanTeamSessionName("  Alpha\n\u202eBeta\t "); got != "Alpha Beta" {
		t.Fatalf("cleaned title = %q", got)
	}
	if got := cleanTeamSessionName("11111111-2222-4333-8444-abcdefabcdef"); got != "" {
		t.Fatalf("UUID title was retained: %q", got)
	}
	long := make([]rune, 140)
	for i := range long {
		long[i] = 'x'
	}
	if got := cleanTeamSessionName(string(long)); len([]rune(got)) != 128 {
		t.Fatalf("title length = %d, want 128", len([]rune(got)))
	}
}

func TestExactTeamSessionNameRejectsLossyDisplayCleaning(t *testing.T) {
	if got := exactTeamSessionName("  PM  "); got != "PM" {
		t.Fatalf("trim-only title should remain exact: %q", got)
	}
	for _, raw := range []string{
		"Alpha\nBeta",
		"Alpha\u202eBeta",
		"title  with  repeated spaces",
		"PM 11111111-2222-4333-8444-abcdefabcdef",
		strings.Repeat("x", 129),
	} {
		if got := exactTeamSessionName(raw); got != "" {
			t.Errorf("lossily cleaned title %q became exact %q", raw, got)
		}
	}
}

func TestReadTeamCodexTitlesUsesLatestAndHonorsClearing(t *testing.T) {
	home := t.TempDir()
	oldHome := os.Getenv("CODEX_HOME")
	if err := os.Setenv("CODEX_HOME", home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Setenv("CODEX_HOME", oldHome) })
	index := filepath.Join(home, "session_index.jsonl")
	data := `{"id":"11111111-2222-4333-8444-abcdefabcdef","thread_name":"old","updated_at":"2026-01-01T00:00:00Z"}` + "\n" +
		`broken` + "\n" +
		`{"id":"11111111-2222-4333-8444-ABCDEFABCDEF","thread_name":"new","updated_at":"2026-01-02T00:00:00Z"}` + "\n" +
		`{"id":"22222222-2222-4333-8444-abcdefabcdef","thread_name":"foreign"}` + "\n" +
		`{"id":"11111111-2222-4333-8444-abcdefabcdef","thread_name":"","updated_at":"2026-01-03T00:00:00Z"}` + "\n"
	if err := os.WriteFile(index, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	titles := readTeamCodexTitles(map[string]struct{}{
		"11111111-2222-4333-8444-abcdefabcdef": {},
		"22222222-2222-4333-8444-abcdefabcdef": {},
	})
	if got := cleanTeamSessionName(titles["11111111-2222-4333-8444-abcdefabcdef"]); got != "" {
		t.Fatalf("cleared title fell back to older name: %q", got)
	}
	if titles["22222222-2222-4333-8444-abcdefabcdef"] != "foreign" {
		t.Fatalf("other indexed title missing: %#v", titles)
	}
}

func TestReadTeamCodexTitlesKeepsExactTailBoundaryAndSkipsOversizedLines(t *testing.T) {
	home := t.TempDir()
	oldHome := os.Getenv("CODEX_HOME")
	if err := os.Setenv("CODEX_HOME", home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Setenv("CODEX_HOME", oldHome) })
	id := "33333333-2222-4333-8444-abcdefabcdef"
	row := `{"id":"` + id + `","thread_name":"boundary","updated_at":"2026-01-02T00:00:00.123456789Z"}` + "\n"
	tailID := "66666666-2222-4333-8444-abcdefabcdef"
	tailRow := `{"id":"` + tailID + `","thread_name":"after long line"}` + "\n"
	prefix := strings.Repeat("p", 99) + "\n"
	data := prefix + row + strings.Repeat("x", teamTitleIndexMaxBytes-len(row)-len(tailRow)-1) + "\n" + tailRow
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	titles := readTeamCodexTitles(map[string]struct{}{id: {}, tailID: {}})
	if titles[id] != "boundary" || titles[tailID] != "after long line" {
		t.Fatalf("title at tail boundary or after oversized line was lost: %#v", titles)
	}
}

func TestReadTeamCodexTitlesRetainsRFC3339NanoOrderingAndRequestedIDsOnly(t *testing.T) {
	home := t.TempDir()
	oldHome := os.Getenv("CODEX_HOME")
	if err := os.Setenv("CODEX_HOME", home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Setenv("CODEX_HOME", oldHome) })
	id := "44444444-2222-4333-8444-abcdefabcdef"
	other := "55555555-2222-4333-8444-abcdefabcdef"
	data := `{"id":"` + id + `","thread_name":"later","updated_at":"2026-01-02T00:00:00.000000002Z"}` + "\n" +
		`{"id":"` + id + `","thread_name":"earlier","updated_at":"2026-01-02T00:00:00.000000001Z"}` + "\n" +
		`{"id":"` + other + `","thread_name":"not requested"}` + "\n"
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	titles := readTeamCodexTitles(map[string]struct{}{id: {}})
	if len(titles) != 1 || titles[id] != "later" {
		t.Fatalf("unexpected filtered titles: %#v", titles)
	}
}
