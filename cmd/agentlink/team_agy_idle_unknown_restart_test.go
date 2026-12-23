package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
	_ "modernc.org/sqlite"
)

func TestAGYClaimRestartsUnknownHeadRecoveryWhenAbsentFromMap(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	agyNative := "f3c2f83b-c582-49ce-9398-cbc0def437c9"
	codexNative := "11111111-2222-4333-8444-666666666602"
	cRes, err := store.Do(team.Request{Op: "create", Project: "agy-unk-restart", Platform: "codex", Native: codexNative, Secret: "sec-c", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: codexNative, Secret: "sec-c", Challenge: cRes.Challenge}); err != nil {
		t.Fatal(err)
	}
	jRes, err := store.Do(team.Request{Op: "join", Project: cRes.Project, Platform: "antigravity", Native: agyNative, Secret: "sec-a", Alias: "member-20"})
	if err != nil {
		t.Fatal(err)
	}
	ctrlID, err := store.BeginAGYChallenge(jRes.Self.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctrlMsg, err := store.Do(team.Request{Op: "inbox", Platform: "antigravity", Native: agyNative, Secret: "sec-a", ID: ctrlID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "antigravity", Native: agyNative, Secret: "sec-a", Challenge: ctrlMsg.Challenge}); err != nil {
		t.Fatal(err)
	}
	m1, err := store.Do(team.Request{Op: "send", Platform: "codex", Native: codexNative, Secret: "sec-c", Target: "@member-20", Route: "agy_sidecar", ID: fmt.Sprintf("%d-unk-1", time.Now().Unix()), MsgType: "task", Text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "send", Platform: "codex", Native: codexNative, Secret: "sec-c", Target: "@member-20", Route: "agy_sidecar", ID: fmt.Sprintf("%d-unk-2", time.Now().Unix()), MsgType: "task", Text: "second"}); err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='SERVICE_RESTART',unknown_at=?,claim_until=0 WHERE id=?`, time.Now().Unix()-120, m1.ID); err != nil {
		t.Fatal(err)
	}

	// Simulate fresh teamDispatch after service restart where member-20 is NOT in d.agy.
	d := newTeamDispatch(home, store)
	if len(d.agy) != 0 {
		t.Fatalf("expected empty d.agy after simulated restart, got %d", len(d.agy))
	}

	resp, err := d.agyClaimForSidecar(true, "sidecar-1")
	if err != nil {
		t.Fatal(err)
	}
	if resp.State != "HINT" || resp.UnknownID != m1.ID || resp.ID != m1.ID || !strings.EqualFold(resp.Peer, agyNative) {
		t.Fatalf("expected HINT for UNKNOWN head after restart, got %+v", resp)
	}
	ep := d.agy[strings.ToLower(agyNative)]
	if ep == nil || ep.hint == nil || !ep.hint.idleUnknown {
		t.Fatalf("expected d.agy endpoint populated with idleUnknown hint, got %+v", ep)
	}
	keyData, _ := json.Marshal(teamCredential{Secret: "test-sidecar-secret"})
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), keyData, 0600); err != nil {
		t.Fatal(err)
	}
	checkResp, err := d.agyHintCheck(context.Background(), team.Request{Op: "agy-hint-check", Secret: "test-sidecar-secret", Native: agyNative, ID: resp.ID, Attempt: resp.Attempt})
	if err != nil || checkResp.State != "START" {
		t.Fatalf("expected agyHintCheck START for cold-start UNKNOWN head, got resp=%+v err=%v", checkResp, err)
	}
}
