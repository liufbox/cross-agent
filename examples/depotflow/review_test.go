package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewHTTPRejectsDuplicateJSONFields(t *testing.T) {
	ledger, err := openLedger(filepath.Join(t.TempDir(), "review.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()

	req := httptest.NewRequest(http.MethodPost, "/receipts", strings.NewReader(
		`{"key":"first","key":"second","src":"A","sku":"part","qty":1}`,
	))
	got := httptest.NewRecorder()
	apiServer{ledger: ledger}.ServeHTTP(got, req)
	if got.Code != http.StatusBadRequest {
		t.Fatalf("duplicate key field status = %d, body=%s; want 400", got.Code, got.Body.String())
	}
}

func TestReviewHTTPRejectsQueryOnParameterlessGet(t *testing.T) {
	ledger, err := openLedger(filepath.Join(t.TempDir(), "review.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if _, status, err := ledger.run(Command{Kind: "receipt", Key: "seed", Src: "A", SKU: "part", Qty: 1}); err != nil || status != http.StatusOK {
		t.Fatalf("seed receipt status=%d err=%v", status, err)
	}

	got := httptest.NewRecorder()
	apiServer{ledger: ledger}.ServeHTTP(got, httptest.NewRequest(http.MethodGet, "/events?unexpected=1", nil))
	if got.Code != http.StatusBadRequest {
		t.Fatalf("query on parameterless GET status = %d, body=%s; want 400", got.Code, got.Body.String())
	}
}

func TestReviewHTTPReadRoutesWorkWithoutQueryParameters(t *testing.T) {
	ledger, err := openLedger(filepath.Join(t.TempDir(), "review.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	server := apiServer{ledger: ledger}
	for _, write := range []struct{ path, body string }{
		{"/receipts", `{"key":"seed","src":"A","sku":"part","qty":2}`},
		{"/transfers", `{"key":"reserve","id":"move","src":"A","dst":"B","sku":"part","qty":1}`},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodPost, write.path, strings.NewReader(write.body)))
		if response.Code != http.StatusOK {
			t.Fatalf("seed write status=%d body=%s", response.Code, response.Body.String())
		}
	}
	for _, path := range []string{"/stock/A/part", "/transfers/move", "/summary/part", "/events"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d body=%s; want 200", path, response.Code, response.Body.String())
			}
		})
	}
}
