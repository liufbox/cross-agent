package team

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadClaudeChoicesScopesProjectsAndExitStatesReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "choices.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []struct{ id, name string }{{"project-a", "Same"}, {"project-b", "Same"}} {
		if _, err := s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES(?,?, '',1)`, project.id, project.name); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(id, project, native, alias, state string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES(?,?,'claude',?,?, '', '', 'private',?)`, id, project, native, alias, state); err != nil {
			t.Fatal(err)
		}
	}
	insert("a", "project-a", "11111111-1111-1111-1111-111111111111", "worker", "READY")
	insert("b", "project-b", "22222222-2222-2222-2222-222222222222", "worker", "PENDING")
	insert("c", "project-a", "33333333-3333-3333-3333-333333333333", "handoff", "READY")
	insert("d", "project-a", "44444444-4444-4444-4444-444444444444", "left", "READY")
	insert("e", "project-a", "55555555-5555-5555-5555-555555555555", "withdrawn", "PENDING")
	if _, err := s.db.Exec(`INSERT INTO member_exits(member_id,project,state,started_at) VALUES('c','project-a','HANDOFF',1),('d','project-a','LEFT',2),('e','project-a','WITHDRAWN',3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,role,peer,secret,state) VALUES('retired','project-a','claude','retired:old','retired','','','private','READY')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	choices, err := ReadClaudeChoices(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(choices) != 3 {
		t.Fatalf("expected two same-name project choices and handoff, got %+v", choices)
	}
	want := []ClaudeChoice{
		{Project: "project-a", Name: "Same", Alias: "handoff", State: "HANDOFF", Member: "c", Native: "33333333-3333-3333-3333-333333333333"},
		{Project: "project-a", Name: "Same", Alias: "worker", State: "READY", Member: "a", Native: "11111111-1111-1111-1111-111111111111"},
		{Project: "project-b", Name: "Same", Alias: "worker", State: "PENDING", Member: "b", Native: "22222222-2222-2222-2222-222222222222"},
	}
	for i := range want {
		if choices[i] != want[i] {
			t.Fatalf("choice[%d]=%+v, want %+v", i, choices[i], want[i])
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("read-only query modified the database")
	}
}

func TestReadClaudeChoicesSupportsOldDatabaseWithoutExitTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO projects(id,name,main_id,version) VALUES('p','P','',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO members(id,project,platform,native,alias,secret,state) VALUES('m','p','claude','11111111-1111-1111-1111-111111111111','a','secret','READY')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE member_exits`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	choices, err := ReadClaudeChoices(context.Background(), path)
	if err != nil || len(choices) != 1 || choices[0].State != "READY" {
		t.Fatalf("old database choices=%+v err=%v", choices, err)
	}
}
