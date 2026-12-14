package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type apiTestLedger struct {
	command Command
	result  any
	status  int
	err     error
	calls   int
}

func (l *apiTestLedger) run(c Command) (any, int, error) {
	l.command = c
	l.calls++
	return l.result, l.status, l.err
}

func TestAPIHealth(t *testing.T) {
	ledger := &apiTestLedger{}
	r := httptest.NewRecorder()
	apiServer{ledger: ledger}.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/health", nil))
	if r.Code != http.StatusOK || r.Body.String() != "{\"ok\":true}\n" {
		t.Fatalf("health response = %d %q", r.Code, r.Body.String())
	}
	if ledger.calls != 0 {
		t.Fatalf("health called ledger %d times", ledger.calls)
	}
}

func TestAPIReceiptDecodesCommand(t *testing.T) {
	ledger := &apiTestLedger{result: map[string]any{"on_hand": 4}, status: http.StatusOK}
	r := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/receipts", strings.NewReader(`{"key":"k1","src":"wh1","sku":"item1","qty":4}`))
	apiServer{ledger: ledger}.ServeHTTP(r, request)
	want := Command{Kind: "receipt", Key: "k1", Src: "wh1", SKU: "item1", Qty: 4}
	if r.Code != http.StatusOK || !reflect.DeepEqual(ledger.command, want) {
		t.Fatalf("response=%d command=%+v", r.Code, ledger.command)
	}
	var got map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || got["on_hand"] != float64(4) {
		t.Fatalf("response body=%q err=%v", r.Body.String(), err)
	}
}

func TestAPIEventsSKUCommand(t *testing.T) {
	ledger := &apiTestLedger{result: map[string]any{"count": 0, "events": []any{}}, status: http.StatusOK}
	r := httptest.NewRecorder()
	apiServer{ledger: ledger}.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/events/widget-1", nil))
	want := Command{Kind: "events", SKU: "widget-1"}
	if r.Code != http.StatusOK || !reflect.DeepEqual(ledger.command, want) {
		t.Fatalf("response=%d command=%+v body=%q", r.Code, ledger.command, r.Body.String())
	}
}

func TestAPIRejectsQueryAndDuplicateFieldsBeforeLedger(t *testing.T) {
	cases := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/health?debug=1", ""},
		{http.MethodGet, "/health?", ""},
		{http.MethodGet, "/events/widget?limit=1", ""},
		{http.MethodPost, "/receipts", `{"key":"k1","key":"k2","src":"wh1","sku":"item1","qty":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			ledger := &apiTestLedger{}
			r := httptest.NewRecorder()
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			apiServer{ledger: ledger}.ServeHTTP(r, request)
			if r.Code != http.StatusBadRequest || ledger.calls != 0 {
				t.Fatalf("response=%d calls=%d body=%q", r.Code, ledger.calls, r.Body.String())
			}
			var got map[string]string
			if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || got["error"] == "" {
				t.Fatalf("expected error JSON, body=%q err=%v", r.Body.String(), err)
			}
		})
	}
}

func TestAPIListenAddressMustBeLoopbackIP(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:0", true},
		{"[::1]:0", true},
		{"0.0.0.0:0", false},
		{"8.8.8.8:8080", false},
		{"localhost:8080", false},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			err := apiValidateListenAddr(tc.addr)
			if (err == nil) != tc.want {
				t.Fatalf("apiValidateListenAddr(%q) error = %v", tc.addr, err)
			}
		})
	}
}

func TestAPIRejectsMalformedWriteBeforeLedger(t *testing.T) {
	cases := []string{
		`{"key":"k1","src":"wh1","sku":"item1","qty":1,"extra":true}`,
		`{"key":"k1","key":"k2","src":"wh1","sku":"item1","qty":1}`,
		`{"key":"k1","src":"wh1","sku":"item1","qty":1} {}`,
		`{"key":"k1","src":"wh1","sku":"item1","qty":1.5}`,
		`{"key":"k1","src":"wh1","sku":"item1","qty":0}`,
		`{"key":"k1","src":"wh1","sku":"item1"}`,
		`{"key":"bad key","src":"wh1","sku":"item1","qty":1}`,
	}
	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			ledger := &apiTestLedger{}
			r := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/receipts", strings.NewReader(body))
			apiServer{ledger: ledger}.ServeHTTP(r, request)
			if r.Code != http.StatusBadRequest || ledger.calls != 0 {
				t.Fatalf("response=%d calls=%d body=%q", r.Code, ledger.calls, r.Body.String())
			}
			var got map[string]string
			if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil || got["error"] == "" {
				t.Fatalf("expected error JSON, body=%q err=%v", r.Body.String(), err)
			}
		})
	}
}

func TestAPIRouteMethodAndNotFound(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/stock/wh1/item1", http.StatusMethodNotAllowed},
		{http.MethodGet, "/receipts", http.StatusMethodNotAllowed},
		{http.MethodGet, "/nope", http.StatusNotFound},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			ledger := &apiTestLedger{}
			r := httptest.NewRecorder()
			apiServer{ledger: ledger}.ServeHTTP(r, httptest.NewRequest(tc.method, tc.path, nil))
			if r.Code != tc.status || ledger.calls != 0 {
				t.Fatalf("response=%d calls=%d", r.Code, ledger.calls)
			}
		})
	}
}
