package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/team"
)

func TestTeamHealthProbeNeedsDatabaseAndFreshDispatcher(t *testing.T) {
	store, err := team.Open(filepath.Join(t.TempDir(), "health.db"))
	if err != nil {
		t.Fatal(err)
	}
	d := newTeamDispatch(t.TempDir(), store)
	if _, err := d.handle(context.Background(), team.Request{Op: "health-probe"}); err == nil {
		t.Fatal("health probe passed before dispatcher loop started")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for d.heartbeat.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if d.heartbeat.Load() == 0 {
		cancel()
		<-done
		_ = store.Close()
		t.Fatal("dispatcher loop did not record a successful queue poll")
	}

	response, err := d.handle(context.Background(), team.Request{Op: "health-probe"})
	if err != nil || response.State != "READY" || response.Project != "" || response.Self.ID != "" {
		t.Fatalf("new dispatcher did not pass its private probe: response=%+v err=%v", response, err)
	}

	handler := teamHTTPHandler("install-secret", d.handle)
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/team", strings.NewReader(`{"op":"health-probe"}`))
	request.Host = "127.0.0.1:32100"
	request.Header.Set("Content-Type", "application/json")
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, request)
	if unauthorized.Code != http.StatusForbidden {
		t.Fatalf("health probe bypassed HTTP authorization: status=%d", unauthorized.Code)
	}
	request = httptest.NewRequest(http.MethodPost, "http://127.0.0.1/v1/team", strings.NewReader(`{"op":"health-probe"}`))
	request.Host = "127.0.0.1:32100"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer install-secret")
	authorized := httptest.NewRecorder()
	handler.ServeHTTP(authorized, request)
	var httpResponse team.Response
	if err := json.Unmarshal(authorized.Body.Bytes(), &httpResponse); err != nil || authorized.Code != http.StatusOK || httpResponse.State != "READY" {
		t.Fatalf("authenticated health probe failed: status=%d response=%+v err=%v", authorized.Code, httpResponse, err)
	}

	cancel()
	<-done
	d.heartbeat.Store(time.Now().Add(-91 * time.Second).UnixNano())
	if _, err := d.handle(context.Background(), team.Request{Op: "health-probe"}); err == nil {
		t.Fatal("stopped dispatcher with stale heartbeat passed probe")
	}

	d.heartbeat.Store(time.Now().UnixNano())
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.handle(context.Background(), team.Request{Op: "health-probe"}); err == nil {
		t.Fatal("closed database connection passed health probe")
	}
}
