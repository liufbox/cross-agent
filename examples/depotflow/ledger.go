package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	_ "modernc.org/sqlite"
)

type ledger struct {
	db *sql.DB
	mu sync.Mutex
}

func openLedger(path string) (*ledger, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL;`); err != nil {
		db.Close()
		return nil, err
	}
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS stock(src TEXT NOT NULL,sku TEXT NOT NULL,on_hand INTEGER NOT NULL,reserved INTEGER NOT NULL,PRIMARY KEY(src,sku))`,
		`CREATE TABLE IF NOT EXISTS transfers(id TEXT PRIMARY KEY,src TEXT NOT NULL,dst TEXT NOT NULL,sku TEXT NOT NULL,qty INTEGER NOT NULL,state TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS events(seq INTEGER PRIMARY KEY AUTOINCREMENT,key TEXT NOT NULL UNIQUE,kind TEXT NOT NULL,id TEXT NOT NULL,src TEXT NOT NULL,dst TEXT NOT NULL,sku TEXT NOT NULL,qty INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS idempotency(key TEXT PRIMARY KEY,kind TEXT NOT NULL,id TEXT NOT NULL,src TEXT NOT NULL,dst TEXT NOT NULL,sku TEXT NOT NULL,qty INTEGER NOT NULL,response BLOB NOT NULL)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &ledger{db: db}, nil
}

func (l *ledger) Close() error { return l.db.Close() }

func (l *ledger) run(c Command) (any, int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	tx, err := l.db.Begin()
	if err != nil {
		return nil, 500, err
	}
	defer tx.Rollback()
	if c.Kind == "stock" || c.Kind == "transfer" || c.Kind == "events" || c.Kind == "summary" {
		var response any
		var status int
		if c.Kind == "events" || c.Kind == "summary" {
			response, status, err = reportView(tx, c)
		} else if c.Kind == "stock" {
			var onHand, reserved int64
			err = tx.QueryRow(`SELECT on_hand,reserved FROM stock WHERE src=? AND sku=?`, c.Src, c.SKU).Scan(&onHand, &reserved)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, 404, errors.New("stock not found")
			}
			if err == nil {
				response = map[string]any{"src": c.Src, "sku": c.SKU, "on_hand": onHand, "reserved": reserved, "available": onHand - reserved}
				status = 200
			}
		} else {
			var id, src, dst, sku, state string
			var qty int
			err = tx.QueryRow(`SELECT id,src,dst,sku,qty,state FROM transfers WHERE id=?`, c.ID).Scan(&id, &src, &dst, &sku, &qty, &state)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, 404, errors.New("transfer not found")
			}
			if err == nil {
				response = transferDomainResponse(Command{ID: id, Src: src, Dst: dst, SKU: sku, Qty: qty}, state)
				status = 200
			}
		}
		if err != nil {
			return nil, 500, err
		}
		if status != 200 {
			return nil, status, errors.New("report unavailable")
		}
		if err := tx.Commit(); err != nil {
			return nil, 500, err
		}
		return response, status, nil
	}

	var oldKind, oldID, oldSrc, oldDst, oldSKU string
	var oldQty int
	var oldResponse []byte
	err = tx.QueryRow(`SELECT kind,id,src,dst,sku,qty,response FROM idempotency WHERE key=?`, c.Key).
		Scan(&oldKind, &oldID, &oldSrc, &oldDst, &oldSKU, &oldQty, &oldResponse)
	if err == nil {
		if oldKind != c.Kind || oldID != c.ID || oldSrc != c.Src || oldDst != c.Dst || oldSKU != c.SKU || oldQty != c.Qty {
			return nil, 409, errors.New("idempotency key conflict")
		}
		var response any
		if err := json.Unmarshal(oldResponse, &response); err != nil {
			return nil, 500, fmt.Errorf("decode saved idempotency response: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return nil, 500, err
		}
		return response, 200, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, 500, err
	}

	response, filled, status, err := applyChange(tx, c)
	if err != nil {
		return nil, status, err
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return nil, 500, err
	}
	if _, err := tx.Exec(`INSERT INTO events(key,kind,id,src,dst,sku,qty) VALUES(?,?,?,?,?,?,?)`, filled.Key, filled.Kind, filled.ID, filled.Src, filled.Dst, filled.SKU, filled.Qty); err != nil {
		return nil, 500, err
	}
	if _, err := tx.Exec(`INSERT INTO idempotency(key,kind,id,src,dst,sku,qty,response) VALUES(?,?,?,?,?,?,?,?)`, c.Key, c.Kind, c.ID, c.Src, c.Dst, c.SKU, c.Qty, encoded); err != nil {
		return nil, 500, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 500, err
	}
	return response, 200, nil
}
