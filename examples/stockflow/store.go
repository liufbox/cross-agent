package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"
)

type store struct{ db *sql.DB }

type stockRecord struct {
	SKU       string `json:"sku"`
	OnHand    int    `json:"on_hand"`
	Reserved  int    `json:"reserved"`
	Available int    `json:"available"`
}

type orderRecord struct {
	ID    string `json:"id"`
	SKU   string `json:"sku"`
	Qty   int    `json:"qty"`
	State string `json:"state"`
}

type eventRecord struct {
	Seq  int64  `json:"seq"`
	Key  string `json:"key"`
	Kind string `json:"kind"`
	SKU  string `json:"sku"`
	Qty  int    `json:"qty"`
}

type eventsRecord struct {
	Count  int64         `json:"count"`
	Events []eventRecord `json:"events"`
}

type savedRequest struct {
	kind, id, sku string
	qty           int
	response      []byte
}

func openStore(path string) (*store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	closeOnError := func(err error) (*store, error) { _ = db.Close(); return nil, err }
	if _, err = db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		return closeOnError(err)
	}
	if _, err = db.Exec(`PRAGMA synchronous=FULL`); err != nil {
		return closeOnError(err)
	}
	_, err = db.Exec(`
CREATE TABLE IF NOT EXISTS stock_items (
	sku TEXT PRIMARY KEY,
	on_hand INTEGER NOT NULL CHECK(on_hand >= 0),
	reserved INTEGER NOT NULL CHECK(reserved >= 0 AND reserved <= on_hand)
);
CREATE TABLE IF NOT EXISTS orders (
	id TEXT PRIMARY KEY,
	sku TEXT NOT NULL,
	qty INTEGER NOT NULL CHECK(qty > 0),
	state TEXT NOT NULL CHECK(state IN ('reserved','cancelled','shipped'))
);
CREATE TABLE IF NOT EXISTS requests (
	key TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	id TEXT NOT NULL,
	sku TEXT NOT NULL,
	qty INTEGER NOT NULL,
	response BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	key TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL CHECK(kind IN ('stock','reserve','cancel','ship')),
	sku TEXT NOT NULL,
	qty INTEGER NOT NULL CHECK(qty > 0)
);`)
	if err != nil {
		return closeOnError(err)
	}
	return &store{db: db}, nil
}

func (s *store) Close() error { return s.db.Close() }

func (s *store) apply(kind, key, id, sku string, qty int) (any, int, error) {
	if !validToken(key) {
		return nil, 400, errors.New("invalid request key")
	}
	switch kind {
	case "stock":
		if !validToken(sku) || !validQty(qty) || id != "" {
			return nil, 400, errors.New("invalid stock input")
		}
	case "reserve":
		if !validToken(id) || !validToken(sku) || !validQty(qty) {
			return nil, 400, errors.New("invalid reservation input")
		}
	case "cancel", "ship":
		if !validToken(id) || sku != "" || qty != 0 {
			return nil, 400, errors.New("invalid order mutation")
		}
	default:
		return nil, 400, errors.New("unknown operation")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, 500, err
	}
	defer tx.Rollback()
	var prior savedRequest
	err = tx.QueryRow(`SELECT kind,id,sku,qty,response FROM requests WHERE key=?`, key).Scan(&prior.kind, &prior.id, &prior.sku, &prior.qty, &prior.response)
	if err == nil {
		if prior.kind != kind || prior.id != id || prior.sku != sku || prior.qty != qty {
			return nil, 409, errors.New("request key was already used for different input")
		}
		var value any
		if err := json.Unmarshal(prior.response, &value); err != nil {
			return nil, 500, fmt.Errorf("decode saved response: %w", err)
		}
		return value, 200, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, 500, err
	}

	var value any
	var eventSKU string
	var eventQty int
	switch kind {
	case "stock":
		_, err = tx.Exec(`INSERT INTO stock_items(sku,on_hand,reserved) VALUES(?,?,0) ON CONFLICT(sku) DO UPDATE SET on_hand=on_hand+excluded.on_hand`, sku, qty)
		if err != nil {
			return nil, 500, err
		}
		value, err = readStock(tx, sku)
		eventSKU, eventQty = sku, qty
	case "reserve":
		var available int
		err = tx.QueryRow(`SELECT on_hand-reserved FROM stock_items WHERE sku=?`, sku).Scan(&available)
		if errors.Is(err, sql.ErrNoRows) || err == nil && available < qty {
			return nil, 409, errors.New("insufficient stock")
		}
		if err != nil {
			return nil, 500, err
		}
		if _, err = tx.Exec(`UPDATE stock_items SET reserved=reserved+? WHERE sku=?`, qty, sku); err != nil {
			return nil, 500, err
		}
		if _, err = tx.Exec(`INSERT INTO orders(id,sku,qty,state) VALUES(?,?,?,'reserved')`, id, sku, qty); err != nil {
			if isConstraintError(err) {
				return nil, 409, errors.New("order already exists")
			}
			return nil, 500, err
		}
		value = orderRecord{ID: id, SKU: sku, Qty: qty, State: "reserved"}
		eventSKU, eventQty = sku, qty
	case "cancel", "ship":
		var order orderRecord
		err = tx.QueryRow(`SELECT id,sku,qty,state FROM orders WHERE id=?`, id).Scan(&order.ID, &order.SKU, &order.Qty, &order.State)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 404, errors.New("order not found")
		}
		if err != nil {
			return nil, 500, err
		}
		if order.State != "reserved" {
			return nil, 409, errors.New("order is already terminal")
		}
		if kind == "cancel" {
			order.State = "cancelled"
			_, err = tx.Exec(`UPDATE stock_items SET reserved=reserved-? WHERE sku=?`, order.Qty, order.SKU)
		} else {
			order.State = "shipped"
			_, err = tx.Exec(`UPDATE stock_items SET reserved=reserved-?,on_hand=on_hand-? WHERE sku=?`, order.Qty, order.Qty, order.SKU)
		}
		if err != nil {
			return nil, 500, err
		}
		if _, err := tx.Exec(`UPDATE orders SET state=? WHERE id=?`, order.State, id); err != nil {
			return nil, 500, err
		}
		value = order
		eventSKU, eventQty = order.SKU, order.Qty
	}

	response, err := json.Marshal(value)
	if err != nil {
		return nil, 500, err
	}
	if _, err := tx.Exec(`INSERT INTO events(key,kind,sku,qty) VALUES(?,?,?,?)`, key, kind, eventSKU, eventQty); err != nil {
		return nil, 500, err
	}
	if _, err := tx.Exec(`INSERT INTO requests(key,kind,id,sku,qty,response) VALUES(?,?,?,?,?,?)`, key, kind, id, sku, qty, response); err != nil {
		return nil, 500, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 500, err
	}
	return value, 200, nil
}

func (s *store) get(kind, id string) (any, int, error) {
	switch kind {
	case "stock":
		value, err := readStock(s.db, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 404, errors.New("stock item not found")
		}
		if err != nil {
			return nil, 500, err
		}
		return value, 200, nil
	case "order":
		var value orderRecord
		err := s.db.QueryRow(`SELECT id,sku,qty,state FROM orders WHERE id=?`, id).Scan(&value.ID, &value.SKU, &value.Qty, &value.State)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 404, errors.New("order not found")
		}
		if err != nil {
			return nil, 500, err
		}
		return value, 200, nil
	case "events":
		var result eventsRecord
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&result.Count); err != nil {
			return nil, 500, err
		}
		rows, err := s.db.Query(`SELECT seq,key,kind,sku,qty FROM events ORDER BY seq DESC LIMIT 100`)
		if err != nil {
			return nil, 500, err
		}
		defer rows.Close()
		for rows.Next() {
			var event eventRecord
			if err := rows.Scan(&event.Seq, &event.Key, &event.Kind, &event.SKU, &event.Qty); err != nil {
				return nil, 500, err
			}
			result.Events = append(result.Events, event)
		}
		if err := rows.Err(); err != nil {
			return nil, 500, err
		}
		for left, right := 0, len(result.Events)-1; left < right; left, right = left+1, right-1 {
			result.Events[left], result.Events[right] = result.Events[right], result.Events[left]
		}
		if result.Events == nil {
			result.Events = []eventRecord{}
		}
		return result, 200, nil
	default:
		return nil, 400, errors.New("unknown query")
	}
}

func readStock(q interface{ QueryRow(string, ...any) *sql.Row }, sku string) (stockRecord, error) {
	var result stockRecord
	err := q.QueryRow(`SELECT sku,on_hand,reserved,on_hand-reserved FROM stock_items WHERE sku=?`, sku).Scan(&result.SKU, &result.OnHand, &result.Reserved, &result.Available)
	return result, err
}

func isConstraintError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "constraint")
}
