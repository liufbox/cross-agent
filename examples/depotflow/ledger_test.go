package main

import (
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"
)

func TestLedgerReplayAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.sqlite")
	l, err := openLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	first, status, err := l.run(Command{Kind: "receipt", Key: "r1", Src: "A", SKU: "widget", Qty: 8})
	if err != nil || status != 200 {
		t.Fatalf("receipt = (%v, %d, %v)", first, status, err)
	}
	if _, status, err := l.run(Command{Kind: "receipt", Key: "r2", Src: "A", SKU: "widget", Qty: 3}); err != nil || status != 200 {
		t.Fatalf("second receipt status=%d err=%v", status, err)
	}
	replay, status, err := l.run(Command{Kind: "receipt", Key: "r1", Src: "A", SKU: "widget", Qty: 8})
	if err != nil || status != 200 {
		t.Fatalf("replay status=%d err=%v", status, err)
	}
	assertJSONEqual(t, first, replay)
	if _, status, err := l.run(Command{Kind: "receipt", Key: "r1", Src: "A", SKU: "widget", Qty: 7}); err == nil || status != 409 {
		t.Fatalf("conflicting replay status=%d err=%v", status, err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	l, err = openLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stock, status, err := l.run(Command{Kind: "stock", Src: "A", SKU: "widget"})
	if err != nil || status != 200 {
		t.Fatalf("stock status=%d err=%v", status, err)
	}
	assertJSONEqual(t, map[string]any{"src": "A", "sku": "widget", "on_hand": int64(11), "reserved": int64(0), "available": int64(11)}, stock)
	if _, status, err := l.run(Command{Kind: "events"}); err != nil || status != 200 {
		t.Fatalf("events status=%d err=%v", status, err)
	}
}

func TestLedgerFailedRequestDoesNotClaimKey(t *testing.T) {
	l, err := openLedger(filepath.Join(t.TempDir(), "ledger.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, status, err := l.run(Command{Kind: "reserve", Key: "k", ID: "t", Src: "A", Dst: "B", SKU: "widget", Qty: 1}); err == nil || status != 409 {
		t.Fatalf("reserve without stock status=%d err=%v", status, err)
	}
	if _, status, err := l.run(Command{Kind: "receipt", Key: "k", Src: "A", SKU: "widget", Qty: 2}); err != nil || status != 200 {
		t.Fatalf("key should be available after failure: status=%d err=%v", status, err)
	}
}

func TestLedgerTransferReplayKeepsFirstResponse(t *testing.T) {
	l, err := openLedger(filepath.Join(t.TempDir(), "ledger.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, c := range []Command{
		{Kind: "receipt", Key: "seed", Src: "A", SKU: "widget", Qty: 5},
		{Kind: "reserve", Key: "reserve", ID: "move", Src: "A", Dst: "B", SKU: "widget", Qty: 3},
	} {
		if _, status, err := l.run(c); err != nil || status != 200 {
			t.Fatalf("%s status=%d err=%v", c.Kind, status, err)
		}
	}
	dispatch := Command{Kind: "dispatch", Key: "dispatch", ID: "move"}
	first, status, err := l.run(dispatch)
	if err != nil || status != 200 {
		t.Fatalf("dispatch status=%d err=%v", status, err)
	}
	if _, status, err := l.run(Command{Kind: "receive", Key: "receive", ID: "move"}); err != nil || status != 200 {
		t.Fatalf("receive status=%d err=%v", status, err)
	}
	replay, status, err := l.run(dispatch)
	if err != nil || status != 200 {
		t.Fatalf("dispatch replay status=%d err=%v", status, err)
	}
	assertJSONEqual(t, first, replay)
}

func TestLedgerConcurrentReservationsDoNotOversell(t *testing.T) {
	l, err := openLedger(filepath.Join(t.TempDir(), "ledger.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, _, err := l.run(Command{Kind: "receipt", Key: "seed", Src: "A", SKU: "widget", Qty: 10}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, status, _ := l.run(Command{Kind: "reserve", Key: string(rune('a' + i)), ID: string(rune('x' + i)), Src: "A", Dst: "B", SKU: "widget", Qty: 7})
			statuses <- status
		}(i)
	}
	wg.Wait()
	close(statuses)
	successes := 0
	for status := range statuses {
		if status == 200 {
			successes++
		} else if status != 409 {
			t.Fatalf("unexpected reservation status %d", status)
		}
	}
	if successes != 1 {
		t.Fatalf("successful reservations = %d, want 1", successes)
	}
}

func assertJSONEqual(t *testing.T, want, got any) {
	t.Helper()
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(wantJSON) != string(gotJSON) {
		t.Fatalf("JSON mismatch\nwant: %s\n got: %s", wantJSON, gotJSON)
	}
}
