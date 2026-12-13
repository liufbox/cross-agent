package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeStore struct {
	applyCalls []applyCall
	getCalls   []getCall
	applyValue any
	getValue   any
	status     int
	err        error
}
type applyCall struct {
	kind, key, id, sku string
	qty                int
}
type getCall struct{ kind, id string }

func (s *fakeStore) apply(kind, key, id, sku string, qty int) (any, int, error) {
	s.applyCalls = append(s.applyCalls, applyCall{kind, key, id, sku, qty})
	return s.applyValue, s.status, s.err
}
func (s *fakeStore) get(kind, id string) (any, int, error) {
	s.getCalls = append(s.getCalls, getCall{kind, id})
	return s.getValue, s.status, s.err
}

func TestStockflowHandlers(t *testing.T) {
	s := &fakeStore{applyValue: map[string]any{"id": "O1", "state": "reserved"}, getValue: map[string]any{"sku": "A", "available": 6}, status: 200}
	h := newHandler(s)
	cases := []struct {
		method, path, body, kind, key, id, sku string
		qty                                    int
	}{
		{http.MethodGet, "/health", "", "", "", "", "", 0},
		{http.MethodPost, "/stock", `{"key":"s1","sku":"A","qty":10}`, "stock", "s1", "", "A", 10},
		{http.MethodPost, "/orders", `{"key":"r1","id":"O1","sku":"A","qty":4}`, "reserve", "r1", "O1", "A", 4},
		{http.MethodPost, "/orders/O1/cancel", `{"key":"c1"}`, "cancel", "c1", "O1", "", 0},
		{http.MethodPost, "/orders/O1/ship", `{"key":"h1"}`, "ship", "h1", "O1", "", 0},
		{http.MethodGet, "/stock/A", "", "get-stock", "", "A", "", 0},
		{http.MethodGet, "/orders/O1", "", "get-order", "", "O1", "", 0},
		{http.MethodGet, "/events", "", "get-events", "", "", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if tc.kind == "" {
				return
			}
			if strings.HasPrefix(tc.kind, "get-") {
				got := s.getCalls[len(s.getCalls)-1]
				wantKind := strings.TrimPrefix(tc.kind, "get-")
				if wantKind == "stock" {
					wantKind = "stock"
				} else if wantKind == "order" {
					wantKind = "order"
				} else {
					wantKind = "events"
					tc.id = ""
				}
				if got != (getCall{wantKind, tc.id}) {
					t.Fatalf("get call=%#v", got)
				}
				return
			}
			got := s.applyCalls[len(s.applyCalls)-1]
			if got != (applyCall{tc.kind, tc.key, tc.id, tc.sku, tc.qty}) {
				t.Fatalf("apply call=%#v", got)
			}
		})
	}
}

func TestStockflowBadRequestsAndMethods(t *testing.T) {
	s := &fakeStore{status: 200}
	h := newHandler(s)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/stock", `{"key":"x","sku":"A","qty":0}`, 400},
		{"POST", "/stock", `{"key":"x","sku":"A","qty":1.5}`, 400},
		{"POST", "/stock", `{"key":"x","sku":"A","qty":1,"extra":true}`, 400},
		{"POST", "/stock", `{"key":"x","sku":"A","qty":1,"id":""}`, 400},
		{"POST", "/stock", `{"key":"x","sku":"A","qty":1} {}`, 400},
		{"POST", "/stock", `{"key":"bad key","sku":"A","qty":1}`, 400},
		{"POST", "/orders", `{"key":"r","id":"O","sku":"A"}`, 400},
		{"POST", "/orders", `{"key":"r","id":"O","sku":"A","qty":1,"extra":""}`, 400},
		{"POST", "/orders/O1/cancel", `{"key":"c","unknown":1}`, 400},
		{"POST", "/orders/O1/cancel", `{"key":"c","id":"","qty":0}`, 400},
		{"POST", "/orders/O1/ship", `{"key":"h","sku":""}`, 400},
		{"GET", "/missing", "", 404},
		{"PUT", "/health", "", 405},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s %s status=%d want %d body=%s", tc.method, tc.path, w.Code, tc.status, w.Body.String())
		}
		if w.Code >= 400 {
			var v map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v["error"] == "" {
				t.Errorf("error response=%s", w.Body.String())
			}
		}
	}
	if len(s.applyCalls) != 0 {
		t.Fatalf("invalid input reached store: %#v", s.applyCalls)
	}
}

func TestStockflowStoreErrorStatusAndJSON(t *testing.T) {
	h := newHandler(&fakeStore{status: 409, err: errors.New("insufficient stock")})
	r := httptest.NewRequest("POST", "/stock", strings.NewReader(`{"key":"s","sku":"A","qty":1}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 409 {
		t.Fatalf("status=%d", w.Code)
	}
	var v map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v["error"] == "" {
		t.Fatalf("body=%s", w.Body.String())
	}
}
