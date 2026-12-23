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

func TestAGYColdStartHintBoundedPerHeadAndResets(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "team.db")
	store, err := team.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	agyNative := "f3c2f83b-c582-49ce-9398-cbc0def437ca"
	codexNative := "11111111-2222-4333-8444-666666666609"
	cRes, err := store.Do(team.Request{Op: "create", Project: "agy-cs-cap", Platform: "codex", Native: codexNative, Secret: "sec-c", Alias: "pm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(team.Request{Op: "verify", Platform: "codex", Native: codexNative, Secret: "sec-c", Challenge: cRes.Challenge}); err != nil {
		t.Fatal(err)
	}
	jRes, err := store.Do(team.Request{Op: "join", Project: cRes.Project, Platform: "antigravity", Native: agyNative, Secret: "sec-a", Alias: "worker"})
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
	m1, err := store.Do(team.Request{Op: "send", Platform: "codex", Native: codexNative, Secret: "sec-c", Target: "@worker", Route: "agy_sidecar", ID: fmt.Sprintf("%d-cs-1", time.Now().Unix()), MsgType: "task", Text: "first"})
	if err != nil {
		t.Fatal(err)
	}

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET created_at=? WHERE id=?`, time.Now().Unix()-120, m1.ID); err != nil {
		t.Fatal(err)
	}

	keyData, _ := json.Marshal(teamCredential{Secret: "test-sidecar-secret"})
	if err := os.WriteFile(filepath.Join(home, agySidecarKey), keyData, 0600); err != nil {
		t.Fatal(err)
	}

	d := newTeamDispatch(home, store)
	key := strings.ToLower(agyNative)

	// 1. First cold-start hint succeeds and sets count=1.
	h1, err := d.agyClaimForSidecar(true, "sidecar-1")
	if err != nil || h1.State != "HINT" || h1.ID != m1.ID {
		t.Fatalf("expected 1st cold-start HINT, got %+v err=%v", h1, err)
	}
	c1, err := d.agyHintCheck(context.Background(), team.Request{Op: "agy-hint-check", Secret: "test-sidecar-secret", Native: agyNative, ID: h1.ID, Attempt: h1.Attempt})
	if err != nil || c1.State != "START" {
		t.Fatalf("expected 1st START, got %+v err=%v", c1, err)
	}
	ep := d.agy[key]
	if ep == nil || ep.coldStartHintID != m1.ID || ep.coldStartHintCount != 1 {
		t.Fatalf("expected coldStartHintCount=1 for %s, got %+v", m1.ID, ep)
	}

	// 2. Expiring only the 180s busyNoticeCooldown must NOT bypass the 30m coldStart cooldown.
	ep.busyNoticeAt = time.Now().Add(-agyBusyNoticeCooldown - time.Second)
	if suppressed, err := d.agyClaimForSidecar(true, "sidecar-1"); err != nil || suppressed.ID != "" {
		t.Fatalf("expected 30m coldStart cooldown suppression, got %+v err=%v", suppressed, err)
	}

	// 3. After 30m cooldown, 2nd hint succeeds and reaches agyColdStartMaxHints (2).
	ep.coldStartHintAt = time.Now().Add(-agyColdStartHintCooldown - time.Second)
	h2, err := d.agyClaimForSidecar(true, "sidecar-1")
	if err != nil || h2.State != "HINT" || h2.ID != m1.ID {
		t.Fatalf("expected 2nd cold-start HINT, got %+v err=%v", h2, err)
	}
	c2, err := d.agyHintCheck(context.Background(), team.Request{Op: "agy-hint-check", Secret: "test-sidecar-secret", Native: agyNative, ID: h2.ID, Attempt: h2.Attempt})
	if err != nil || c2.State != "START" || ep.coldStartHintCount != agyColdStartMaxHints {
		t.Fatalf("expected 2nd START reaching cap=%d, got %+v count=%d err=%v", agyColdStartMaxHints, c2, ep.coldStartHintCount, err)
	}

	// 4. Past cooldown again, cap=2 permanently suppresses further cold-start hints for m1.
	ep.busyNoticeAt = time.Now().Add(-2 * time.Hour)
	ep.coldStartHintAt = time.Now().Add(-2 * time.Hour)
	if capped, err := d.agyClaimForSidecar(true, "sidecar-1"); err != nil || capped.ID != "" {
		t.Fatalf("expected cap=%d suppression for %s, got %+v err=%v", agyColdStartMaxHints, m1.ID, capped, err)
	}

	// 5. Queue head change resets eligibility and count for the new head.
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='CONSUMED' WHERE id=?`, m1.ID); err != nil {
		t.Fatal(err)
	}
	m2, err := store.Do(team.Request{Op: "send", Platform: "codex", Native: codexNative, Secret: "sec-c", Target: "@worker", Route: "agy_sidecar", ID: fmt.Sprintf("%d-cs-2", time.Now().Unix()), MsgType: "task", Text: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`UPDATE mail_messages SET created_at=? WHERE id=?`, time.Now().Unix()-120, m2.ID); err != nil {
		t.Fatal(err)
	}
	h3, err := d.agyClaimForSidecar(true, "sidecar-1")
	if err != nil || h3.State != "HINT" || h3.ID != m2.ID {
		t.Fatalf("expected cold-start HINT for new queue head %s, got %+v err=%v", m2.ID, h3, err)
	}
	c3, err := d.agyHintCheck(context.Background(), team.Request{Op: "agy-hint-check", Secret: "test-sidecar-secret", Native: agyNative, ID: h3.ID, Attempt: h3.Attempt})
	if err != nil || c3.State != "START" || ep.coldStartHintID != m2.ID || ep.coldStartHintCount != 1 {
		t.Fatalf("expected coldStart counter reset to 1 for %s, got %+v id=%q count=%d err=%v", m2.ID, c3, ep.coldStartHintID, ep.coldStartHintCount, err)
	}

	// 6. Reporting BUSY via agy-event resets the cold-start counter.
	evAt := time.Now().UnixNano()
	if evAt <= ep.eventAt {
		evAt = ep.eventAt + 1
	}
	if _, err := d.agyActivity(context.Background(), team.Request{Op: "agy-event", Platform: "antigravity", Native: agyNative, Secret: "sec-a", State: "BUSY", EventAt: evAt}); err != nil {
		t.Fatalf("agyActivity BUSY failed: %v", err)
	}
	if ep.coldStartHintID != "" || ep.coldStartHintCount != 0 || !ep.coldStartHintAt.IsZero() {
		t.Fatalf("expected BUSY activity to reset coldStartHint state, got id=%q count=%d at=%v", ep.coldStartHintID, ep.coldStartHintCount, ep.coldStartHintAt)
	}
}
