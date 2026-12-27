//go:build windows

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
	_ "modernc.org/sqlite"
)

func TestHTTPErrorCodesPreserveSupersededSidecarAndOwnershipFencing(t *testing.T) {
	for _, tc := range []struct {
		err      error
		wantCode string
		wantSub  string
	}{
		{errors.New("superseded Sidecar instance"), "sidecar_superseded", "superseded Sidecar"},
		{errors.New("superseded Sidecar attempt"), "sidecar_superseded", "superseded Sidecar"},
		{errors.New("message abc ownership was taken over by @bob (owner_epoch=2); stop immediately and do not duplicate work"), "ownership_taken_over", "stop immediately"},
	} {
		code := publicTeamErrorCode(tc.err)
		if code != tc.wantCode {
			t.Fatalf("publicTeamErrorCode(%v) = %q, want %q", tc.err, code, tc.wantCode)
		}
		decoded := teamHTTPStatusError(http.StatusBadRequest, []byte(`{"error":"`+code+`"}`))
		if !strings.Contains(decoded.Error(), tc.wantSub) {
			t.Fatalf("teamHTTPStatusError(%q) = %q, want substring %q", code, decoded.Error(), tc.wantSub)
		}
	}

	// Verify real HTTP round-trip preserves sidecar_superseded.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		teamHTTPError(w, http.StatusBadRequest, publicTeamErrorCode(errors.New("superseded Sidecar instance")))
	}))
	defer srv.Close()
	var out team.Response
	err := teamHTTPCall(context.Background(), srv.Client(), teamDiscovery{Address: srv.URL, Secret: "s"}, team.Request{Op: "agy-wait"}, &out)
	if err == nil || !strings.Contains(err.Error(), "superseded Sidecar") {
		t.Fatalf("expected superseded Sidecar error over HTTP, got %v", err)
	}
}

func TestAdminRemoveEvictsRetiredAGYAndChallenges(t *testing.T) {
	d, _, target, _ := agyReleaseFixture(t)
	e := d.agy[target.Native]
	e.idleAt = time.Now()
	d.putChallengeFor("codex", "stale-codex-nat", "ch-1", "sec-1")

	who, err := d.s.Do(team.Request{Op: "whoami", Platform: target.Platform, Native: target.Native, Secret: target.Secret})
	if err != nil {
		t.Fatal(err)
	}
	// admin-remove via d.handle must evict retired member from d.agy.
	res, err := d.handle(context.Background(), team.Request{
		Op: "admin-remove", Project: target.Project, ID: who.Self.ID, Limit: int(who.Version),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "LEFT" && res.State != "WITHDRAWN" {
		t.Fatalf("unexpected admin-remove state: %+v", res)
	}
	if _, exists := d.agy[target.Native]; exists {
		t.Fatalf("retired AGY member leaked in d.agy after admin-remove")
	}
	// Subsequent agy-wait claim must succeed cleanly with zero stale-binding errors.
	if out, err := d.agyClaimWithHints(true); err != nil || out.ID != "" {
		t.Fatalf("expected clean empty agy-wait after admin-remove, got %+v err=%v", out, err)
	}
}

func TestAGYUnknownHeadRecoveryAfterFailedPushClearsIdleAt(t *testing.T) {
	d, _, target, first := agyReleaseFixture(t)
	e := d.agy[target.Native]
	// Simulate failed agentapi push: START already cleared e.idleAt, e.busy is false, head is UNKNOWN.
	e.idleAt = time.Time{}
	e.busy = false
	e.backgroundStop = false
	e.eventAt = time.Now().Add(-2 * time.Minute).UnixNano()

	rawDB, err := sql.Open("sqlite", filepath.Join(d.home, "team.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()
	now := time.Now().Unix()
	if _, err := rawDB.Exec(`UPDATE mail_messages SET state='UNKNOWN',unknown_reason='AGY_CALL_UNKNOWN',unknown_at=?,claim_until=0 WHERE id=?`, now-120, first.ID); err != nil {
		t.Fatal(err)
	}
	// Queue a second message behind the UNKNOWN head.
	secondReq := team.Request{
		Op: "send", Platform: "codex", Native: "release-master", Secret: "a-secret", Project: target.Project,
		Target: "@worker", Route: "agy_sidecar", Query: e.member.ID, Text: "blocked message",
	}
	secondReq.ID, err = newTeamMessageID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), secondReq); err != nil {
		t.Fatal(err)
	}

	hint, err := d.agyClaimWithHints(true)
	if err != nil || hint.State != "HINT" || hint.UnknownID != first.ID {
		t.Fatalf("expected idleUnknown recovery HINT even with cleared idleAt, got %+v err=%v", hint, err)
	}
	check, err := d.handle(context.Background(), agyBackgroundCheck(target, hint))
	if err != nil || check.State != "START" {
		t.Fatalf("expected START on recovery hint check, got %+v err=%v", check, err)
	}
}

func TestRecordTeamCenterResultRetrySucceedsWithPointerFormat(t *testing.T) {
	msgID := "123e4567-e89b-42d3-a456-426614174901"
	projID := "123e4567-e89b-42d3-a456-426614174902"
	now := time.Now().Unix()
	result := team.Request{
		Op:             "result",
		Project:        projID,
		Platform:       "codex",
		Native:         "nat-x",
		Secret:         "sec-x",
		ID:             msgID,
		State:          "ATTEMPTED",
		DeliveryFormat: teamDeliveryFormatPointer,
		DeliveryDigest: strings.Repeat("a", 64),
		AnomalyKind:    "DELIVERY_FAILED",
	}
	var ops []string
	recordTeamCenterResult(context.Background(), result, now, "codex_queue", func(req team.Request) (team.Response, error) {
		ops = append(ops, req.Op)
		switch req.Op {
		case "result":
			return team.Response{}, errors.New("transient error")
		case "status-id":
			if req.DeliveryFormat != "" || req.DeliveryDigest != "" || req.AnomalyKind != "" {
				return team.Response{}, fmt.Errorf("status-id leaked disallowed fields: %+v", req)
			}
			return team.Response{Project: projID, Messages: []team.Message{{ID: msgID, Route: "center", State: "CLAIMED", ClaimUntil: now + 60}}}, nil
		case "result-retry":
			if req.DeliveryFormat != teamDeliveryFormatPointer {
				return team.Response{}, fmt.Errorf("result-retry dropped DeliveryFormat")
			}
			return team.Response{Project: projID, ID: msgID, State: "ATTEMPTED"}, nil
		default:
			return team.Response{}, fmt.Errorf("unexpected op %s", req.Op)
		}
	})
	if strings.Join(ops, ",") != "result,status-id,result-retry" {
		t.Fatalf("expected result,status-id,result-retry sequence, got %v", ops)
	}
}

func TestServeTeamModeGracefulShutdownCancelsLongPollsFast(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveTeam(ctx, home)
	}()

	discPath := filepath.Join(home, teamDiscoveryName)
	var disc teamDiscovery
	for i := 0; i < 50; i++ {
		if d, err := readTeamDiscovery(discPath); err == nil {
			disc = d
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if disc.Address == "" {
		cancel()
		t.Fatal("team service did not start")
	}

	// Register a Claude session and hold an active 20s wait long-poll.
	claudeNat := "c9999999-1111-4111-8111-111111111111"
	var cr team.Response
	if err := teamHTTPCall(context.Background(), teamHTTPClient(), disc, team.Request{Op: "create", Project: "shut", Platform: "claude", Native: claudeNat, Secret: "sec-c", Alias: "pm"}, &cr); err != nil {
		cancel()
		t.Fatal(err)
	}
	var waitChallenge team.Response
	if err := teamHTTPCall(context.Background(), teamHTTPClient(), disc, team.Request{Op: "wait", Platform: "claude", Native: claudeNat, Secret: "sec-c"}, &waitChallenge); err != nil || waitChallenge.Challenge == "" {
		cancel()
		t.Fatalf("expected challenge from wait: %+v %v", waitChallenge, err)
	}
	if err := teamHTTPCall(context.Background(), teamHTTPClient(), disc, team.Request{Op: "verify", Platform: "claude", Native: claudeNat, Secret: "sec-c", Challenge: waitChallenge.Challenge}, &cr); err != nil {
		cancel()
		t.Fatal(err)
	}

	waitStarted := make(chan struct{})
	go func() {
		close(waitStarted)
		var wr team.Response
		_ = teamHTTPCall(context.Background(), teamHTTPClient(), disc, team.Request{Op: "wait", Platform: "claude", Native: claudeNat, Secret: "sec-c"}, &wr)
	}()
	<-waitStarted
	time.Sleep(150 * time.Millisecond)

	start := time.Now()
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("graceful shutdown returned error: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("shutdown took too long with active long-poll: %v", elapsed)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("serveTeam did not shut down within 4s with active long-poll")
	}
	if _, err := os.Stat(discPath); !os.IsNotExist(err) {
		t.Fatalf("discovery file should be removed after clean shutdown, got err=%v", err)
	}
}
