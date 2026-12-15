package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"agentlink/internal/team"
)

func TestTeamClaudeChoicesWhitelistAndCredentialStat(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	s, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	projectID := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	nativeID := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES(?,?, '',1)`, projectID, "Project"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('member',?,'claude',?,'worker','','peer-name','must-not-leak','READY')`, projectID, nativeID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	credentialPath, err := teamCredentialPath(home, "claude", nativeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(credentialPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte("sensitive credential body"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := writeTeamClaudeChoices(context.Background(), home, &output); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || len(decoded["choices"]) == 0 {
		t.Fatalf("unexpected output envelope: %s", output.String())
	}
	var choices []map[string]json.RawMessage
	if err := json.Unmarshal(decoded["choices"], &choices); err != nil || len(choices) != 1 {
		t.Fatalf("unexpected choices: %s err=%v", output.String(), err)
	}
	wantFields := map[string]bool{"project": true, "name": true, "alias": true, "title": true, "state": true, "member": true, "session_key": true}
	if len(choices[0]) != len(wantFields) {
		t.Fatalf("output fields=%v", choices[0])
	}
	for key := range choices[0] {
		if !wantFields[key] {
			t.Fatalf("unexpected output field %q", key)
		}
	}
	if bytes.Contains(output.Bytes(), []byte(nativeID)) || bytes.Contains(output.Bytes(), []byte("must-not-leak")) || bytes.Contains(output.Bytes(), []byte(credentialPath)) || bytes.Contains(output.Bytes(), []byte("peer-name")) {
		t.Fatalf("sensitive local data leaked: %s", output.String())
	}
	digest := sha256.Sum256([]byte(nativeID))
	wantKey := hex.EncodeToString(digest[:])
	var gotKey string
	if err := json.Unmarshal(choices[0]["session_key"], &gotKey); err != nil || gotKey != wantKey {
		t.Fatalf("session_key=%q err=%v, want %q", gotKey, err, wantKey)
	}
	if err := os.Remove(credentialPath); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := writeTeamClaudeChoices(context.Background(), home, &output); err != nil {
		t.Fatal(err)
	}
	if output.String() != "{\"choices\":[]}\n" {
		t.Fatalf("missing credential should yield empty choices, got %q", output.String())
	}
}

func TestTeamClaudeChoicesMissingDatabaseDoesNotCreateFile(t *testing.T) {
	home := t.TempDir()
	var output bytes.Buffer
	err := writeTeamClaudeChoices(context.Background(), home, &output)
	if err == nil || output.Len() != 0 {
		t.Fatalf("missing DB result err=%v output=%q", err, output.String())
	}
	if _, err := os.Stat(filepath.Join(home, "team.db")); !os.IsNotExist(err) {
		t.Fatalf("missing DB was created, stat err=%v", err)
	}
}

func TestTeamClaudeChoicesRejectsExtraArguments(t *testing.T) {
	c := &command{stdout: &bytes.Buffer{}}
	if err := c.team(context.Background(), []string{"claude-choices", "extra"}); err == nil {
		t.Fatal("extra argument accepted")
	}
}
