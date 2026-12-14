package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

type consistencyOp struct {
	method string
	path   string
	body   string
	key    string
	kind   string
	id     string
	src    string
	dst    string
	sku    string
	qty    int
}

type consistencyTransfer struct {
	id, src, dst, sku, state string
	qty                      int
}

type consistencyEvent struct {
	Seq  int    `json:"seq"`
	Key  string `json:"key"`
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Src  string `json:"src"`
	Dst  string `json:"dst"`
	SKU  string `json:"sku"`
	Qty  int    `json:"qty"`
}

type consistencyModel struct {
	onHand    map[string]int
	reserved  map[string]int
	transfers map[string]consistencyTransfer
	events    []consistencyEvent
	receipts  map[string]int
	inTransit map[string]int
}

func newConsistencyModel() *consistencyModel {
	return &consistencyModel{
		onHand: make(map[string]int), reserved: make(map[string]int),
		transfers: make(map[string]consistencyTransfer), receipts: make(map[string]int),
		inTransit: make(map[string]int),
	}
}

func consistencyPair(src, sku string) string { return src + "\x00" + sku }

func consistencyRequest(method, path string, payload any, key, kind, id, src, dst, sku string, qty int) consistencyOp {
	body, _ := json.Marshal(payload)
	return consistencyOp{method: method, path: path, body: string(body), key: key, kind: kind, id: id, src: src, dst: dst, sku: sku, qty: qty}
}

func consistencyReceipt(key, src, sku string, qty int) consistencyOp {
	return consistencyRequest(http.MethodPost, "/receipts", map[string]any{"key": key, "src": src, "sku": sku, "qty": qty}, key, "receipt", "", src, "", sku, qty)
}

func consistencyReserve(key, id, src, dst, sku string, qty int) consistencyOp {
	return consistencyRequest(http.MethodPost, "/transfers", map[string]any{"key": key, "id": id, "src": src, "dst": dst, "sku": sku, "qty": qty}, key, "reserve", id, src, dst, sku, qty)
}

func consistencyTransition(key, kind, id string) consistencyOp {
	return consistencyRequest(http.MethodPost, "/transfers/"+id+"/"+kind, map[string]any{"key": key}, key, kind, id, "", "", "", 0)
}

func (m *consistencyModel) apply(op consistencyOp) (int, any) {
	switch op.kind {
	case "receipt":
		pair := consistencyPair(op.src, op.sku)
		m.onHand[pair] += op.qty
		m.receipts[op.sku] += op.qty
		return http.StatusOK, map[string]any{"src": op.src, "sku": op.sku, "on_hand": m.onHand[pair], "reserved": m.reserved[pair], "available": m.onHand[pair] - m.reserved[pair]}
	case "reserve":
		pair := consistencyPair(op.src, op.sku)
		if op.src == op.dst || m.onHand[pair]-m.reserved[pair] < op.qty {
			return http.StatusConflict, nil
		}
		m.reserved[pair] += op.qty
		m.transfers[op.id] = consistencyTransfer{id: op.id, src: op.src, dst: op.dst, sku: op.sku, qty: op.qty, state: "reserved"}
		return http.StatusOK, map[string]any{"id": op.id, "src": op.src, "dst": op.dst, "sku": op.sku, "qty": op.qty, "state": "reserved"}
	case "dispatch", "receive", "cancel":
		t, ok := m.transfers[op.id]
		if !ok {
			return http.StatusNotFound, nil
		}
		wantState := map[string]string{"dispatch": "reserved", "receive": "transit", "cancel": "reserved"}[op.kind]
		if t.state != wantState {
			return http.StatusConflict, nil
		}
		switch op.kind {
		case "dispatch":
			pair := consistencyPair(t.src, t.sku)
			m.reserved[pair] -= t.qty
			m.onHand[pair] -= t.qty
			m.inTransit[t.sku] += t.qty
			t.state = "transit"
		case "receive":
			pair := consistencyPair(t.dst, t.sku)
			m.onHand[pair] += t.qty
			m.inTransit[t.sku] -= t.qty
			t.state = "received"
		case "cancel":
			pair := consistencyPair(t.src, t.sku)
			m.reserved[pair] -= t.qty
			t.state = "cancelled"
		}
		m.transfers[op.id] = t
		return http.StatusOK, map[string]any{"id": t.id, "src": t.src, "dst": t.dst, "sku": t.sku, "qty": t.qty, "state": t.state}
	default:
		panic("unknown consistency operation: " + op.kind)
	}
}

func consistencyPost(t *testing.T, server *httptest.Server, op consistencyOp) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(op.method, server.URL+op.path, bytes.NewBufferString(op.body))
	if err != nil {
		t.Fatal(err)
	}
	if op.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body bytes.Buffer
	if _, err := body.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body.Bytes()
}

func consistencyJSON(t *testing.T, data []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("invalid JSON response %q: %v", data, err)
	}
	return value
}

func consistencyEqualJSON(t *testing.T, got []byte, want any) {
	t.Helper()
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(consistencyJSON(t, got), consistencyJSON(t, wantJSON)) {
		t.Fatalf("response mismatch: got %s, want %#v", got, want)
	}
}

func consistencyAddEvent(m *consistencyModel, op consistencyOp) {
	event := consistencyEvent{Seq: len(m.events) + 1, Key: op.key, Kind: op.kind, ID: op.id, Src: op.src, Dst: op.dst, SKU: op.sku, Qty: op.qty}
	if op.kind != "receipt" && (op.kind == "dispatch" || op.kind == "receive" || op.kind == "cancel") {
		tr := m.transfers[op.id]
		event.Src, event.Dst, event.SKU, event.Qty = tr.src, tr.dst, tr.sku, tr.qty
	}
	m.events = append(m.events, event)
}

func TestConsistencyDeterministicMultiWarehouseReconciliation(t *testing.T) {
	const seed = 141205
	rng := rand.New(rand.NewSource(seed))
	dbPath := filepath.Join(t.TempDir(), "consistency.sqlite")
	model := newConsistencyModel()
	ledger, err := openLedger(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(apiServer{ledger: ledger})
	defer func() {
		server.Close()
		_ = ledger.Close()
	}()

	warehouses := []string{"w0", "w1", "w2", "w3"}
	skus := []string{"s0", "s1", "s2"}
	var step int
	var successful []consistencyOp
	var replayBodies [][]byte
	var replaySuccesses, conflictSuccesses, rejectedOperations, dispatches, receives, cancels int

	applyAndCheck := func(op consistencyOp) int {
		t.Helper()
		wantStatus, wantResponse := model.apply(op)
		status, body := consistencyPost(t, server, op)
		if status != wantStatus {
			t.Fatalf("seed=%d step=%d %s %s: status=%d body=%s want=%d", seed, step, op.method, op.path, status, body, wantStatus)
		}
		if status == http.StatusOK {
			consistencyEqualJSON(t, body, wantResponse)
			consistencyAddEvent(model, op)
			successful = append(successful, op)
			replayBodies = append(replayBodies, append([]byte(nil), body...))
			switch op.kind {
			case "dispatch":
				dispatches++
			case "receive":
				receives++
			case "cancel":
				cancels++
			}
		} else {
			rejectedOperations++
		}
		return status
	}

	// Seed every warehouse/SKU pair and force all three terminal paths.
	for _, wh := range warehouses {
		for _, sku := range skus {
			step++
			applyAndCheck(consistencyReceipt(fmt.Sprintf("seed-r-%02d", step), wh, sku, 30))
		}
	}
	for i, kind := range []string{"receive", "cancel", "receive"} {
		step++
		src, dst, sku, id := warehouses[i], warehouses[i+1], skus[i], fmt.Sprintf("seed-m-%d", i)
		applyAndCheck(consistencyReserve(fmt.Sprintf("seed-v-%d", i), id, src, dst, sku, 3))
		step++
		if kind == "receive" {
			applyAndCheck(consistencyTransition(fmt.Sprintf("seed-d-%d", i), "dispatch", id))
			step++
		}
		applyAndCheck(consistencyTransition(fmt.Sprintf("seed-%s-%d", kind, i), kind, id))
	}
	step++
	applyAndCheck(consistencyReserve("seed-dispatch-v", "seed-dispatch", "w3", "w0", "s2", 2))
	step++
	applyAndCheck(consistencyTransition("seed-dispatch-d", "dispatch", "seed-dispatch"))

	for i := 0; i < 200; i++ {
		step++
		choice := rng.Intn(100)
		key := fmt.Sprintf("step-k-%03d", i)
		var status int
		switch {
		case choice < 34:
			wh, sku := warehouses[rng.Intn(len(warehouses))], skus[rng.Intn(len(skus))]
			status = applyAndCheck(consistencyReceipt(key, wh, sku, 1+rng.Intn(7)))
		case choice < 68:
			src := warehouses[rng.Intn(len(warehouses))]
			dst := warehouses[(indexOfWarehouse(warehouses, src)+1+rng.Intn(len(warehouses)-1))%len(warehouses)]
			sku := skus[rng.Intn(len(skus))]
			id := fmt.Sprintf("step-m-%03d", i)
			status = applyAndCheck(consistencyReserve(key, id, src, dst, sku, 1+rng.Intn(8)))
		case choice < 80:
			status = applyAndCheck(consistencyTransition(key, "dispatch", consistencyRandomTransferID(rng, model)))
		case choice < 90:
			status = applyAndCheck(consistencyTransition(key, "receive", consistencyRandomTransferID(rng, model)))
		default:
			status = applyAndCheck(consistencyTransition(key, "cancel", consistencyRandomTransferID(rng, model)))
		}
		if status != http.StatusOK {
			// Each numbered step includes at least one committed mutation; rejected operations remain part of the trace.
			wh, sku := warehouses[rng.Intn(len(warehouses))], skus[rng.Intn(len(skus))]
			if fallbackStatus := applyAndCheck(consistencyReceipt(key+"-commit", wh, sku, 1+rng.Intn(7))); fallbackStatus != http.StatusOK {
				t.Fatalf("seed=%d step=%d fallback receipt did not commit: status=%d", seed, step, fallbackStatus)
			}
		}

		if i%17 == 16 {
			// Replays must return the original JSON and must not append an event.
			idx := rng.Intn(len(successful))
			op := successful[idx]
			status, body := consistencyPost(t, server, op)
			if status != http.StatusOK || !reflect.DeepEqual(consistencyJSON(t, body), consistencyJSON(t, replayBodies[idx])) {
				t.Fatalf("seed=%d step=%d replay key=%s: status=%d body=%s first=%s", seed, step, op.key, status, body, replayBodies[idx])
			}
			replaySuccesses++
			changed := op
			changed.body = string(bytes.Replace([]byte(op.body), []byte(fmt.Sprintf("\"qty\":%d", op.qty)), []byte(fmt.Sprintf("\"qty\":%d", op.qty+1)), 1))
			if changed.body == op.body { // State operations only carry a key; change the route's semantic target.
				changed.path = "/transfers/nonexistent/cancel"
			}
			status, _ = consistencyPost(t, server, changed)
			if status != http.StatusConflict {
				t.Fatalf("seed=%d step=%d conflicting key=%s: status=%d want=409", seed, step, op.key, status)
			}
			conflictSuccesses++
		}

		if i%25 == 24 {
			consistencyCheckState(t, server, model)
			server.Close()
			if err := ledger.Close(); err != nil {
				t.Fatal(err)
			}
			ledger, err = openLedger(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			server = httptest.NewServer(apiServer{ledger: ledger})
		}
	}

	consistencyCheckState(t, server, model)
	if replaySuccesses == 0 || conflictSuccesses == 0 || rejectedOperations == 0 || dispatches == 0 || receives == 0 || cancels == 0 {
		t.Fatalf("coverage seed=%d: replays=%d key_conflicts=%d rejected=%d dispatch=%d receive=%d cancel=%d", seed, replaySuccesses, conflictSuccesses, rejectedOperations, dispatches, receives, cancels)
	}
}

func indexOfWarehouse(warehouses []string, src string) int {
	for i, warehouse := range warehouses {
		if warehouse == src {
			return i
		}
	}
	panic("unknown warehouse " + src)
}

func consistencyRandomTransferID(rng *rand.Rand, model *consistencyModel) string {
	ids := make([]string, 0, len(model.transfers))
	for id := range model.transfers {
		ids = append(ids, id)
	}
	if len(ids) == 0 || rng.Intn(8) == 0 {
		return "missing-transfer"
	}
	sort.Strings(ids)
	return ids[rng.Intn(len(ids))]
}

func consistencyCheckState(t *testing.T, server *httptest.Server, model *consistencyModel) {
	t.Helper()
	for pair, onHand := range model.onHand {
		parts := bytes.Split([]byte(pair), []byte{0})
		src, sku := string(parts[0]), string(parts[1])
		status, body := consistencyPost(t, server, consistencyOp{method: http.MethodGet, path: "/stock/" + src + "/" + sku})
		if status != http.StatusOK {
			t.Fatalf("GET stock %s/%s: status=%d body=%s", src, sku, status, body)
		}
		want := map[string]any{"src": src, "sku": sku, "on_hand": onHand, "reserved": model.reserved[pair], "available": onHand - model.reserved[pair]}
		consistencyEqualJSON(t, body, want)
		if model.reserved[pair] < 0 || model.reserved[pair] > onHand {
			t.Fatalf("model invariant violated for %s/%s: on_hand=%d reserved=%d", src, sku, onHand, model.reserved[pair])
		}
	}

	for _, sku := range []string{"s0", "s1", "s2"} {
		status, body := consistencyPost(t, server, consistencyOp{method: http.MethodGet, path: "/summary/" + sku})
		if status != http.StatusOK {
			t.Fatalf("GET summary %s: status=%d body=%s", sku, status, body)
		}
		var got struct {
			SKU        string `json:"sku"`
			OnHand     int    `json:"on_hand"`
			Reserved   int    `json:"reserved"`
			Available  int    `json:"available"`
			InTransit  int    `json:"in_transit"`
			Total      int    `json:"total"`
			Warehouses []struct {
				Src       string `json:"src"`
				SKU       string `json:"sku"`
				OnHand    int    `json:"on_hand"`
				Reserved  int    `json:"reserved"`
				Available int    `json:"available"`
			} `json:"warehouses"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		var onHand, reserved int
		var wantWarehouses []string
		for pair, qty := range model.onHand {
			parts := bytes.Split([]byte(pair), []byte{0})
			if string(parts[1]) != sku {
				continue
			}
			onHand += qty
			reserved += model.reserved[pair]
			wantWarehouses = append(wantWarehouses, string(parts[0]))
		}
		sort.Strings(wantWarehouses)
		if got.SKU != sku || got.OnHand != onHand || got.Reserved != reserved || got.Available != onHand-reserved || got.InTransit != model.inTransit[sku] || got.Total != onHand+model.inTransit[sku] {
			t.Fatalf("summary %s mismatch: got=%+v model on_hand=%d reserved=%d transit=%d", sku, got, onHand, reserved, model.inTransit[sku])
		}
		if len(got.Warehouses) != len(wantWarehouses) {
			t.Fatalf("summary %s warehouse count=%d want=%d", sku, len(got.Warehouses), len(wantWarehouses))
		}
		for i, wh := range got.Warehouses {
			pair := consistencyPair(wh.Src, sku)
			if wh.Src != wantWarehouses[i] || wh.SKU != sku || wh.OnHand != model.onHand[pair] || wh.Reserved != model.reserved[pair] || wh.Available != model.onHand[pair]-model.reserved[pair] {
				t.Fatalf("summary %s warehouse[%d]=%+v", sku, i, wh)
			}
		}
		if onHand+model.inTransit[sku] != model.receipts[sku] {
			t.Fatalf("conservation failed for %s: on_hand=%d transit=%d receipts=%d", sku, onHand, model.inTransit[sku], model.receipts[sku])
		}
	}

	status, body := consistencyPost(t, server, consistencyOp{method: http.MethodGet, path: "/events"})
	if status != http.StatusOK {
		t.Fatalf("GET events: status=%d body=%s", status, body)
	}
	var got struct {
		Count  int                `json:"count"`
		Events []consistencyEvent `json:"events"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Count != len(model.events) {
		t.Fatalf("event count=%d want=%d", got.Count, len(model.events))
	}
	start := len(model.events) - 100
	if start < 0 {
		start = 0
	}
	wantEvents := model.events[start:]
	if !reflect.DeepEqual(got.Events, wantEvents) {
		t.Fatalf("event tail mismatch: got=%+v want=%+v", got.Events, wantEvents)
	}
}
