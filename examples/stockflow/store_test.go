package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

type testStock struct {
	SKU       string `json:"sku"`
	OnHand    int    `json:"on_hand"`
	Reserved  int    `json:"reserved"`
	Available int    `json:"available"`
}

type testOrder struct {
	ID    string `json:"id"`
	SKU   string `json:"sku"`
	Qty   int    `json:"qty"`
	State string `json:"state"`
}

type testEvent struct {
	Seq  int64  `json:"seq"`
	Key  string `json:"key"`
	Kind string `json:"kind"`
	SKU  string `json:"sku"`
	Qty  int    `json:"qty"`
}

type testEvents struct {
	Count  int64       `json:"count"`
	Events []testEvent `json:"events"`
}

func decodeAs[T any](t *testing.T, value any) T {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var got T
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func openTestStore(t *testing.T) *store {
	t.Helper()
	s, err := openStore(t.TempDir() + "/store.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStoreStockReserveCancelShipAndIdempotency(t *testing.T) {
	s := openTestStore(t)
	value, status, err := s.apply("stock", "s1", "", "A", 10)
	if err != nil || status != 200 || decodeAs[testStock](t, value) != (testStock{"A", 10, 0, 10}) {
		t.Fatalf("stock: %#v %d %v", value, status, err)
	}
	firstStock := value

	value, status, err = s.apply("reserve", "r1", "O1", "A", 4)
	if err != nil || status != 200 || decodeAs[testOrder](t, value) != (testOrder{"O1", "A", 4, "reserved"}) {
		t.Fatalf("reserve: %#v %d %v", value, status, err)
	}
	value, _, err = s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 10, 4, 6}) {
		t.Fatalf("reserved stock: %#v %v", value, err)
	}

	value, status, err = s.apply("cancel", "c1", "O1", "", 0)
	if err != nil || status != 200 || decodeAs[testOrder](t, value).State != "cancelled" {
		t.Fatalf("cancel: %#v %d %v", value, status, err)
	}
	replayed, status, err := s.apply("stock", "s1", "", "A", 10)
	if err != nil || status != 200 || decodeAs[testStock](t, replayed) != decodeAs[testStock](t, firstStock) {
		t.Fatalf("stock replay changed: %#v %d %v", replayed, status, err)
	}
	if _, status, err := s.apply("stock", "s1", "", "A", 11); err == nil || status != 409 {
		t.Fatalf("key reuse status=%d err=%v", status, err)
	}
	if _, status, err := s.apply("cancel", "c2", "O1", "", 0); err == nil || status != 409 {
		t.Fatalf("terminal cancel status=%d err=%v", status, err)
	}

	if _, status, err := s.apply("reserve", "r2", "O2", "A", 3); err != nil || status != 200 {
		t.Fatalf("second reserve: %d %v", status, err)
	}
	if _, status, err := s.apply("ship", "h1", "O2", "", 0); err != nil || status != 200 {
		t.Fatalf("ship: %d %v", status, err)
	}
	value, _, err = s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 7, 0, 7}) {
		t.Fatalf("shipped stock: %#v %v", value, err)
	}
	value, status, err = s.apply("cancel", "c1", "O1", "", 0)
	if err != nil || status != 200 || decodeAs[testOrder](t, value).State != "cancelled" {
		t.Fatalf("cancel replay: %#v %d %v", value, status, err)
	}
	value, status, err = s.apply("ship", "h1", "O2", "", 0)
	if err != nil || status != 200 || decodeAs[testOrder](t, value).State != "shipped" {
		t.Fatalf("ship replay: %#v %d %v", value, status, err)
	}
	value, _, err = s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 7, 0, 7}) {
		t.Fatalf("terminal replay changed stock: %#v %v", value, err)
	}
	value, _, err = s.get("events", "")
	if err != nil {
		t.Fatal(err)
	}
	events := decodeAs[testEvents](t, value)
	if events.Count != 5 || len(events.Events) != 5 {
		t.Fatalf("events=%#v", events)
	}
	for i, event := range events.Events {
		if event.Seq != int64(i+1) {
			t.Fatalf("events are not ascending: %#v", events.Events)
		}
	}
}

func TestStoreFailedOperationsDoNotMutate(t *testing.T) {
	s := openTestStore(t)
	if _, _, err := s.apply("stock", "s1", "", "A", 5); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind, key, id, sku string
		qty                int
		status             int
	}{
		{"reserve", "r1", "O1", "A", 6, 409},
		{"reserve", "r2", "O1", "A", 1, 200},
		{"reserve", "r3", "O1", "A", 1, 409},
		{"ship", "h1", "missing", "", 0, 404},
		{"cancel", "c1", "missing", "", 0, 404},
	} {
		_, status, err := s.apply(tc.kind, tc.key, tc.id, tc.sku, tc.qty)
		if status != tc.status || (tc.status == 200) != (err == nil) {
			t.Errorf("%s expected status %d, got status=%d err=%v", tc.kind, tc.status, status, err)
		}
	}
	value, _, err := s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 5, 1, 4}) {
		t.Fatalf("stock changed after failed operation: %#v %v", value, err)
	}
	value, _, err = s.get("events", "")
	if err != nil || decodeAs[testEvents](t, value).Count != 2 {
		t.Fatalf("failed operation wrote event: %#v %v", value, err)
	}
}

func TestStoreConcurrentReservationsCannotOversell(t *testing.T) {
	s := openTestStore(t)
	if _, _, err := s.apply("stock", "stock", "", "A", 7); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes, conflicts := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, status, err := s.apply("reserve", fmt.Sprintf("r%d", i), fmt.Sprintf("O%d", i), "A", 1)
			mu.Lock()
			defer mu.Unlock()
			if err == nil && status == 200 {
				successes++
			} else if status == 409 && err != nil {
				conflicts++
			} else {
				t.Errorf("unexpected reservation result status=%d err=%v", status, err)
			}
		}(i)
	}
	wg.Wait()
	if successes != 7 || conflicts != 13 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
	value, _, err := s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 7, 7, 0}) {
		t.Fatalf("oversold stock: %#v %v", value, err)
	}
}

func TestStoreConcurrentSameKeyAppliesOneChange(t *testing.T) {
	s := openTestStore(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []error
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, status, err := s.apply("stock", "shared", "", "A", 1); err != nil || status != 200 {
				mu.Lock()
				defer mu.Unlock()
				failures = append(failures, fmt.Errorf("status=%d err=%v", status, err))
			}
		}()
	}
	wg.Wait()
	if len(failures) != 0 {
		t.Fatalf("same-key submissions failed: %v", failures)
	}
	value, _, err := s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 1, 0, 1}) {
		t.Fatalf("same key applied more than once: %#v %v", value, err)
	}
	value, _, err = s.get("events", "")
	if err != nil || decodeAs[testEvents](t, value).Count != 1 {
		t.Fatalf("same key emitted multiple events: %#v %v", value, err)
	}
}

func TestStoreRestoresStateAndIdempotency(t *testing.T) {
	path := t.TempDir() + "/store.db"
	s, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.apply("stock", "s1", "", "A", 9); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.apply("reserve", "r1", "O1", "A", 3); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	value, _, err := s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 9, 3, 6}) {
		t.Fatalf("restored stock: %#v %v", value, err)
	}
	value, status, err := s.apply("stock", "s1", "", "A", 9)
	if err != nil || status != 200 || decodeAs[testStock](t, value) != (testStock{"A", 9, 0, 9}) {
		t.Fatalf("restored idempotency replay: %#v %d %v", value, status, err)
	}
	value, _, err = s.get("stock", "A")
	if err != nil || decodeAs[testStock](t, value) != (testStock{"A", 9, 3, 6}) {
		t.Fatalf("replay changed restored state: %#v %v", value, err)
	}
}

func TestStoreEventsReturnLatestHundredInAscendingOrder(t *testing.T) {
	s := openTestStore(t)
	for i := 0; i < 105; i++ {
		if _, _, err := s.apply("stock", fmt.Sprintf("s%d", i), "", "A", 1); err != nil {
			t.Fatal(err)
		}
	}
	value, _, err := s.get("events", "")
	if err != nil {
		t.Fatal(err)
	}
	events := decodeAs[testEvents](t, value)
	if events.Count != 105 || len(events.Events) != 100 || events.Events[0].Seq != 6 || events.Events[99].Seq != 105 {
		t.Fatalf("unexpected events window: count=%d first=%d last=%d", events.Count, events.Events[0].Seq, events.Events[len(events.Events)-1].Seq)
	}
}
