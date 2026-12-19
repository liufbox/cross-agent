package team

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type transferFixture struct {
	store  *Store
	main   Response
	worker Response
}

func newTransferFixture(t *testing.T, name string) transferFixture {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), name+".db"))
	if err != nil {
		t.Fatal(err)
	}
	main, err := store.Do(Request{Op: "create", Project: name, Platform: "codex", Native: "main-native", Secret: "main-secret"})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	worker, err := store.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	return transferFixture{store: store, main: main, worker: worker}
}

func mainRequest(fixture transferFixture, op string) Request {
	return Request{Op: op, Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret"}
}

func workerRequest(fixture transferFixture, op string) Request {
	return Request{Op: op, Project: fixture.main.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret"}
}

func TestMemberTransferPreservesMailAndRejoinIsolation(t *testing.T) {
	fixture := newTransferFixture(t, "transfer")
	defer fixture.store.Close()
	incoming, err := fixture.store.Do(Request{Op: "send", Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", ID: fmt.Sprintf("%d-incoming", time.Now().Unix()), Target: "@worker", Route: "center", Text: "private incoming body"})
	if err != nil {
		t.Fatal(err)
	}
	outgoing, err := fixture.store.Do(Request{Op: "send", Project: fixture.main.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret", ID: fmt.Sprintf("%d-outgoing", time.Now().Unix()), Target: "@" + fixture.main.Self.Alias, Route: "center", Text: "private outgoing body"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.db.Exec(`UPDATE mail_messages SET state='ACKED',acked_at=unixepoch() WHERE id=?`, outgoing.ID); err != nil {
		t.Fatal(err)
	}
	begin := workerRequest(fixture, "leave")
	begin.State, begin.ID, begin.Limit = "begin", fixture.worker.Self.ID, int(mustVersion(t, fixture.store, fixture.main.Project))
	if _, err := fixture.store.Do(begin); err != nil {
		t.Fatal(err)
	}
	finish := workerRequest(fixture, "leave")
	finish.State, finish.ID, finish.Limit = "finish", fixture.worker.Self.ID, int(mustVersion(t, fixture.store, fixture.main.Project))
	blocked, err := fixture.store.Do(finish)
	if err != nil || blocked.State != "BLOCKED" || blocked.Counts["incoming"] != 1 || blocked.Counts["outgoing"] != 1 {
		t.Fatalf("old finish semantics changed: %+v %v", blocked, err)
	}
	transfer := workerRequest(fixture, "leave")
	transfer.State, transfer.ID, transfer.Limit = "transfer", fixture.worker.Self.ID, int(mustVersion(t, fixture.store, fixture.main.Project))
	left, err := fixture.store.Do(transfer)
	if err != nil || left.State != "LEFT" || left.Counts["incoming"] != 1 || left.Counts["outgoing"] != 1 {
		t.Fatalf("transfer=%+v %v", left, err)
	}
	var senderID, targetID, state, text string
	if err := fixture.store.db.QueryRow(`SELECT sender_id,target_id,state,text FROM mail_messages WHERE id=?`, incoming.ID).Scan(&senderID, &targetID, &state, &text); err != nil {
		t.Fatal(err)
	}
	if senderID != fixture.main.Self.ID || targetID != fixture.worker.Self.ID || state != "QUEUED" || text != "private incoming body" {
		t.Fatalf("transfer rewrote original mail: sender=%s target=%s state=%s text=%q", senderID, targetID, state, text)
	}
	if _, err := fixture.store.Do(workerRequest(fixture, "whoami")); err == nil {
		t.Fatal("old identity still authenticates after transfer")
	}
	if _, err := fixture.store.Do(Request{Op: "join", Project: fixture.main.Project, Platform: "claude", Native: "other-native", Secret: "worker-secret"}); !errors.Is(err, ErrRetiredCredential) {
		t.Fatalf("retired credential error=%v", err)
	}

	historyRequest := mainRequest(fixture, "departures")
	history, err := fixture.store.Do(historyRequest)
	if err != nil || len(history.Departures) != 1 {
		t.Fatalf("departures=%+v %v", history, err)
	}
	departure := history.Departures[0]
	if departure.Kind != "TRANSFER" || departure.ActorID != fixture.worker.Self.ID || departure.MainID != fixture.main.Self.ID || departure.Incoming != 1 || departure.Outgoing != 1 || len(departure.Messages) != 2 {
		t.Fatalf("departure audit=%+v", departure)
	}
	encoded, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private incoming body", "private outgoing body", "worker-native", "main-native", "worker-secret", "main-secret", "challenge"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("departures leaked %q: %s", private, encoded)
		}
	}
	workerHistory := workerRequest(fixture, "departures")
	workerHistory.Platform, workerHistory.Native, workerHistory.Secret = "claude", "worker-native", "worker-secret"
	if _, err := fixture.store.Do(workerHistory); err == nil {
		t.Fatal("exited non-main read departure history")
	}

	rejoined, err := fixture.store.Do(Request{Op: "join", Project: fixture.main.Project, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if rejoined.Self.ID == fixture.worker.Self.ID {
		t.Fatal("rejoin reused the exited member ID")
	}
	if _, err := fixture.store.Do(Request{Op: "verify", Project: fixture.main.Project, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret", Challenge: rejoined.Challenge}); err != nil {
		t.Fatal(err)
	}
	next, err := fixture.store.Do(Request{Op: "next", Project: fixture.main.Project, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret"})
	if err != nil || len(next.Messages) != 0 {
		t.Fatalf("old pending mail reached new identity: %+v %v", next, err)
	}

	successor, err := fixture.store.Do(Request{Op: "join", Project: fixture.main.Project, Platform: "codex", Native: "successor-native", Secret: "successor-secret", Alias: "successor"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.Do(Request{Op: "verify", Project: fixture.main.Project, Platform: "codex", Native: "successor-native", Secret: "successor-secret", Challenge: successor.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.SetMain(fixture.main.Project, "@successor", mustVersion(t, fixture.store, fixture.main.Project)); err != nil {
		t.Fatal(err)
	}
	successorHistory, err := fixture.store.Do(Request{Op: "departures", Project: fixture.main.Project, Platform: "codex", Native: "successor-native", Secret: "successor-secret"})
	if err != nil || len(successorHistory.Departures) != 1 || successorHistory.Departures[0].MainID != successor.Self.ID {
		t.Fatalf("follow-up main did not move with current role: %+v %v", successorHistory, err)
	}
	if _, err := fixture.store.Do(historyRequest); err == nil {
		t.Fatal("former main retained departure history permission")
	}
}

func TestMemberTransferRejectsActiveLeaseAndConcurrentReplay(t *testing.T) {
	fixture := newTransferFixture(t, "transfer-lease")
	defer fixture.store.Close()
	sent, err := fixture.store.Do(Request{Op: "send", Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", ID: fmt.Sprintf("%d-lease", time.Now().Unix()), Target: "@worker", Route: "center", Text: "lease body"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.db.Exec(`UPDATE mail_messages SET state='CLAIMED',claim_until=? WHERE id=?`, time.Now().Add(time.Hour).Unix(), sent.ID); err != nil {
		t.Fatal(err)
	}
	transfer := workerRequest(fixture, "leave")
	transfer.State, transfer.ID, transfer.Limit = "transfer", fixture.worker.Self.ID, int(mustVersion(t, fixture.store, fixture.main.Project))
	blocked, err := fixture.store.Do(transfer)
	if err != nil || blocked.State != "BLOCKED" || blocked.Counts["active_leases"] != 1 {
		t.Fatalf("active lease did not block transfer: %+v %v", blocked, err)
	}
	if _, err := fixture.store.db.Exec(`UPDATE mail_messages SET state='UNKNOWN',claim_until=0,unknown_at=unixepoch() WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	transfer.Limit = int(mustVersion(t, fixture.store, fixture.main.Project))
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	for range 2 {
		go func() {
			defer wait.Done()
			<-start
			_, err := fixture.store.Do(transfer)
			outcomes <- err
		}()
	}
	close(start)
	wait.Wait()
	close(outcomes)
	successes := 0
	for err := range outcomes {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent transfer successes=%d, want 1", successes)
	}
}

func TestMemberTransferRejectsPendingMainWithReadyPositiveControl(t *testing.T) {
	fixture := newTransferFixture(t, "transfer-pending-main")
	defer fixture.store.Close()
	if _, err := fixture.store.Do(Request{Op: "send", Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", ID: fmt.Sprintf("%d-pending-main", time.Now().Unix()), Target: "@worker", Route: "center", Text: "unsettled"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.db.Exec(`UPDATE members SET state='PENDING' WHERE id=?`, fixture.main.Self.ID); err != nil {
		t.Fatal(err)
	}
	transfer := workerRequest(fixture, "leave")
	transfer.State, transfer.ID, transfer.Limit = "transfer", fixture.worker.Self.ID, int(mustVersion(t, fixture.store, fixture.main.Project))
	if _, err := fixture.store.Do(transfer); err == nil || !strings.Contains(err.Error(), "READY current main") {
		t.Fatalf("PENDING main was accepted as transfer recipient: %v", err)
	}
	var exitState string
	if err := fixture.store.db.QueryRow(`SELECT COALESCE((SELECT state FROM member_exits WHERE member_id=?),'')`, fixture.worker.Self.ID).Scan(&exitState); err != nil {
		t.Fatal(err)
	}
	if exitState != "" || mustVersion(t, fixture.store, fixture.main.Project) != int64(transfer.Limit) {
		t.Fatalf("rejected transfer changed lifecycle: state=%q version=%d", exitState, mustVersion(t, fixture.store, fixture.main.Project))
	}
	if _, err := fixture.store.db.Exec(`UPDATE members SET state='READY' WHERE id=?`, fixture.main.Self.ID); err != nil {
		t.Fatal(err)
	}
	left, err := fixture.store.Do(transfer)
	if err != nil || left.State != "LEFT" {
		t.Fatalf("READY main positive control failed: %+v %v", left, err)
	}
}

func TestMemberTransferDepartureMessageCursorStartsAtZero(t *testing.T) {
	fixture := newTransferFixture(t, "transfer-message-cursor")
	defer fixture.store.Close()
	second, err := fixture.store.Do(Request{Op: "join", Project: fixture.main.Project, Platform: "claude", Native: "second-native", Secret: "second-secret", Alias: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.Do(Request{Op: "verify", Project: fixture.main.Project, Platform: "claude", Native: "second-native", Secret: "second-secret", Challenge: second.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.Do(Request{Op: "leave", Project: fixture.main.Project, Platform: "claude", Native: "second-native", Secret: "second-secret", State: "finish", ID: second.Self.ID, Limit: int(mustVersion(t, fixture.store, fixture.main.Project))}); err != nil {
		t.Fatal(err)
	}
	messageIDs := make([]string, 0, 2)
	for _, suffix := range []string{"first", "second"} {
		sent, err := fixture.store.Do(Request{Op: "send", Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", ID: fmt.Sprintf("%d-%s", time.Now().Unix(), suffix), Target: "@worker", Route: "center", Text: "private"})
		if err != nil {
			t.Fatal(err)
		}
		messageIDs = append(messageIDs, sent.ID)
	}
	if _, err := fixture.store.Do(Request{Op: "leave", Project: fixture.main.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret", State: "transfer", ID: fixture.worker.Self.ID, Limit: int(mustVersion(t, fixture.store, fixture.main.Project))}); err != nil {
		t.Fatal(err)
	}
	list, err := fixture.store.Do(Request{Op: "departures", Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", Limit: 1})
	if err != nil || list.Cursor == "" {
		t.Fatalf("member list did not return its own cursor: %+v %v", list, err)
	}
	focusedRequest := mainRequest(fixture, "departures")
	focusedRequest.ID, focusedRequest.Limit = fixture.worker.Self.ID, 1
	firstPage, err := fixture.store.Do(focusedRequest)
	if err != nil || firstPage.Cursor != "" || len(firstPage.Departures) != 1 || len(firstPage.Departures[0].Messages) != 1 {
		t.Fatalf("focused first page=%+v %v", firstPage, err)
	}
	firstDeparture := firstPage.Departures[0]
	if firstDeparture.Messages[0].MessageID != messageIDs[0] || firstDeparture.MessageCursor != "1" || !firstDeparture.MessagesTruncated {
		t.Fatalf("focused query did not start at message offset zero: %+v", firstDeparture)
	}
	focusedRequest.Cursor = firstDeparture.MessageCursor
	secondPage, err := fixture.store.Do(focusedRequest)
	if err != nil || len(secondPage.Departures) != 1 || len(secondPage.Departures[0].Messages) != 1 || secondPage.Departures[0].Messages[0].MessageID != messageIDs[1] || secondPage.Departures[0].MessageCursor != "" {
		t.Fatalf("focused continuation=%+v %v", secondPage, err)
	}
	denied := workerRequest(fixture, "departures")
	denied.ID, denied.Limit = fixture.worker.Self.ID, 1
	if _, err := fixture.store.Do(denied); err == nil {
		t.Fatal("exited member read departure message metadata")
	}
}

func TestMemberRemoveRequiresCurrentMainAndRecordsOperator(t *testing.T) {
	fixture := newTransferFixture(t, "remove")
	defer fixture.store.Close()
	preview := mainRequest(fixture, "remove")
	preview.Target = "@worker"
	previewResponse, err := fixture.store.Do(preview)
	if err != nil || previewResponse.State != "PREVIEW" || previewResponse.Target != fixture.worker.Self.ID {
		t.Fatalf("remove preview=%+v %v", previewResponse, err)
	}
	notMain := workerRequest(fixture, "remove")
	notMain.Target = "@worker"
	if _, err := fixture.store.Do(notMain); err == nil {
		t.Fatal("ordinary member previewed removal")
	}
	remove := preview
	remove.ID, remove.Limit, remove.AdminSecret = fixture.worker.Self.ID, int(previewResponse.Version)+1, "admin-secret"
	if _, err := fixture.store.Do(remove); err == nil {
		t.Fatal("stale removal version accepted")
	}
	sent, err := fixture.store.Do(Request{Op: "send", Project: fixture.main.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", ID: fmt.Sprintf("%d-remove-lease", time.Now().Unix()), Target: "@worker", Route: "center", Text: "remove lease body"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.db.Exec(`UPDATE mail_messages SET state='ATTEMPTED',claim_until=? WHERE id=?`, time.Now().Add(time.Hour).Unix(), sent.ID); err != nil {
		t.Fatal(err)
	}
	remove.Limit = int(mustVersion(t, fixture.store, fixture.main.Project))
	blocked, err := fixture.store.Do(remove)
	if err != nil || blocked.State != "BLOCKED" {
		t.Fatalf("active removal=%+v %v", blocked, err)
	}
	if _, err := fixture.store.db.Exec(`UPDATE mail_messages SET state='QUEUED',claim_until=0 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	removed, err := fixture.store.Do(remove)
	if err != nil || removed.State != "LEFT" {
		t.Fatalf("remove=%+v %v", removed, err)
	}
	history, err := fixture.store.Do(mainRequest(fixture, "departures"))
	if err != nil || len(history.Departures) != 1 || history.Departures[0].Kind != "REMOVE" || history.Departures[0].ActorID != fixture.main.Self.ID || len(history.Departures[0].Messages) != 1 {
		t.Fatalf("remove history=%+v %v", history, err)
	}
	self := mainRequest(fixture, "remove")
	self.Target, self.ID, self.Limit, self.AdminSecret = "@"+fixture.main.Self.Alias, fixture.main.Self.ID, int(mustVersion(t, fixture.store, fixture.main.Project)), "admin-secret"
	if _, err := fixture.store.Do(self); err == nil {
		t.Fatal("current main removed itself")
	}
}

func TestLegacyDepartureSchemaMigration(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "legacy-exits.db")
	store, err := Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	main, err := store.Do(Request{Op: "create", Project: "legacy", Platform: "codex", Native: "main", Secret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := store.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "leave", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "finish", ID: worker.Self.ID, Limit: int(mustVersion(t, store, main.Project))}); err != nil {
		t.Fatal(err)
	}
	second, err := store.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "second", Secret: "second-secret", Alias: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "second", Secret: "second-secret", Challenge: second.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Do(Request{Op: "leave", Project: main.Project, Platform: "claude", Native: "second", Secret: "second-secret", State: "finish", ID: second.Self.ID, Limit: int(mustVersion(t, store, main.Project))}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP INDEX member_exits_project_end;
	ALTER TABLE member_exits RENAME TO member_exits_with_audit;
	CREATE TABLE member_exits(member_id TEXT PRIMARY KEY,project TEXT NOT NULL,state TEXT NOT NULL CHECK(state IN ('HANDOFF','LEFT','WITHDRAWN')),started_at INTEGER NOT NULL,ended_at INTEGER NOT NULL DEFAULT 0);
	INSERT INTO member_exits(member_id,project,state,started_at,ended_at) SELECT member_id,project,state,started_at,ended_at FROM member_exits_with_audit;
	DROP TABLE member_exits_with_audit;`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	history, err := store.Do(Request{Op: "departures", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Limit: 1})
	if err != nil || len(history.Departures) != 1 || history.Departures[0].Kind != "LEGACY_LEFT" || history.Departures[0].Version != 0 || history.Cursor == "" {
		t.Fatalf("legacy history=%+v %v", history, err)
	}
	next, err := store.Do(Request{Op: "departures", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Cursor: history.Cursor, Limit: 1})
	if err != nil || len(next.Departures) != 1 || next.Departures[0].MemberID == history.Departures[0].MemberID {
		t.Fatalf("legacy next page=%+v %v", next, err)
	}
	request := Request{Op: "departures", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", ID: history.Departures[0].MemberID, Cursor: strconv.Itoa(0), Limit: 1}
	focused, err := store.Do(request)
	if err != nil || len(focused.Departures) != 1 || focused.Departures[0].MemberID != history.Departures[0].MemberID {
		t.Fatalf("legacy focused pagination=%+v %v", focused, err)
	}
}
