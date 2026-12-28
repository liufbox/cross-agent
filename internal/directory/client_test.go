package directory

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeRegistry struct {
	mu      sync.Mutex
	records map[string]Announcement
}

func newFakeRegistry(t *testing.T) (*httptest.Server, *fakeRegistry) {
	t.Helper()
	reg := &fakeRegistry{records: make(map[string]Announcement)}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/publish", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
			http.Error(w, "ctype", http.StatusUnsupportedMediaType)
			return
		}
		var a Announcement
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxResponseBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			http.Error(w, "trailing", http.StatusBadRequest)
			return
		}
		reg.mu.Lock()
		reg.records[a.Key+":"+a.Pin()] = a
		reg.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/lookup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		var req lookupRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxResponseBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		reg.mu.Lock()
		a, ok := reg.records[req.Key+":"+req.Pin]
		reg.mu.Unlock()
		if !ok || a.Withdraw {
			http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, reg
}

func TestClientPublishLookupAndWithdraw(t *testing.T) {
	srv, _ := newFakeRegistry(t)
	client, err := NewClient(srv.URL, 2*time.Second)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	priv := generateP256(t)
	key := KeyFor("proj-lookup")
	now := time.Now().Truncate(time.Millisecond)
	client.now = func() time.Time { return now }

	ctx := context.Background()
	a, err := Sign(priv, key, "192.168.1.42", 7777, now, false, false)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := client.Publish(ctx, a); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	got, err := client.Lookup(ctx, key, a.Pin(), false)
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if got.IP != "192.168.1.42" || got.Port != 7777 || got.Pin() != a.Pin() {
		t.Fatalf("unexpected lookup result: %+v", got)
	}

	// Withdraw -> Lookup returns ErrNotFound.
	wd, err := Sign(priv, key, "", 0, now.Add(time.Second), true, false)
	if err != nil {
		t.Fatalf("Sign withdraw: %v", err)
	}
	if err := client.Publish(ctx, wd); err != nil {
		t.Fatalf("Publish withdraw: %v", err)
	}
	if _, err := client.Lookup(ctx, key, a.Pin(), false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Lookup after withdraw err = %v, want ErrNotFound", err)
	}
}

func TestClientRejectsBadSignatureExpiredPinMismatchAndRedirects(t *testing.T) {
	priv := generateP256(t)
	other := generateP256(t)
	key := KeyFor("proj-errors")
	otherKey := KeyFor("proj-other")
	now := time.Now().Truncate(time.Millisecond)
	valid, err := Sign(priv, key, "10.1.2.3", 8443, now, false, false)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	otherDER, _ := x509.MarshalPKIXPublicKey(&other.PublicKey)
	otherPinSum := sha256.Sum256(otherDER)
	otherPin := hex.EncodeToString(otherPinSum[:])

	t.Run("bad signature", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bad := valid
			bad.Signature = append([]byte(nil), valid.Signature...)
			bad.Signature[0] ^= 0xff
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(bad)
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		c.now = func() time.Time { return now }
		if _, err := c.Lookup(context.Background(), key, valid.Pin(), false); err == nil {
			t.Fatal("expected bad signature error")
		}
	})

	t.Run("expired", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(valid)
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		c.now = func() time.Time { return now.Add(181 * time.Second) }
		if _, err := c.Lookup(context.Background(), key, valid.Pin(), false); err == nil {
			t.Fatal("expected expired error")
		}
	})

	t.Run("pin mismatch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(valid)
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		c.now = func() time.Time { return now }
		if _, err := c.Lookup(context.Background(), key, otherPin, false); err == nil {
			t.Fatal("expected pin mismatch error")
		}
	})

	t.Run("key mismatch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(valid)
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		c.now = func() time.Time { return now }
		if _, err := c.Lookup(context.Background(), otherKey, valid.Pin(), false); err == nil {
			t.Fatal("expected key mismatch error")
		}
	})

	t.Run("redirect refused", func(t *testing.T) {
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("redirect target must never be requested")
		}))
		defer target.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		if err := c.Publish(context.Background(), valid); !errors.Is(err, ErrRedirect) {
			t.Fatalf("Publish redirect err = %v, want ErrRedirect", err)
		}
		if _, err := c.Lookup(context.Background(), key, valid.Pin(), false); !errors.Is(err, ErrRedirect) {
			t.Fatalf("Lookup redirect err = %v, want ErrRedirect", err)
		}
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Repeat(" ", MaxResponseBytes+10)))
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		if _, err := c.Lookup(context.Background(), key, valid.Pin(), false); err == nil {
			t.Fatal("expected oversized response error")
		}
	})
}

func TestNewClientValidation(t *testing.T) {
	badURLs := []string{
		"",
		"ftp://example.invalid",
		"http://user:pass@example.invalid",
		"http://example.invalid?a=1",
		"http://example.invalid?",
		"http://example.invalid#frag",
		"http://example.invalid#",
		"http://example.invalid ",
	}
	for _, u := range badURLs {
		if _, err := NewClient(u, time.Second); err == nil {
			t.Fatalf("NewClient(%q) expected error", u)
		}
	}
	if _, err := NewClient("https://dir.example.invalid:8443/", time.Second); err != nil {
		t.Fatalf("NewClient valid URL failed: %v", err)
	}
}

func TestClientRegisterAndListMachines(t *testing.T) {
	var mu sync.Mutex
	machines := make(map[string]MachineAnnouncement)
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/machines/register", func(w http.ResponseWriter, r *http.Request) {
		var m MachineAnnouncement
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxResponseBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		mu.Lock()
		machines[m.TeamKey+":"+m.MachineID] = m
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/v1/machines/list", func(w http.ResponseWriter, r *http.Request) {
		var req listMachinesRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxResponseBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		out := make([]MachineAnnouncement, 0)
		mu.Lock()
		for _, m := range machines {
			if m.TeamKey == req.TeamKey && !m.Withdraw {
				out = append(out, m)
			}
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listMachinesResponse{Machines: out})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, err := NewClient(srv.URL, 2*time.Second)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	teamKey := TeamKeyFor("synthetic-team-client-test-1234567890")
	priv1, priv2 := generateP256(t), generateP256(t)
	now := time.Now().Truncate(time.Millisecond)
	m1, err := SignMachine(priv1, teamKey, "alpha", "192.168.1.10", 18443, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine m1: %v", err)
	}
	m2, err := SignMachine(priv2, teamKey, "beta", "", 0, now, false, false)
	if err != nil {
		t.Fatalf("SignMachine m2: %v", err)
	}
	ctx := context.Background()
	if err := c.RegisterMachine(ctx, m1); err != nil {
		t.Fatalf("RegisterMachine m1: %v", err)
	}
	if err := c.RegisterMachine(ctx, m2); err != nil {
		t.Fatalf("RegisterMachine m2: %v", err)
	}
	list, err := c.ListMachines(ctx, teamKey, now.Add(time.Second), false)
	if err != nil {
		t.Fatalf("ListMachines: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d machines, want 2", len(list))
	}

	// Empty list succeeds.
	otherTeam := TeamKeyFor("synthetic-other-team-client-test-123456")
	empty, err := c.ListMachines(ctx, otherTeam, now, false)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty ListMachines got %v, err=%v", empty, err)
	}
}

func TestClientListMachinesRejectsTamperedEntryAndRedirectsAndOversize(t *testing.T) {
	teamKey := TeamKeyFor("synthetic-team-client-tamper-12345678")
	priv1, priv2 := generateP256(t), generateP256(t)
	now := time.Now().Truncate(time.Millisecond)
	good, _ := SignMachine(priv1, teamKey, "good", "10.0.0.1", 8443, now, false, false)
	bad, _ := SignMachine(priv2, teamKey, "bad", "10.0.0.2", 8443, now, false, false)
	bad.Signature = append([]byte(nil), bad.Signature...)
	bad.Signature[0] ^= 0xff

	t.Run("one bad entry fails whole list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(listMachinesResponse{Machines: []MachineAnnouncement{good, bad}})
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		if _, err := c.ListMachines(context.Background(), teamKey, now, false); err == nil {
			t.Fatal("expected error when any entry fails VerifyMachine")
		}
	})

	t.Run("missing Machines array rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Machines":null}`))
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		if _, err := c.ListMachines(context.Background(), teamKey, now, false); err == nil {
			t.Fatal("expected error for null Machines array")
		}
	})

	t.Run("oversized list rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(strings.Repeat(" ", MaxListResponseBytes+16)))
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		if _, err := c.ListMachines(context.Background(), teamKey, now, false); err == nil {
			t.Fatal("expected oversized list response error")
		}
	})

	t.Run("redirect refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://127.0.0.1:1/", http.StatusFound)
		}))
		defer srv.Close()
		c, _ := NewClient(srv.URL, time.Second)
		if err := c.RegisterMachine(context.Background(), good); !errors.Is(err, ErrRedirect) {
			t.Fatalf("RegisterMachine redirect err = %v, want ErrRedirect", err)
		}
		if _, err := c.ListMachines(context.Background(), teamKey, now, false); !errors.Is(err, ErrRedirect) {
			t.Fatalf("ListMachines redirect err = %v, want ErrRedirect", err)
		}
	})
}

func TestClientRegisterWithInviteAndRotateInvite(t *testing.T) {
	var gotHeader string
	var gotRotate RotateInviteRequest
	statusReg := http.StatusNoContent
	statusRot := http.StatusNoContent
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/machines/register", func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get(InviteTokenHeader)
		w.WriteHeader(statusReg)
	})
	mux.HandleFunc("/v1/machines/rotate-invite", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotRotate); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.WriteHeader(statusRot)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, err := NewClient(srv.URL, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	priv := generateP256(t)
	teamKey := TeamKeyFor("synthetic-invite-client-1234567890")
	now := time.Now().Truncate(time.Millisecond)
	m, _ := SignMachine(priv, teamKey, "node", "", 0, now, false, false)

	if err := c.RegisterMachineWithInvite(context.Background(), m, "tok-abc"); err != nil {
		t.Fatalf("RegisterMachineWithInvite: %v", err)
	}
	if gotHeader != "tok-abc" {
		t.Fatalf("invite header = %q, want tok-abc", gotHeader)
	}
	statusReg = http.StatusForbidden
	if err := c.RegisterMachineWithInvite(context.Background(), m, "bad"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}

	rotReq, err := SignRotateInvite(priv, teamKey, InviteHashFor(teamKey, "tok-abc"), 1, []string{m.MachineID}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RotateInvite(context.Background(), rotReq); err != nil {
		t.Fatalf("RotateInvite: %v", err)
	}
	if gotRotate.InviteEpoch != 1 || gotRotate.TeamKey != teamKey {
		t.Fatalf("unexpected decoded rotate req: %+v", gotRotate)
	}
	statusRot = http.StatusForbidden
	if err := c.RotateInvite(context.Background(), rotReq); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on rotate, got %v", err)
	}
	statusRot = http.StatusNotFound
	if err := c.RotateInvite(context.Background(), rotReq); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on rotate, got %v", err)
	}
}
