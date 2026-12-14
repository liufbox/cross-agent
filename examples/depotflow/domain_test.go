package main

import (
	"fmt"
	"path/filepath"
	"testing"
)

func TestDomainTransferLifecyclePreservesStock(t *testing.T) {
	l, err := openLedger(filepath.Join(t.TempDir(), "domain.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	for _, c := range []Command{
		{Kind: "receipt", Key: "receipt-1", Src: "north", SKU: "part", Qty: 10},
		{Kind: "reserve", Key: "reserve-1", ID: "move-1", Src: "north", Dst: "south", SKU: "part", Qty: 4},
		{Kind: "dispatch", Key: "dispatch-1", ID: "move-1"},
		{Kind: "receive", Key: "receive-1", ID: "move-1"},
	} {
		if _, status, err := l.run(c); err != nil || status != 200 {
			t.Fatalf("run(%s): status=%d err=%v", c.Kind, status, err)
		}
	}

	for _, want := range []struct {
		src                    string
		onHand, reserved, free int
	}{{"north", 6, 0, 6}, {"south", 4, 0, 4}} {
		got, status, err := l.run(Command{Kind: "stock", Src: want.src, SKU: "part"})
		if err != nil || status != 200 {
			t.Fatalf("stock(%s): status=%d err=%v", want.src, status, err)
		}
		stock := got.(map[string]any)
		if fmt.Sprint(stock["on_hand"]) != fmt.Sprint(want.onHand) || fmt.Sprint(stock["reserved"]) != fmt.Sprint(want.reserved) || fmt.Sprint(stock["available"]) != fmt.Sprint(want.free) {
			t.Errorf("stock(%s) = %#v, want on_hand=%d reserved=%d available=%d", want.src, stock, want.onHand, want.reserved, want.free)
		}
	}
}

func TestDomainRejectsOversellAndInvalidTransitions(t *testing.T) {
	l, err := openLedger(filepath.Join(t.TempDir(), "domain.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	_, status, err := l.run(Command{Kind: "receipt", Key: "receipt-1", Src: "north", SKU: "part", Qty: 3})
	if err != nil || status != 200 {
		t.Fatalf("receipt: status=%d err=%v", status, err)
	}
	_, status, err = l.run(Command{Kind: "reserve", Key: "reserve-1", ID: "move-1", Src: "north", Dst: "south", SKU: "part", Qty: 4})
	if err == nil || status != 409 {
		t.Fatalf("oversell: status=%d err=%v, want 409", status, err)
	}
	_, status, err = l.run(Command{Kind: "dispatch", Key: "dispatch-1", ID: "missing"})
	if err == nil || status != 404 {
		t.Fatalf("missing transfer dispatch: status=%d err=%v, want 404", status, err)
	}
}
