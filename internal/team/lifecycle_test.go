package team

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMemberExitLifecycleAndRetiredCredential(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	master, err := s.Do(Request{Op: "create", Project: "Exit", Platform: "codex", Native: "main-native", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: master.Project, Platform: "codex", Native: "main-native", Secret: "main-secret", Challenge: master.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}

	preview, err := s.Do(Request{Op: "leave", Platform: "claude", Native: "worker-native", Secret: "worker-secret"})
	if err != nil || preview.State != "PREVIEW" || preview.Self.ID != worker.Self.ID {
		t.Fatalf("bare preview = %#v, %v", preview, err)
	}
	mainVersion, err := s.version(master.Project)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Do(Request{Op: "leave", Project: master.Project, ID: master.Self.ID, Platform: "codex", Native: "main-native", Secret: "main-secret", State: "begin", Limit: int(mainVersion)})
	if err == nil || err.Error() != "current main must transfer first" {
		t.Fatalf("main begin error = %v", err)
	}

	if _, err := s.SetMain(master.Project, "@worker", mainVersion); err != nil {
		t.Fatal(err)
	}
	mainEvents, err := s.Do(Request{Op: "events", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if mainEvents.PendingEvents < 2 || len(mainEvents.Events) < 2 {
		t.Fatalf("expected durable join and main events: %#v", mainEvents)
	}
	firstEvent := strconv.FormatInt(mainEvents.Events[0].ID, 10)
	for i := 0; i < 2; i++ {
		if _, err := s.Do(Request{Op: "events", Project: master.Project, ID: firstEvent, Platform: "claude", Native: "worker-native", Secret: "worker-secret"}); err != nil {
			t.Fatalf("idempotent confirmation: %v", err)
		}
	}
	if _, err := s.Do(Request{Op: "events", Project: "wrong-project", ID: firstEvent, Platform: "claude", Native: "worker-native", Secret: "worker-secret"}); err == nil {
		t.Fatal("cross-project confirmation succeeded")
	}
	version, _ := s.version(master.Project)
	if _, err := s.SetMain(master.Project, "@creator", version); err != nil {
		t.Fatalf("transfer main back: %v", err)
	}

	version, _ = s.version(master.Project)
	started, err := s.Do(Request{Op: "leave", Project: master.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker-native", Secret: "worker-secret", State: "begin", Limit: int(version)})
	if err != nil || started.State != "HANDOFF" {
		t.Fatalf("begin = %#v, %v", started, err)
	}
	if _, err := s.target(master.Project, "@worker"); err == nil {
		t.Fatal("handoff member remained routable")
	}
	if _, err := s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,state,created_at,updated_at) VALUES('blocked',?,1,?,?,'r','@worker','center','QUEUED',1,1)`, master.Project, master.Self.ID, worker.Self.ID); err != nil {
		t.Fatal(err)
	}
	version, _ = s.version(master.Project)
	blocked, err := s.Do(Request{Op: "leave", Project: master.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker-native", Secret: "worker-secret", State: "finish", Limit: int(version)})
	if err != nil || blocked.State != "BLOCKED" || blocked.Counts["incoming"] != 1 || blocked.Counts["outgoing"] != 0 {
		t.Fatalf("blocked finish = %#v, %v", blocked, err)
	}
	if got, _ := s.version(master.Project); got != version {
		t.Fatalf("blocked finish changed version from %d to %d", version, got)
	}
	if _, err := s.db.Exec(`DELETE FROM mail_messages WHERE id='blocked'`); err != nil {
		t.Fatal(err)
	}
	version, _ = s.version(master.Project)
	cancelled, err := s.Do(Request{Op: "leave", Project: master.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker-native", Secret: "worker-secret", State: "cancel", Limit: int(version)})
	if err != nil || cancelled.State != "READY" {
		t.Fatalf("cancel = %#v, %v", cancelled, err)
	}

	version, _ = s.version(master.Project)
	left, err := s.Do(Request{Op: "leave", Project: master.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker-native", Secret: "worker-secret", State: "finish", Limit: int(version)})
	if err != nil || left.State != "LEFT" {
		t.Fatalf("finish = %#v, %v", left, err)
	}
	if _, err := s.Do(Request{Op: "join", Project: master.Project, Platform: "claude", Native: "other-native", Secret: "worker-secret"}); !errors.Is(err, ErrRetiredCredential) {
		t.Fatalf("retired credential error = %v", err)
	}
	if _, err := s.Do(Request{Op: "join", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret"}); !errors.Is(err, ErrRetiredCredential) {
		t.Fatalf("same native retired credential error = %v", err)
	}
	rejoined, err := s.Do(Request{Op: "join", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatalf("new credential did not reuse released native identity: %v", err)
	}
	if _, err := s.Do(Request{Op: "verify", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret", Challenge: rejoined.Challenge}); err != nil {
		t.Fatal(err)
	}
	version, _ = s.version(master.Project)
	if _, err = s.Do(Request{Op: "leave", Project: master.Project, ID: rejoined.Self.ID, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret", State: "finish", Limit: int(version)}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "join", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "new-worker-secret"}); !errors.Is(err, ErrRetiredCredential) {
		t.Fatalf("second retired credential error = %v", err)
	}
	if _, err = s.Do(Request{Op: "join", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "third-worker-secret", Alias: "worker"}); err != nil {
		t.Fatalf("third credential join failed: %v", err)
	}
	if _, err := s.Do(Request{Op: "whoami", Project: master.Project, Platform: "claude", Native: "worker-native", Secret: "worker-secret"}); err == nil {
		t.Fatal("retired credential authenticated")
	}
}

func TestPendingWithdrawRacesVerify(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "race.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Race", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "pending", Secret: "pending-secret"})
	if err != nil {
		t.Fatal(err)
	}
	version, _ := s.version(main.Project)
	type result struct {
		response Response
		err      error
	}
	start := make(chan struct{})
	outcomes := make(chan result, 2)
	go func() {
		<-start
		r, e := s.Do(Request{Op: "leave", Project: main.Project, ID: pending.Self.ID, Platform: "claude", Native: "pending", Secret: "pending-secret", State: "withdraw", Limit: int(version)})
		outcomes <- result{r, e}
	}()
	go func() {
		<-start
		r, e := s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "pending", Secret: "pending-secret", Challenge: pending.Challenge})
		outcomes <- result{r, e}
	}()
	close(start)
	first, second := <-outcomes, <-outcomes
	successes := 0
	for _, o := range []result{first, second} {
		if o.err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("withdraw/verify race successes=%d: %#v %#v", successes, first, second)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM member_exits WHERE member_id=?`, pending.Self.ID).Scan(&state); err == nil {
		if state != "WITHDRAWN" {
			t.Fatalf("exit state=%s", state)
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	} else {
		if _, err := s.Do(Request{Op: "whoami", Project: main.Project, Platform: "claude", Native: "pending", Secret: "pending-secret"}); err != nil {
			t.Fatalf("verify winner did not leave ready member: %v", err)
		}
	}
}

func TestPendingMainCanTransferThenWithdraw(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "pending-main.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Pending Main", Platform: "codex", Native: "pending-main", Secret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "ready-worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "ready-worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	version, _ := s.version(main.Project)
	if _, err = s.SetMain(main.Project, "@worker", version); err != nil {
		t.Fatal(err)
	}
	version, _ = s.version(main.Project)
	withdrawn, err := s.Do(Request{Op: "leave", Project: main.Project, ID: main.Self.ID, Platform: "codex", Native: "pending-main", Secret: "secret", State: "withdraw", Limit: int(version)})
	if err != nil || withdrawn.State != "WITHDRAWN" {
		t.Fatalf("withdraw main=%#v %v", withdrawn, err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "pending-main", Secret: "secret", Challenge: main.Challenge}); err == nil {
		t.Fatal("withdrawn creator verified")
	}
}

func TestMainEventsReplayAcrossRoleSwitchAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	main, err := s.Do(Request{Op: "create", Project: "Events", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	events, err := s.Do(Request{Op: "events", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil || len(events.Events) == 0 {
		t.Fatalf("events=%#v %v", events, err)
	}
	for _, op := range []string{"whoami", "members", "inbox", "status"} {
		resp, err := s.Do(Request{Op: op, Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret"})
		if err != nil {
			t.Fatalf("main %s: %v", op, err)
		}
		if resp.PendingEvents == 0 {
			t.Fatalf("main %s missing event count", op)
		}
		resp, err = s.Do(Request{Op: op, Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret"})
		if err != nil {
			t.Fatalf("worker %s: %v", op, err)
		}
		if resp.PendingEvents != 0 {
			t.Fatalf("non-main %s got %d pending events", op, resp.PendingEvents)
		}
	}
	id := strconv.FormatInt(events.Events[0].ID, 10)
	version, _ := s.version(main.Project)
	start := make(chan struct{})
	switched := make(chan error, 1)
	confirmed := make(chan error, 1)
	go func() { <-start; _, e := s.SetMain(main.Project, "@worker", version); switched <- e }()
	go func() {
		<-start
		_, e := s.Do(Request{Op: "events", Project: main.Project, ID: id, Platform: "codex", Native: "main", Secret: "main-secret"})
		confirmed <- e
	}()
	close(start)
	if e := <-switched; e != nil {
		t.Fatal(e)
	}
	confirmErr := <-confirmed
	if confirmErr != nil && confirmErr.Error() != "not authorized to confirm member events" {
		t.Fatalf("old-main confirmation race error = %v", confirmErr)
	}
	if _, err = s.Do(Request{Op: "events", Project: main.Project, ID: id, Platform: "claude", Native: "worker", Secret: "worker-secret"}); err != nil {
		t.Fatalf("new main confirmation: %v", err)
	}
	var confirmedBy string
	if err := s.db.QueryRow(`SELECT confirmed_by FROM member_events WHERE project=? AND id=?`, main.Project, events.Events[0].ID).Scan(&confirmedBy); err != nil {
		t.Fatal(err)
	}
	wantConfirmer := main.Self.ID
	if confirmErr != nil {
		wantConfirmer = worker.Self.ID
	}
	if confirmedBy != wantConfirmer {
		t.Fatalf("confirmed_by=%s, want %s", confirmedBy, wantConfirmer)
	}
	if _, err = s.Do(Request{Op: "events", Project: main.Project, ID: id, Platform: "codex", Native: "main", Secret: "main-secret"}); err == nil {
		t.Fatal("former main confirmed after role switch")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after, err := s.Do(Request{Op: "events", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if after.PendingEvents < 1 || len(after.Events) < 1 {
		t.Fatalf("events lost on reopen: %#v", after)
	}
}

func TestResolveSendRaceWithExitAndStaleRouteAfterFinish(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "resolve-exit-race.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Route race", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	resolved, err := s.Do(Request{Op: "resolve", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Target: "@worker"})
	if err != nil || resolved.Target != worker.Self.ID {
		t.Fatalf("pre-exit resolve=%#v %v", resolved, err)
	}
	version := mustVersion(t, s, main.Project)
	sendID := strconv.FormatInt(time.Now().Unix(), 10) + "-resolved-race"
	start := make(chan struct{})
	sendDone := make(chan error, 1)
	exitDone := make(chan error, 1)
	sentID := make(chan string, 1)
	go func() {
		<-start
		r, e := s.Do(Request{Op: "send", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", ID: sendID, Target: "@worker", Query: resolved.Target, Route: resolved.Route, Text: "accepted before or rejected after handoff"})
		if e == nil {
			sentID <- r.ID
		} else {
			sentID <- ""
		}
		sendDone <- e
	}()
	go func() {
		<-start
		_, e := s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "begin", Limit: int(version)})
		exitDone <- e
	}()
	close(start)
	sendErr, exitErr := <-sendDone, <-exitDone
	if exitErr != nil {
		t.Fatalf("begin exit race: %v", exitErr)
	}
	queuedID := <-sentID
	if queuedID != "" && sendErr != nil {
		t.Fatalf("send reported ID and error: %v", sendErr)
	}
	if queuedID == "" && sendErr == nil {
		t.Fatal("send returned no ID and no error")
	}
	if queuedID != "" {
		blocked, err := s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "finish", Limit: int(mustVersion(t, s, main.Project))})
		if err != nil || blocked.State != "BLOCKED" || blocked.Counts["incoming"] != 1 {
			t.Fatalf("finish failed to block for winning send: %#v %v", blocked, err)
		}
		if _, err = s.db.Exec(`UPDATE mail_messages SET state='CONSUMED',consumed_at=unixepoch() WHERE id=?`, queuedID); err != nil {
			t.Fatal(err)
		}
	}
	left, err := s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "finish", Limit: int(mustVersion(t, s, main.Project))})
	if err != nil || left.State != "LEFT" {
		t.Fatalf("finish exit=%#v %v", left, err)
	}
	_, err = s.Do(Request{Op: "send", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", ID: strconv.FormatInt(time.Now().Unix(), 10) + "-stale-route", Target: "@worker", Query: resolved.Target, Route: resolved.Route, Text: "must not route"})
	if err == nil {
		t.Fatal("stale pre-exit resolution sent after member exit")
	}
}

func TestHandoffBlocksNewRoutesButKeepsQueuedDelivery(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "handoff-mail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Handoff", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetMain(main.Project, "@worker", mustVersion(t, s, main.Project)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetMain(main.Project, "@creator", mustVersion(t, s, main.Project)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,text,state,created_at,updated_at) VALUES('old-queued',?,1,?,?,'old','@worker','center','legacy','QUEUED',unixepoch(),unixepoch())`, main.Project, main.Self.ID, worker.Self.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "begin", Limit: int(mustVersion(t, s, main.Project))}); err != nil {
		t.Fatal(err)
	}
	for _, req := range []Request{
		{Op: "send", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", ID: strconv.FormatInt(time.Now().Unix(), 10) + "-out", Target: "@creator", Route: "center", Text: "new"},
		{Op: "send", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", ID: strconv.FormatInt(time.Now().Unix(), 10) + "-in", Target: "@worker", Route: "center", Text: "new"},
	} {
		if _, err = s.Do(req); err == nil {
			t.Fatalf("handoff allowed new send from %s", req.Native)
		}
	}
	next, err := s.Do(Request{Op: "next", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret"})
	if err != nil {
		t.Fatalf("handoff member could not receive old queue: %v", err)
	}
	if len(next.Messages) != 1 || next.Messages[0].ID != "old-queued" {
		t.Fatalf("old queued delivery lost: %#v", next.Messages)
	}
}

func TestMemberExitIgnoresLegacyConsumedStateWithoutTimestamp(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "legacy-consumed-exit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Legacy consumed exit", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Do(Request{Op: "send", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", ID: strconv.FormatInt(time.Now().Unix(), 10) + "-legacy-consumed", Target: "@worker", Route: "center", Text: "old terminal row"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE mail_messages SET state='CONSUMED',consumed_at=0 WHERE id=?`, sent.ID); err != nil {
		t.Fatal(err)
	}
	version, err := s.version(main.Project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "begin", Limit: int(version)}); err != nil {
		t.Fatal(err)
	}
	finished, err := s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "finish", Limit: int(mustVersion(t, s, main.Project))})
	if err != nil || finished.State != "LEFT" || finished.Counts["incoming"] != 0 || finished.Counts["outgoing"] != 0 {
		t.Fatalf("legacy consumed row blocked exit or counted unsettled: response=%+v err=%v", finished, err)
	}
}

func TestHandoffAllowsOnlyOldMailReplaysAndQueue(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "handoff-replay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Replay", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "main-secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	worker, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Alias: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Challenge: worker.Challenge}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetMain(main.Project, "@worker", mustVersion(t, s, main.Project)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetMain(main.Project, "@creator", mustVersion(t, s, main.Project)); err != nil {
		t.Fatal(err)
	}
	sendID := strconv.FormatInt(time.Now().Unix(), 10) + "-existing"
	text := "previously accepted"
	digest := secretDigest(text)
	if _, err = s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,text,state,created_at,updated_at) VALUES('old-out',?,1,?,?,?,'@creator','center',?,?,'QUEUED',unixepoch(),unixepoch())`, main.Project, worker.Self.ID, main.Self.ID, sendID, digest, text); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO mail_messages(id,project,seq,sender_id,target_id,request_id,target_address,route,digest,state,created_at,updated_at) VALUES('old-in',?,2,?,?,?,'@worker','native','native-digest','CLAIMED',unixepoch(),unixepoch())`, main.Project, main.Self.ID, worker.Self.ID, sendID+"-in"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "leave", Project: main.Project, ID: worker.Self.ID, Platform: "claude", Native: "worker", Secret: "worker-secret", State: "begin", Limit: int(mustVersion(t, s, main.Project))}); err != nil {
		t.Fatal(err)
	}
	replay, err := s.Do(Request{Op: "send", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", ID: sendID, Target: "@creator", Route: "center", Text: text})
	if err != nil || replay.State != "REPLAY" {
		t.Fatalf("send replay=%#v %v", replay, err)
	}
	resolved, err := s.Do(Request{Op: "resolve", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", ID: sendID, Target: "@creator", Digest: digest})
	if err != nil || resolved.State != "REPLAY" {
		t.Fatalf("resolve replay=%#v %v", resolved, err)
	}
	if _, err = s.Do(Request{Op: "resolve", Project: main.Project, Platform: "claude", Native: "worker", Secret: "worker-secret", Target: "@creator"}); err == nil {
		t.Fatal("handoff member resolved a new target")
	}
}

func TestEventsCursorAndConfirmedCleanup(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "event-pages.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "Pages", Platform: "codex", Native: "main", Secret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "verify", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Challenge: main.Challenge}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		j, e := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: fmt.Sprintf("worker-%d", i), Secret: fmt.Sprintf("secret-%d", i)})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.Do(Request{Op: "verify", Project: main.Project, Platform: "claude", Native: fmt.Sprintf("worker-%d", i), Secret: fmt.Sprintf("secret-%d", i), Challenge: j.Challenge}); e != nil {
			t.Fatal(e)
		}
	}
	page1, err := s.Do(Request{Op: "events", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Events) != 2 || page1.Cursor == "" || page1.PendingEvents != 6 {
		t.Fatalf("first page=%#v", page1)
	}
	page2, err := s.Do(Request{Op: "events", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Limit: 2, Cursor: page1.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Events) != 2 || page2.Cursor == "" || page2.PendingEvents != 6 {
		t.Fatalf("second page=%#v", page2)
	}
	page3, err := s.Do(Request{Op: "events", Project: main.Project, Platform: "codex", Native: "main", Secret: "secret", Limit: 2, Cursor: page2.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(page3.Events) != 2 || page3.Cursor != "" {
		t.Fatalf("last page=%#v", page3)
	}
	old := time.Now().Unix() - int64((49 * time.Hour).Seconds())
	if _, err = s.db.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version,confirmed_at,confirmed_by) VALUES(?,?,'OLD','old',?,?,?,?)`, main.Project, main.Self.ID, old, 1, old, main.Self.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO member_events(project,member_id,kind,alias,at,version,confirmed_at,confirmed_by) VALUES(?,?,'PENDING_OLD','old',?,?,0,'')`, main.Project, main.Self.ID, old, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatal(err)
	}
	var oldConfirmed, oldPending int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE kind='OLD'`).Scan(&oldConfirmed); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM member_events WHERE kind='PENDING_OLD'`).Scan(&oldPending); err != nil {
		t.Fatal(err)
	}
	if oldConfirmed != 0 || oldPending != 1 {
		t.Fatalf("cleanup removed confirmed=%d pending=%d", oldConfirmed, oldPending)
	}
}

func TestUUIDNativeCaseCompatibility(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "uuid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	main, err := s.Do(Request{Op: "create", Project: "UUID", Platform: "codex", Native: "main", Secret: "main-secret"})
	if err != nil {
		t.Fatal(err)
	}
	uuidUpper := "A1234567-B123-C123-D123-E123456789AB"
	joined, err := s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: uuidUpper, Secret: "uuid-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE members SET native=? WHERE id=?`, uuidUpper, joined.Self.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Do(Request{Op: "whoami", Project: main.Project, Platform: "claude", Native: strings.ToLower(uuidUpper), Secret: "uuid-secret"}); err != nil {
		t.Fatalf("legacy uppercase UUID auth: %v", err)
	}
	if _, err = s.Do(Request{Op: "join", Project: main.Project, Platform: "claude", Native: strings.ToLower(uuidUpper), Secret: "other-secret"}); err == nil {
		t.Fatal("case-variant UUID created a second identity")
	}
}

func mustVersion(t *testing.T, s *Store, project string) int64 {
	t.Helper()
	v, err := s.version(project)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
