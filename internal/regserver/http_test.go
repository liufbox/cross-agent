package regserver

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlink/internal/directory"
)

func TestDirectoryHTTPPublishAndLookup(t *testing.T) {
	now := time.Now().UTC()
	store, err := Open(filepath.Join(t.TempDir(), "registry.db"), true)
	if err != nil {
		t.Fatal("open store")
	}
	defer store.Close()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal("generate key")
	}
	a, err := directory.Sign(priv, directory.KeyFor("synthetic project locator"), "127.0.0.1", 18671, now, false, true)
	if err != nil {
		t.Fatal("sign announcement")
	}
	handler := NewHandler(store)
	body, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	publish := httptest.NewRequest(http.MethodPost, "/v1/publish", bytes.NewReader(body))
	publish.Header.Set("Content-Type", "application/json")
	publish.RemoteAddr = "127.0.0.1:30001"
	published := httptest.NewRecorder()
	handler.ServeHTTP(published, publish)
	if published.Code != http.StatusNoContent {
		t.Fatalf("publish status = %d", published.Code)
	}

	query, _ := json.Marshal(lookupRequest{Key: a.Key, Pin: a.Pin()})
	req := httptest.NewRequest(http.MethodPost, "/v1/lookup", bytes.NewReader(query))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:30002"
	got := httptest.NewRecorder()
	handler.ServeHTTP(got, req)
	if got.Code != http.StatusOK {
		t.Fatalf("lookup status = %d: %q", got.Code, got.Body.String())
	}
	var returned directory.Announcement
	if err := json.Unmarshal(got.Body.Bytes(), &returned); err != nil {
		t.Fatal("decode lookup response")
	}
	if returned.Key != a.Key || returned.Pin() != a.Pin() || returned.Issued != a.Issued {
		t.Fatal("lookup returned a different announcement")
	}
}

func TestDirectoryHTTPMachinesRegisterAndList(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	store, err := Open(filepath.Join(t.TempDir(), "registry.db"), false)
	if err != nil {
		t.Fatal("open store")
	}
	defer store.Close()
	handler := NewHandler(store)

	teamA := directory.TeamKeyFor("synthetic-http-team-a-secret-123456")
	teamB := directory.TeamKeyFor("synthetic-http-team-b-secret-123456")

	// Empty team encodes [] not null.
	emptyReqBody, _ := json.Marshal(listMachinesRequest{TeamKey: teamA})
	emptyReq := httptest.NewRequest(http.MethodPost, "/v1/machines/list", bytes.NewReader(emptyReqBody))
	emptyReq.Header.Set("Content-Type", "application/json")
	emptyReq.RemoteAddr = "127.0.0.1:30010"
	emptyResp := httptest.NewRecorder()
	handler.ServeHTTP(emptyResp, emptyReq)
	if emptyResp.Code != http.StatusOK {
		t.Fatalf("empty list status = %d", emptyResp.Code)
	}
	if strings.TrimSpace(emptyResp.Body.String()) != `{"Machines":[]}` {
		t.Fatalf("empty list body = %q, want {\"Machines\":[]}", emptyResp.Body.String())
	}

	// Register a listening machine and a participant-only machine.
	priv1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	priv2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	m1, err := directory.SignMachine(priv1, teamA, "ws-1", "192.168.1.50", 18443, now, false, false)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := directory.SignMachine(priv2, teamA, "ws-2", "", 0, now, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []directory.MachineAnnouncement{m1, m2} {
		b, _ := json.Marshal(m)
		req := httptest.NewRequest(http.MethodPost, "/v1/machines/register", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:30011"
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusNoContent {
			t.Fatalf("register status = %d", resp.Code)
		}
	}

	// List teamA returns both.
	listReq := httptest.NewRequest(http.MethodPost, "/v1/machines/list", bytes.NewReader(emptyReqBody))
	listReq.Header.Set("Content-Type", "application/json")
	listReq.RemoteAddr = "127.0.0.1:30012"
	listResp := httptest.NewRecorder()
	handler.ServeHTTP(listResp, listReq)
	if listResp.Code != http.StatusOK {
		t.Fatalf("list status = %d", listResp.Code)
	}
	var decoded listMachinesResponse
	if err := json.Unmarshal(listResp.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(decoded.Machines) != 2 {
		t.Fatalf("got %d machines, want 2", len(decoded.Machines))
	}

	// List teamB returns empty array.
	bBody, _ := json.Marshal(listMachinesRequest{TeamKey: teamB})
	bReq := httptest.NewRequest(http.MethodPost, "/v1/machines/list", bytes.NewReader(bBody))
	bReq.Header.Set("Content-Type", "application/json")
	bReq.RemoteAddr = "127.0.0.1:30013"
	bResp := httptest.NewRecorder()
	handler.ServeHTTP(bResp, bReq)
	if bResp.Code != http.StatusOK || strings.TrimSpace(bResp.Body.String()) != `{"Machines":[]}` {
		t.Fatalf("teamB list status=%d body=%q", bResp.Code, bResp.Body.String())
	}

	// Replay with older Issued returns 409 Conflict.
	m1New, _ := directory.SignMachine(priv1, teamA, "ws-1", "192.168.1.60", 18444, now.Add(time.Second), false, false)
	nb, _ := json.Marshal(m1New)
	nReq := httptest.NewRequest(http.MethodPost, "/v1/machines/register", bytes.NewReader(nb))
	nReq.Header.Set("Content-Type", "application/json")
	nReq.RemoteAddr = "127.0.0.1:30014"
	nResp := httptest.NewRecorder()
	handler.ServeHTTP(nResp, nReq)
	if nResp.Code != http.StatusNoContent {
		t.Fatalf("reboot register status = %d", nResp.Code)
	}
	ob, _ := json.Marshal(m1)
	oReq := httptest.NewRequest(http.MethodPost, "/v1/machines/register", bytes.NewReader(ob))
	oReq.Header.Set("Content-Type", "application/json")
	oReq.RemoteAddr = "127.0.0.1:30015"
	oResp := httptest.NewRecorder()
	handler.ServeHTTP(oResp, oReq)
	if oResp.Code != http.StatusConflict {
		t.Fatalf("stale register status = %d, want 409", oResp.Code)
	}
}

func TestDirectoryHTTPRejectsBadRequests(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "registry.db"), true)
	if err != nil {
		t.Fatal("open store")
	}
	defer store.Close()
	handler := NewHandler(store)
	tests := []struct {
		name, method, path, contentType, body string
		status                                int
	}{
		{"method", http.MethodGet, "/v1/lookup", "application/json", `{}`, http.StatusMethodNotAllowed},
		{"machines list method", http.MethodGet, "/v1/machines/list", "application/json", `{}`, http.StatusMethodNotAllowed},
		{"machines register method", http.MethodPut, "/v1/machines/register", "application/json", `{}`, http.StatusMethodNotAllowed},
		{"unknown path", http.MethodPost, "/v1/lookup/extra", "application/json", `{}`, http.StatusNotFound},
		{"query", http.MethodPost, "/v1/lookup?Key=private", "application/json", `{}`, http.StatusBadRequest},
		{"machines query", http.MethodPost, "/v1/machines/list?TeamKey=private", "application/json", `{}`, http.StatusBadRequest},
		{"empty query marker", http.MethodPost, "/v1/lookup?", "application/json", `{}`, http.StatusBadRequest},
		{"publish query", http.MethodPost, "/v1/publish?Pin=private", "application/json", `{}`, http.StatusBadRequest},
		{"content type", http.MethodPost, "/v1/lookup", "text/plain", `{}`, http.StatusUnsupportedMediaType},
		{"machines content type", http.MethodPost, "/v1/machines/list", "text/plain", `{}`, http.StatusUnsupportedMediaType},
		{"unknown field", http.MethodPost, "/v1/lookup", "application/json", `{"Key":"` + strings.Repeat("a", 64) + `","Pin":"` + strings.Repeat("b", 64) + `","Body":"private"}`, http.StatusBadRequest},
		{"machines unknown field", http.MethodPost, "/v1/machines/list", "application/json", `{"TeamKey":"` + strings.Repeat("a", 64) + `","Extra":"private"}`, http.StatusBadRequest},
		{"trailing value", http.MethodPost, "/v1/lookup", "application/json", `{"Key":"` + strings.Repeat("a", 64) + `","Pin":"` + strings.Repeat("b", 64) + `"}{}`, http.StatusBadRequest},
		{"uppercase key", http.MethodPost, "/v1/lookup", "application/json", `{"Key":"` + strings.Repeat("A", 64) + `","Pin":"` + strings.Repeat("b", 64) + `"}`, http.StatusBadRequest},
		{"uppercase team key", http.MethodPost, "/v1/machines/list", "application/json", `{"TeamKey":"` + strings.Repeat("A", 64) + `"}`, http.StatusBadRequest},
		{"oversize", http.MethodPost, "/v1/lookup", "application/json", `{"Key":"` + strings.Repeat("a", 64) + `","Pin":"` + strings.Repeat("b", 64) + `","Extra":"` + strings.Repeat("x", 4100) + `"}`, http.StatusBadRequest},
		{"oversize machines register", http.MethodPost, "/v1/machines/register", "application/json", `{"TeamKey":"` + strings.Repeat("a", 64) + `","Extra":"` + strings.Repeat("x", 4100) + `"}`, http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			req.Header.Set("Content-Type", test.contentType)
			req.RemoteAddr = "127.0.0.1:30003"
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
			if strings.Contains(response.Body.String(), "private") {
				t.Fatal("response leaked request data")
			}
		})
	}
}

func TestDirectoryHTTPMapsStoreErrors(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "registry.db"), true)
	if err != nil {
		t.Fatal("open store")
	}
	defer store.Close()
	handler := NewHandler(store)
	req := httptest.NewRequest(http.MethodPost, "/v1/lookup", strings.NewReader(`{"Key":"`+strings.Repeat("a", 64)+`","Pin":"`+strings.Repeat("b", 64)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:30004"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusNotFound {
		t.Fatalf("missing lookup status = %d", response.Code)
	}
}

func TestRotateInviteAndRegisterInviteHTTP(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "registry-invite.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	handler := NewHandler(store)

	adminPriv := testStoreKey(t)
	newPriv := testStoreKey(t)
	teamKey := directory.TeamKeyFor("synthetic-http-invite-1234567890")
	now := time.Now().UTC().Truncate(time.Millisecond)

	adminM, _ := directory.SignMachine(adminPriv, teamKey, "admin", "127.0.0.1", 18443, now, false, true)
	body, _ := json.Marshal(adminM)
	req := httptest.NewRequest(http.MethodPost, "/v1/machines/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:40001"
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("admin register status = %d", rr.Code)
	}

	tok := "http-invite-token-0123456789abcdef012345"
	rot, _ := directory.SignRotateInvite(adminPriv, teamKey, directory.InviteHashFor(teamKey, tok), 1, []string{adminM.MachineID}, now)
	rotBody, _ := json.Marshal(rot)
	req = httptest.NewRequest(http.MethodPost, "/v1/machines/rotate-invite", bytes.NewReader(rotBody))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:40001"
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("rotate-invite status = %d", rr.Code)
	}

	newM, _ := directory.SignMachine(newPriv, teamKey, "new", "", 0, now, false, true)
	newBody, _ := json.Marshal(newM)

	// Missing header -> 403.
	req = httptest.NewRequest(http.MethodPost, "/v1/machines/register", bytes.NewReader(newBody))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:40002"
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("missing invite header status = %d, want 403", rr.Code)
	}

	// Valid header -> 204.
	req = httptest.NewRequest(http.MethodPost, "/v1/machines/register", bytes.NewReader(newBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(directory.InviteTokenHeader, tok)
	req.RemoteAddr = "127.0.0.1:40002"
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("valid invite header status = %d, want 204", rr.Code)
	}
}
